package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// Maintenance windows: planned work during which the alerts it covers are
// held back. A window is one-off (start, end) or weekly (days, a time of
// day and a length, in a time zone). While an occurrence runs, the server
// keeps an Alertmanager silence for it, so it works like a silence made by
// hand: no notifications, incidents marked silenced, and the contacts told
// once when it starts (notify_silences). The status page shows them.

var maintNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

const maxMaintLength = 7 * 24 * time.Hour

// Weekly repeats a window on some days of the week.
type Weekly struct {
	Days     []string `json:"days"`     // mon, tue, ...
	At       string   `json:"at"`       // 03:00, local to TZ
	Duration string   `json:"duration"` // 2h
	TZ       string   `json:"tz"`       // Europe/Zagreb; empty: UTC
}

// Maintenance is a window as stored and as the API shows it.
type Maintenance struct {
	Name     string     `json:"name"`
	Title    string     `json:"title"`    // why: shown in notifications and on the status page
	Matchers []string   `json:"matchers"` // what it covers, one matcher each
	Start    *time.Time `json:"start,omitempty"`
	End      *time.Time `json:"end,omitempty"`
	Weekly   *Weekly    `json:"weekly,omitempty"`
	Author   string     `json:"author,omitempty"`
	Updated  time.Time  `json:"updated"`

	// Worked out when listed.
	Active     bool       `json:"active"`
	ActiveTill *time.Time `json:"active_until,omitempty"`
	Next       *time.Time `json:"next,omitempty"` // the next start, if any
	NextEnd    *time.Time `json:"next_end,omitempty"`
}

// check validates a window; it returns the weekly window's length.
func (m *Maintenance) check() (time.Duration, error) {
	if strings.TrimSpace(m.Title) == "" {
		return 0, errors.New("say what the maintenance is (title)")
	}
	if _, err := alerting.ParseMatchers(m.Matchers); err != nil {
		return 0, err
	}
	switch {
	case m.Weekly != nil && (m.Start != nil || m.End != nil):
		return 0, errors.New("a window is either one-off (start, end) or weekly, not both")
	case m.Weekly == nil:
		if m.Start == nil || m.End == nil || !m.End.After(*m.Start) {
			return 0, errors.New("a one-off window needs a start and a later end")
		}
		if m.End.Sub(*m.Start) > 31*24*time.Hour {
			return 0, errors.New("a one-off window lasts at most 31 days")
		}
		return 0, nil
	}
	w := m.Weekly
	if len(w.Days) == 0 {
		return 0, errors.New("a weekly window needs at least one day")
	}
	for _, d := range w.Days {
		if !slices.Contains(weekdays, d) {
			return 0, fmt.Errorf("day %q: use mon, tue, wed, thu, fri, sat, sun", d)
		}
	}
	if _, err := time.Parse("15:04", w.At); err != nil {
		return 0, errors.New("at is a time of day like 03:00")
	}
	d, err := time.ParseDuration(w.Duration)
	if err != nil || d <= 0 || d > maxMaintLength {
		return 0, errors.New("duration is like 2h, at most 168h")
	}
	if _, err := time.LoadLocation(w.TZ); err != nil {
		return 0, fmt.Errorf("time zone %q: %v", w.TZ, err)
	}
	return d, nil
}

// occurrence is the run of the window that covers now, or else the next
// one; active says which. A one-off window that has ended has none.
func (m Maintenance) occurrence(now time.Time) (start, end time.Time, active, ok bool) {
	if m.Weekly == nil {
		if m.Start == nil || m.End == nil || !now.Before(*m.End) {
			return start, end, false, false
		}
		return *m.Start, *m.End, !now.Before(*m.Start), true
	}
	w := m.Weekly
	loc, err := time.LoadLocation(w.TZ)
	if err != nil {
		return start, end, false, false
	}
	at, _ := time.Parse("15:04", w.At)
	d, _ := time.ParseDuration(w.Duration)
	local := now.In(loc)
	// Runs that started up to 7 days ago may still be going; then the next 8 days.
	for i := -7; i <= 8; i++ {
		day := time.Date(local.Year(), local.Month(), local.Day()+i, at.Hour(), at.Minute(), 0, 0, loc)
		if !slices.Contains(w.Days, weekdays[day.Weekday()]) {
			continue
		}
		s, e := day, day.Add(d)
		if now.Before(e) {
			return s, e, !now.Before(s), true
		}
	}
	return start, end, false, false
}

func (m Maintenance) withState(now time.Time) Maintenance {
	s, e, active, ok := m.occurrence(now)
	if !ok {
		return m
	}
	if active {
		m.Active, m.ActiveTill = true, &e
		// And the one after, for the status page.
		if s2, e2, _, ok2 := m.occurrence(e.Add(time.Second)); ok2 {
			m.Next, m.NextEnd = &s2, &e2
		}
		return m
	}
	m.Next, m.NextEnd = &s, &e
	return m
}

func initMaintenance(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS maintenance (name TEXT PRIMARY KEY, doc TEXT NOT NULL,
		silence_id TEXT NOT NULL DEFAULT '', occurrence INTEGER NOT NULL DEFAULT 0)`)
	return err
}

type maintRow struct {
	Maintenance
	silenceID string
	occStart  int64 // unix ms of the run the silence is for
}

func (s *Store) MaintenanceWindows() ([]maintRow, error) {
	rows, err := s.db.Query(`SELECT doc, silence_id, occurrence FROM maintenance ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []maintRow
	for rows.Next() {
		var doc string
		var r maintRow
		if err := rows.Scan(&doc, &r.silenceID, &r.occStart); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(doc), &r.Maintenance); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) PutMaintenance(m Maintenance) error {
	doc, _ := json.Marshal(m)
	_, err := s.db.Exec(`INSERT INTO maintenance (name, doc) VALUES (?, ?)
		ON CONFLICT(name) DO UPDATE SET doc = excluded.doc`, m.Name, string(doc))
	return err
}

func (s *Store) SetMaintenanceSilence(name, id string, occurrence int64) error {
	_, err := s.db.Exec(`UPDATE maintenance SET silence_id = ?, occurrence = ? WHERE name = ?`, id, occurrence, name)
	return err
}

// DeleteMaintenance removes a window and returns its silence, to end it.
func (s *Store) DeleteMaintenance(name string) (silenceID string, found bool, err error) {
	err = s.db.QueryRow(`SELECT silence_id FROM maintenance WHERE name = ?`, name).Scan(&silenceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	_, err = s.db.Exec(`DELETE FROM maintenance WHERE name = ?`, name)
	return silenceID, true, err
}

func (s *Server) maintenanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/maintenance", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.maintenanceNow(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, list)
	}))
	mux.HandleFunc("PUT /api/v1/maintenance/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var m Maintenance
		if !readJSON(w, r, &m) {
			return
		}
		m.Name = r.PathValue("name")
		if !maintNameRe.MatchString(m.Name) {
			http.Error(w, "the name is lowercase letters, digits, '.', '_' and '-', up to 63 characters", http.StatusBadRequest)
			return
		}
		if m.Weekly != nil && m.Weekly.TZ == "" {
			m.Weekly.TZ = "UTC"
		}
		if _, err := m.check(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m.Author, m.Updated = author(r), time.Now()
		m.Active, m.ActiveTill, m.Next, m.NextEnd = false, nil, nil, nil
		if err := s.store.PutMaintenance(m); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Apply at once rather than at the next tick: a window saved to
		// start now silences now, one moved away stops silencing now.
		s.syncMaintenance(r.Context(), time.Now())
		writeJSON(w, m.withState(time.Now()))
	}))
	mux.HandleFunc("DELETE /api/v1/maintenance/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, found, err := s.store.DeleteMaintenance(r.PathValue("name"))
		if err == nil && found {
			err = s.am.ExpireSilence(r.Context(), id)
		}
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such maintenance window", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

// maintenanceNow lists the windows with where each stands; one-off windows
// that ended more than a week ago are left out.
func (s *Server) maintenanceNow(now time.Time) ([]Maintenance, error) {
	rows, err := s.store.MaintenanceWindows()
	if err != nil {
		return nil, err
	}
	out := make([]Maintenance, 0, len(rows))
	for _, r := range rows {
		if r.Weekly == nil && r.End != nil && now.Sub(*r.End) > 7*24*time.Hour {
			continue
		}
		out = append(out, r.withState(now))
	}
	return out, nil
}

func (s *Server) maintenanceLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.syncMaintenance(ctx, time.Now())
		s.syncIgnores(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// syncMaintenance keeps one silence per running occurrence: made when it
// starts (the contacts are told), its end kept in step with the window,
// and ended early when the window is moved or shortened.
func (s *Server) syncMaintenance(ctx context.Context, now time.Time) {
	s.maintMu.Lock()
	defer s.maintMu.Unlock()
	rows, err := s.store.MaintenanceWindows()
	if err != nil {
		s.log.Warn("reading maintenance windows failed", "err", err)
		return
	}
	for _, r := range rows {
		start, end, active, ok := r.occurrence(now)
		if !ok || !active {
			if s.am.SilenceActive(ctx, r.silenceID) {
				if err := s.am.ExpireSilence(ctx, r.silenceID); err != nil {
					s.log.Warn("ending a maintenance silence failed", "window", r.Name, "err", err)
				}
			}
			continue
		}
		ms, err := alerting.ParseMatchers(r.Matchers)
		if err != nil {
			continue
		}
		same := r.occStart == start.UnixMilli() && s.am.SilenceActive(ctx, r.silenceID)
		id := ""
		if same {
			id = r.silenceID // keep it, but follow changes to the window
		}
		comment := "Maintenance: " + r.Title
		newID, err := s.am.SetSilence(ctx, id, ms, start, end, "maintenance:"+r.Name, comment)
		if err != nil {
			s.log.Warn("silencing for maintenance failed", "window", r.Name, "err", err)
			continue
		}
		if newID == r.silenceID && same {
			continue
		}
		if err := s.store.SetMaintenanceSilence(r.Name, newID, start.UnixMilli()); err != nil {
			s.log.Warn("recording a maintenance silence failed", "window", r.Name, "err", err)
		}
		if !same {
			s.am.NotifySilence(context.WithoutCancel(ctx), newID)
		}
	}
}
