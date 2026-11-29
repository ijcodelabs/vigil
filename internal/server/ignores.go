package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// Ignored alerts: alerts that are wrong on purpose (a backend switched off,
// a test host) and should stay quiet until someone says otherwise. Each is
// a silence the server keeps renewing, so nobody has to make a new one
// every week; it lasts until "Stop ignoring". Like any silence it holds
// back notifications and marks the incidents silenced, and the contacts
// are told once when it is made.

const (
	ignoreSpan  = 30 * 24 * time.Hour // each silence's length
	ignoreRenew = 25 * 24 * time.Hour // renewed when less than this is left
)

// Ignore is one ignored set of alerts.
type Ignore struct {
	ID       int64     `json:"id"`
	Matchers []string  `json:"matchers"`
	Reason   string    `json:"reason"`
	Author   string    `json:"author"`
	Created  time.Time `json:"created"`
	Active   bool      `json:"active"` // its silence is in effect
}

func initIgnores(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS ignores (id INTEGER PRIMARY KEY AUTOINCREMENT, matchers TEXT NOT NULL,
		reason TEXT NOT NULL, author TEXT NOT NULL, created INTEGER NOT NULL, silence_id TEXT NOT NULL DEFAULT '',
		silence_end INTEGER NOT NULL DEFAULT 0)`)
	return err
}

type ignoreRow struct {
	Ignore
	silenceID  string
	silenceEnd time.Time
}

func (s *Store) Ignores() ([]ignoreRow, error) {
	rows, err := s.db.Query(`SELECT id, matchers, reason, author, created, silence_id, silence_end FROM ignores ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ignoreRow
	for rows.Next() {
		var r ignoreRow
		var ms string
		var created, end int64
		if err := rows.Scan(&r.ID, &ms, &r.Reason, &r.Author, &created, &r.silenceID, &end); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(ms), &r.Matchers)
		r.Created, r.silenceEnd = time.Unix(created, 0), time.Unix(end, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) AddIgnore(i Ignore) (int64, error) {
	ms, _ := json.Marshal(i.Matchers)
	res, err := s.db.Exec(`INSERT INTO ignores (matchers, reason, author, created) VALUES (?, ?, ?, ?)`,
		string(ms), i.Reason, i.Author, i.Created.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SetIgnoreSilence(id int64, silenceID string, end time.Time) error {
	_, err := s.db.Exec(`UPDATE ignores SET silence_id = ?, silence_end = ? WHERE id = ?`, silenceID, end.Unix(), id)
	return err
}

func (s *Store) DeleteIgnore(id int64) (silenceID string, found bool, err error) {
	err = s.db.QueryRow(`SELECT silence_id FROM ignores WHERE id = ?`, id).Scan(&silenceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	_, err = s.db.Exec(`DELETE FROM ignores WHERE id = ?`, id)
	return silenceID, true, err
}

func (s *Server) ignoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/ignores", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.store.Ignores()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out := make([]Ignore, 0, len(rows))
		for _, row := range rows {
			row.Active = s.am.SilenceActive(r.Context(), row.silenceID)
			out = append(out, row.Ignore)
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("POST /api/v1/ignores", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var in Ignore
		if !readJSON(w, r, &in) {
			return
		}
		in.Reason = strings.TrimSpace(in.Reason)
		if in.Reason == "" || len(in.Reason) > 300 {
			http.Error(w, "say why these alerts can be ignored (up to 300 characters)", http.StatusBadRequest)
			return
		}
		if _, err := alerting.ParseMatchers(in.Matchers); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		in.Author, in.Created = author(r), time.Now()
		id, err := s.store.AddIgnore(in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.syncIgnores(r.Context(), time.Now())
		in.ID, in.Active = id, true
		writeJSON(w, in)
	}))
	mux.HandleFunc("DELETE /api/v1/ignores/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		sid, found, err := s.store.DeleteIgnore(id)
		if err == nil && found {
			err = s.am.ExpireSilence(r.Context(), sid)
		}
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such ignore", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

// syncIgnores makes each ignore's silence, renews it before it ends, and
// makes it again if someone ended it under Silences: an ignore lasts until
// it is removed here. It runs with the maintenance loop.
func (s *Server) syncIgnores(ctx context.Context, now time.Time) {
	s.ignoreMu.Lock()
	defer s.ignoreMu.Unlock()
	rows, err := s.store.Ignores()
	if err != nil {
		s.log.Warn("reading ignored alerts failed", "err", err)
		return
	}
	for _, r := range rows {
		active := s.am.SilenceActive(ctx, r.silenceID)
		if active && r.silenceEnd.Sub(now) > ignoreRenew {
			continue
		}
		ms, err := alerting.ParseMatchers(r.Matchers)
		if err != nil {
			continue
		}
		id := ""
		if active {
			id = r.silenceID
		}
		end := now.Add(ignoreSpan)
		newID, err := s.am.SetSilence(ctx, id, ms, now, end, "ignore:"+r.Author, "Ignored until removed: "+r.Reason)
		if err != nil {
			s.log.Warn("silencing an ignored alert failed", "ignore", r.ID, "err", err)
			continue
		}
		if err := s.store.SetIgnoreSilence(r.ID, newID, end); err != nil {
			s.log.Warn("recording an ignore's silence failed", "ignore", r.ID, "err", err)
		}
		if r.silenceID == "" { // the first one: tell the contacts, once
			s.am.NotifySilence(context.WithoutCancel(ctx), newID)
		}
	}
}
