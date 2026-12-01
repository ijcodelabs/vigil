package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	pb "github.com/prometheus/alertmanager/silence/silencepb"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/oncall"
)

// On-call schedules (step 1 of on-call): rotations of the server's users,
// overrides, who is on call now, and an `oncall` annotation on every alert
// a schedule covers, so the message says who should act. Paging the
// person (step 2) and escalation (step 3) build on this.

func initOncall(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS oncall_schedules (name TEXT PRIMARY KEY, doc TEXT NOT NULL,
		author TEXT NOT NULL DEFAULT '', updated INTEGER NOT NULL);
	CREATE TABLE IF NOT EXISTS oncall_overrides (id INTEGER PRIMARY KEY AUTOINCREMENT, schedule TEXT NOT NULL,
		user TEXT NOT NULL, start_ms INTEGER NOT NULL, end_ms INTEGER NOT NULL, note TEXT NOT NULL DEFAULT '',
		author TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL);
	CREATE INDEX IF NOT EXISTS oncall_overrides_schedule ON oncall_overrides (schedule, end_ms)`)
	return err
}

func (s *Store) OncallSchedules() ([]oncall.Schedule, error) {
	rows, err := s.db.Query(`SELECT doc FROM oncall_schedules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []oncall.Schedule{}
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		var sc oncall.Schedule
		if json.Unmarshal([]byte(doc), &sc) == nil {
			out = append(out, sc)
		}
	}
	return out, rows.Err()
}

func (s *Store) PutOncallSchedule(sc oncall.Schedule, author string) error {
	doc, _ := json.Marshal(sc)
	_, err := s.db.Exec(`INSERT INTO oncall_schedules (name, doc, author, updated) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET doc = excluded.doc, author = excluded.author, updated = excluded.updated`,
		sc.Name, string(doc), author, time.Now().Unix())
	return err
}

func (s *Store) DeleteOncallSchedule(name string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM oncall_schedules WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_, err = s.db.Exec(`DELETE FROM oncall_overrides WHERE schedule = ?`, name)
	}
	return n > 0, err
}

// OncallOverrides are a schedule's overrides that end after since.
func (s *Store) OncallOverrides(schedule string, since time.Time) ([]oncall.Override, error) {
	rows, err := s.db.Query(`SELECT id, user, start_ms, end_ms, note, author FROM oncall_overrides
		WHERE schedule = ? AND end_ms > ? ORDER BY start_ms`, schedule, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []oncall.Override{}
	for rows.Next() {
		var o oncall.Override
		var start, end int64
		if err := rows.Scan(&o.ID, &o.User, &start, &end, &o.Note, &o.By); err != nil {
			return nil, err
		}
		o.Start, o.End = time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) AddOncallOverride(schedule string, o oncall.Override) (int64, error) {
	now := time.Now()
	// Overrides that ended long ago only fill the table.
	s.db.Exec(`DELETE FROM oncall_overrides WHERE end_ms < ?`, now.AddDate(0, 0, -90).UnixMilli())
	res, err := s.db.Exec(`INSERT INTO oncall_overrides (schedule, user, start_ms, end_ms, note, author, created) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		schedule, o.User, o.Start.UnixMilli(), o.End.UnixMilli(), o.Note, o.By, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) OncallOverride(schedule string, id int64) (oncall.Override, bool, error) {
	var o oncall.Override
	var start, end int64
	err := s.db.QueryRow(`SELECT id, user, start_ms, end_ms, note, author FROM oncall_overrides WHERE schedule = ? AND id = ?`, schedule, id).
		Scan(&o.ID, &o.User, &start, &end, &o.Note, &o.By)
	if errors.Is(err, sql.ErrNoRows) {
		return o, false, nil
	}
	o.Start, o.End = time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()
	return o, err == nil, err
}

func (s *Store) DeleteOncallOverride(schedule string, id int64) error {
	_, err := s.db.Exec(`DELETE FROM oncall_overrides WHERE schedule = ? AND id = ?`, schedule, id)
	return err
}

// oncallState is the copy the alert path reads: schedules, their parsed
// matchers and their overrides from yesterday on.
type oncallState struct {
	schedules []oncall.Schedule
	matchers  [][]*pb.Matcher
	overrides map[string][]oncall.Override
}

func (s *Server) loadOncall() {
	list, err := s.store.OncallSchedules()
	if err != nil {
		s.log.Warn("reading on-call schedules failed", "err", err)
		return
	}
	st := &oncallState{schedules: list, overrides: map[string][]oncall.Override{}}
	for _, sc := range list {
		ms, _ := alerting.ParseMatchers(sc.Matchers)
		st.matchers = append(st.matchers, ms)
		if ov, err := s.store.OncallOverrides(sc.Name, time.Now().Add(-24*time.Hour)); err == nil {
			st.overrides[sc.Name] = ov
		}
	}
	s.oncall.Store(st)
}

// oncallAnnotations names who is on call for the schedules that cover an
// alert: "ana" or "ana (ops), ben (db)" when several do.
func (s *Server) oncallAnnotations(labels map[string]string) map[string]string {
	st := s.oncall.Load()
	if st == nil {
		return nil
	}
	now := time.Now()
	var who []string
	for i, sc := range st.schedules {
		if len(sc.Matchers) > 0 && !alerting.Matches(st.matchers[i], labels) {
			continue
		}
		if u := sc.Now(st.overrides[sc.Name], now).User; u != "" {
			who = append(who, u+" ("+sc.Name+")")
		}
	}
	switch len(who) {
	case 0:
		return nil
	case 1:
		return map[string]string{"oncall": strings.SplitN(who[0], " (", 2)[0]}
	}
	return map[string]string{"oncall": strings.Join(who, ", ")}
}

// oncallView is a schedule as the API shows it.
type oncallView struct {
	oncall.Schedule
	Now       oncall.Shift      `json:"now"`
	Next      *oncall.Shift     `json:"next,omitempty"`
	Shifts    []oncall.Shift    `json:"shifts"` // the next 14 days
	Overrides []oncall.Override `json:"overrides"`
}

func (s *Server) oncallViews(now time.Time) ([]oncallView, error) {
	list, err := s.store.OncallSchedules()
	if err != nil {
		return nil, err
	}
	out := []oncallView{}
	for _, sc := range list {
		ov, err := s.store.OncallOverrides(sc.Name, now.Add(-24*time.Hour))
		if err != nil {
			return nil, err
		}
		v := oncallView{Schedule: sc, Overrides: ov, Shifts: sc.Shifts(ov, now, now.Add(14*24*time.Hour))}
		if len(v.Shifts) > 0 {
			v.Now = v.Shifts[0]
		}
		if len(v.Shifts) > 1 {
			v.Next = &v.Shifts[1]
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) knownUser(name string) bool {
	_, _, found, err := s.store.UserAuth(name)
	return err == nil && found
}

func (s *Server) oncallRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/oncall", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.oncallViews(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		users, _ := s.store.Users()
		names := []string{}
		for _, u := range users {
			names = append(names, u.Name)
		}
		// Who can be reached, and how (never the addresses: viewers see this).
		reach := map[string][]string{}
		if all, err := s.store.AllUserContacts(); err == nil {
			for u, c := range all {
				reach[u] = c.kinds()
			}
		}
		writeJSON(w, map[string]any{"schedules": list, "users": names, "me": caller(r).User, "reachable": reach})
	}))
	mux.HandleFunc("PUT /api/v1/oncall/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var sc oncall.Schedule
		if !readJSON(w, r, &sc) {
			return
		}
		sc.Name = r.PathValue("name")
		if err := sc.Check(s.knownUser); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(sc.Matchers) > 0 {
			if _, err := alerting.ParseMatchers(sc.Matchers); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if e := sc.Escalation; e != nil && e.Schedule != "" && !s.oncallExists(e.Schedule) {
			http.Error(w, "escalation: there is no schedule "+e.Schedule, http.StatusBadRequest)
			return
		}
		// Paging counts from when it was switched on, so turning it on does
		// not page for everything already firing.
		sc.PageSince = nil
		if sc.Page != "" {
			now := time.Now().UTC()
			sc.PageSince = &now
			if list, err := s.store.OncallSchedules(); err == nil {
				for _, old := range list {
					if old.Name == sc.Name && old.Page != "" && old.PageSince != nil {
						sc.PageSince = old.PageSince
					}
				}
			}
		}
		if err := s.store.PutOncallSchedule(sc, caller(r).User); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.loadOncall()
		s.log.Info("on-call schedule saved", "schedule", sc.Name, "by", caller(r).User)
		writeJSON(w, sc)
	}))
	mux.HandleFunc("DELETE /api/v1/oncall/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		ok, err := s.store.DeleteOncallSchedule(r.PathValue("name"))
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !ok:
			http.NotFound(w, r)
		default:
			s.loadOncall()
			s.log.Info("on-call schedule deleted", "schedule", r.PathValue("name"), "by", caller(r).User)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	// An admin may put anyone on call; anyone else only themselves (taking a
	// shift over), and may remove only their own overrides.
	mux.HandleFunc("POST /api/v1/oncall/{name}/overrides", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !s.oncallExists(name) {
			http.NotFound(w, r)
			return
		}
		var o oncall.Override
		if !readJSON(w, r, &o) {
			return
		}
		p := caller(r)
		o.User, o.Note, o.By = strings.TrimSpace(o.User), strings.TrimSpace(o.Note), p.User
		switch {
		case o.User == "":
			o.User = p.User
		case o.User != p.User && p.Role != RoleAdmin:
			http.Error(w, "you can put only yourself on call; an admin can put anyone", http.StatusForbidden)
			return
		}
		switch {
		case !s.knownUser(o.User):
			http.Error(w, o.User+" is not a user of this server", http.StatusBadRequest)
			return
		case o.Start.IsZero() || !o.End.After(o.Start):
			http.Error(w, "an override needs a start and a later end", http.StatusBadRequest)
			return
		case o.End.Sub(o.Start) > 31*24*time.Hour:
			http.Error(w, "an override lasts at most 31 days", http.StatusBadRequest)
			return
		case !o.End.After(time.Now()):
			http.Error(w, "that override would already be over", http.StatusBadRequest)
			return
		case len(o.Note) > 500:
			http.Error(w, "the note is too long", http.StatusBadRequest)
			return
		}
		id, err := s.store.AddOncallOverride(name, o)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.loadOncall()
		s.log.Info("on-call override", "schedule", name, "user", o.User, "start", o.Start, "end", o.End, "by", p.User)
		o.ID = id
		writeJSON(w, o)
	}))
	mux.HandleFunc("DELETE /api/v1/oncall/{name}/overrides/{id}", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		o, ok, err := s.store.OncallOverride(name, id)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		if p := caller(r); p.Role != RoleAdmin && p.User != o.User && p.User != o.By {
			http.Error(w, "only an admin, or the person it puts on call, can remove an override", http.StatusForbidden)
			return
		}
		if err := s.store.DeleteOncallOverride(name, id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.loadOncall()
		s.log.Info("on-call override removed", "schedule", name, "id", id, "by", caller(r).User)
		w.WriteHeader(http.StatusNoContent)
	}))
}

func (s *Server) oncallExists(name string) bool {
	list, err := s.store.OncallSchedules()
	return err == nil && slices.ContainsFunc(list, func(sc oncall.Schedule) bool { return sc.Name == name })
}
