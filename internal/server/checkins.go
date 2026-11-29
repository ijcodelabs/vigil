package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/promwire"
)

// Check-ins: a job (a backup, a cron task, a nightly export) calls vigil
// when it finishes, and vigil alerts when a call is late or says the job
// failed. Each check-in has its own token, shown once, so a job can only
// report for itself. The state is written every 30 s as
// vigil_checkin_state{checkin, state, severity} for the built-in
// CheckinMissed and CheckinFailed rules.
//
// ("Heartbeat" already means an agent's liveness in vigil, hence the name.)

const (
	minCheckinInterval = time.Minute
	maxCheckinInterval = 35 * 24 * time.Hour
	maxCheckinGrace    = 7 * 24 * time.Hour
	defaultGrace       = 5 * time.Minute
	keepPings          = 100 // per check-in
	// A start older than this is not used to time the run that ends now.
	maxRunTime = 24 * time.Hour
)

var checkinNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// Check-in states, in vigil_checkin_state{state}.
var checkinStates = []string{"new", "ok", "running", "late", "failed"}

// Checkin is a check-in as the API shows it.
type Checkin struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Interval    int64     `json:"interval_seconds"` // how often the job runs
	Grace       int64     `json:"grace_seconds"`    // how late it may be
	Severity    string    `json:"severity"`         // of its alerts
	Created     time.Time `json:"created"`
	Author      string    `json:"author"`

	LastPing     *time.Time `json:"last_ping,omitempty"`        // any call
	LastResult   string     `json:"last_result,omitempty"`      // ok, fail or start
	LastDone     *time.Time `json:"last_done,omitempty"`        // the last ok or fail
	DoneResult   string     `json:"last_done_result,omitempty"` // ok or fail
	LastStart    *time.Time `json:"last_start,omitempty"`
	LastDuration *float64   `json:"last_duration_seconds,omitempty"`
	LastExitCode *int       `json:"last_exit_code,omitempty"`

	State string    `json:"state"` // new, ok, running, late or failed
	Due   time.Time `json:"due"`   // when it counts as late without a call
}

// CheckinPing is one call, for the history.
type CheckinPing struct {
	Time     time.Time `json:"time"`
	Result   string    `json:"result"`
	Duration *float64  `json:"duration_seconds,omitempty"`
	ExitCode *int      `json:"exit_code,omitempty"`
	From     string    `json:"from,omitempty"`
}

func initCheckins(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS checkins (name TEXT PRIMARY KEY, description TEXT NOT NULL,
		interval_s INTEGER NOT NULL, grace_s INTEGER NOT NULL, severity TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
		created INTEGER NOT NULL, author TEXT NOT NULL,
		last_ping INTEGER NOT NULL DEFAULT 0, last_result TEXT NOT NULL DEFAULT '', last_done INTEGER NOT NULL DEFAULT 0,
		done_result TEXT NOT NULL DEFAULT '',
		last_start INTEGER NOT NULL DEFAULT 0, last_duration_ms INTEGER, last_exit_code INTEGER)`)
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS checkin_pings (name TEXT NOT NULL, at INTEGER NOT NULL, result TEXT NOT NULL,
			duration_ms INTEGER, exit_code INTEGER, addr TEXT NOT NULL)`)
	}
	if err == nil {
		_, err = db.Exec(`CREATE INDEX IF NOT EXISTS checkin_pings_name ON checkin_pings (name, at)`)
	}
	return err
}

const checkinCols = `name, description, interval_s, grace_s, severity, created, author, last_ping, last_result, last_done,
	done_result, last_start, last_duration_ms, last_exit_code`

func scanCheckin(row interface{ Scan(...any) error }) (Checkin, error) {
	var c Checkin
	var created, ping, done, start int64
	var dur, code sql.NullInt64
	err := row.Scan(&c.Name, &c.Description, &c.Interval, &c.Grace, &c.Severity, &created, &c.Author, &ping, &c.LastResult,
		&done, &c.DoneResult, &start, &dur, &code)
	if err != nil {
		return c, err
	}
	c.Created = time.UnixMilli(created)
	at := func(ms int64) *time.Time {
		if ms == 0 {
			return nil
		}
		t := time.UnixMilli(ms)
		return &t
	}
	c.LastPing, c.LastDone, c.LastStart = at(ping), at(done), at(start)
	if dur.Valid {
		d := float64(dur.Int64) / 1000
		c.LastDuration = &d
	}
	if code.Valid {
		v := int(code.Int64)
		c.LastExitCode = &v
	}
	return c, nil
}

func (s *Store) Checkins() ([]Checkin, error) {
	rows, err := s.db.Query(`SELECT ` + checkinCols + ` FROM checkins ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checkin
	for rows.Next() {
		c, err := scanCheckin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Checkin(name string) (Checkin, bool, error) {
	c, err := scanCheckin(s.db.QueryRow(`SELECT `+checkinCols+` FROM checkins WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// PutCheckin creates a check-in (tokenHash set) or changes its settings
// (tokenHash empty: the token stays).
func (s *Store) PutCheckin(c Checkin, tokenHash string) error {
	if tokenHash != "" {
		_, err := s.db.Exec(`INSERT INTO checkins (name, description, interval_s, grace_s, severity, token_hash, created, author)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.Name, c.Description, c.Interval, c.Grace, c.Severity, tokenHash,
			c.Created.UnixMilli(), c.Author)
		return err
	}
	_, err := s.db.Exec(`UPDATE checkins SET description = ?, interval_s = ?, grace_s = ?, severity = ?, author = ? WHERE name = ?`,
		c.Description, c.Interval, c.Grace, c.Severity, c.Author, c.Name)
	return err
}

func (s *Store) SetCheckinToken(name, tokenHash string) (bool, error) {
	res, err := s.db.Exec(`UPDATE checkins SET token_hash = ? WHERE name = ?`, tokenHash, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) DeleteCheckin(name string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM checkins WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_, err = s.db.Exec(`DELETE FROM checkin_pings WHERE name = ?`, name)
	}
	return n > 0, err
}

// CheckinForToken names the check-in a token belongs to.
func (s *Store) CheckinForToken(tokenHash string) (string, error) {
	var name string
	err := s.db.QueryRow(`SELECT name FROM checkins WHERE token_hash = ?`, tokenHash).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// RecordPing stores a call. A start is remembered to time the run; an ok
// or fail ends the run and is timed from that start, if there is one.
func (s *Store) RecordPing(name, result string, exitCode *int, addr string, at time.Time) error {
	c, found, err := s.Checkin(name)
	if err != nil || !found {
		return err
	}
	var dur *int64
	ms := at.UnixMilli()
	var q string
	var args []any
	if result != "start" {
		if c.LastStart != nil && (c.LastDone == nil || c.LastStart.After(*c.LastDone)) && at.Sub(*c.LastStart) <= maxRunTime {
			d := at.Sub(*c.LastStart).Milliseconds()
			dur = &d
		}
		q = `UPDATE checkins SET last_ping = ?, last_result = ?, last_done = ?, done_result = ?, last_duration_ms = ?,
			last_exit_code = ? WHERE name = ?`
		args = []any{ms, result, ms, result, dur, exitCode, name}
	} else {
		q = `UPDATE checkins SET last_ping = ?, last_result = ?, last_start = ? WHERE name = ?`
		args = []any{ms, result, ms, name}
	}
	if _, err := s.db.Exec(q, args...); err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO checkin_pings (name, at, result, duration_ms, exit_code, addr) VALUES (?, ?, ?, ?, ?, ?)`,
		name, ms, result, dur, exitCode, addr); err != nil {
		return err
	}
	// Keep the latest keepPings.
	_, err = s.db.Exec(`DELETE FROM checkin_pings WHERE name = ? AND at < (SELECT MIN(at) FROM
		(SELECT at FROM checkin_pings WHERE name = ? ORDER BY at DESC LIMIT ?))`, name, name, keepPings)
	return err
}

func (s *Store) CheckinPings(name string, limit int) ([]CheckinPing, error) {
	rows, err := s.db.Query(`SELECT at, result, duration_ms, exit_code, addr FROM checkin_pings WHERE name = ?
		ORDER BY at DESC LIMIT ?`, name, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckinPing
	for rows.Next() {
		var p CheckinPing
		var at int64
		var dur, code sql.NullInt64
		if err := rows.Scan(&at, &p.Result, &dur, &code, &p.From); err != nil {
			return nil, err
		}
		p.Time = time.UnixMilli(at)
		if dur.Valid {
			d := float64(dur.Int64) / 1000
			p.Duration = &d
		}
		if code.Valid {
			v := int(code.Int64)
			p.ExitCode = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// withState works out where a check-in stands at now. A failed run stays
// failed until a run succeeds. Otherwise it is late once interval + grace
// have passed since the last finished run (or since it was created, for a
// job that has never called).
func (c Checkin) withState(now time.Time) Checkin {
	ref := c.Created
	if c.LastDone != nil {
		ref = *c.LastDone
	}
	c.Due = ref.Add(time.Duration(c.Interval+c.Grace) * time.Second)
	switch {
	case c.DoneResult == "fail":
		c.State = "failed"
	case now.After(c.Due):
		c.State = "late"
	case c.LastStart != nil && (c.LastDone == nil || c.LastStart.After(*c.LastDone)):
		c.State = "running"
	case c.LastDone == nil:
		c.State = "new"
	default:
		c.State = "ok"
	}
	return c
}

func (s *Server) checkinRoutes(mux *http.ServeMux) {
	// The job's call. Its token is the only credential; GET is there for
	// tools that can only fetch a URL. Query: result=ok|fail|start,
	// exit_code=N (not 0 means fail).
	ping := func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		tok := bearer(r)
		owner := ""
		if tok != "" {
			var err error
			if owner, err = s.store.CheckinForToken(hashToken(tok)); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if owner == "" || owner != name {
			http.Error(w, "unauthorized: send the check-in's token as Authorization: Bearer <token>", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		result := q.Get("result")
		var code *int
		if v := q.Get("exit_code"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				http.Error(w, "exit_code is a number", http.StatusBadRequest)
				return
			}
			code = &n
			if result == "" {
				result = "ok"
				if n != 0 {
					result = "fail"
				}
			}
		}
		switch result {
		case "":
			result = "ok"
		case "ok", "fail", "start":
		default:
			http.Error(w, "result is ok, fail or start", http.StatusBadRequest)
			return
		}
		if err := s.store.RecordPing(name, result, code, s.clientAddr(r), time.Now()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok\n"))
	}
	mux.HandleFunc("POST /api/v1/checkins/{name}/ping", ping)
	mux.HandleFunc("GET /api/v1/checkins/{name}/ping", ping)

	mux.HandleFunc("GET /api/v1/checkins", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.store.Checkins()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		now := time.Now()
		out := make([]Checkin, 0, len(list))
		for _, c := range list {
			out = append(out, c.withState(now))
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("GET /api/v1/checkins/{name}", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		c, found, err := s.store.Checkin(r.PathValue("name"))
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		case !found:
			http.Error(w, "no such check-in", http.StatusNotFound)
			return
		}
		pings, err := s.store.CheckinPings(c.Name, keepPings)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"checkin": c.withState(time.Now()), "pings": pings})
	}))
	mux.HandleFunc("PUT /api/v1/checkins/{name}", s.admin(s.putCheckin))
	mux.HandleFunc("POST /api/v1/checkins/{name}/token", s.admin(func(w http.ResponseWriter, r *http.Request) {
		tok := randomToken()
		found, err := s.store.SetCheckinToken(r.PathValue("name"), hashToken(tok))
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such check-in", http.StatusNotFound)
		default:
			writeJSON(w, map[string]string{"token": tok})
		}
	}))
	mux.HandleFunc("DELETE /api/v1/checkins/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		found, err := s.store.DeleteCheckin(r.PathValue("name"))
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such check-in", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

// putCheckin creates a check-in (the answer holds its token, shown only
// this once) or changes an existing one's settings.
func (s *Server) putCheckin(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !checkinNameRe.MatchString(name) {
		http.Error(w, "the name is lowercase letters, digits, '.', '_' and '-', up to 63 characters", http.StatusBadRequest)
		return
	}
	var in struct {
		Description string `json:"description"`
		Interval    string `json:"interval"` // a duration: 24h, 15m
		Grace       string `json:"grace"`
		Severity    string `json:"severity"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	iv, err := time.ParseDuration(in.Interval)
	if err != nil || iv < minCheckinInterval || iv > maxCheckinInterval {
		http.Error(w, "interval is how often the job runs, from 1m to 840h (35 days), e.g. 24h", http.StatusBadRequest)
		return
	}
	grace := defaultGrace
	if in.Grace != "" {
		if grace, err = time.ParseDuration(in.Grace); err != nil || grace < 0 || grace > maxCheckinGrace {
			http.Error(w, "grace is how late the job may be, from 0 to 168h, e.g. 30m", http.StatusBadRequest)
			return
		}
	}
	switch in.Severity {
	case "":
		in.Severity = "warning"
	case "info", "warning", "critical":
	default:
		http.Error(w, "severity is info, warning or critical", http.StatusBadRequest)
		return
	}
	c := Checkin{Name: name, Description: strings.TrimSpace(in.Description), Interval: int64(iv / time.Second),
		Grace: int64(grace / time.Second), Severity: in.Severity, Created: time.Now(), Author: author(r)}
	_, found, err := s.store.Checkin(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if found {
		if err := s.store.PutCheckin(c, ""); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"name": name, "created": false})
		return
	}
	tok := randomToken()
	if err := s.store.PutCheckin(c, hashToken(tok)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"name": name, "created": true, "token": tok})
}

// checkinLoop writes every check-in's state for the built-in rules. Every
// state is written, 1 for the current one and 0 for the others, so a
// check-in that recovers stops matching at once rather than when the old
// series goes stale.
func (s *Server) checkinLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			list, err := s.store.Checkins()
			if err != nil || len(list) == 0 {
				continue
			}
			samples := checkinSamples(list, now)
			if err := s.forward(ctx, "", promwire.Encode(samples)); err != nil && ctx.Err() == nil {
				s.log.Warn("writing check-in states failed", "err", err)
			}
		}
	}
}

func checkinSamples(list []Checkin, now time.Time) []model.Sample {
	ts := now.UnixMilli()
	var out []model.Sample
	for _, c := range list {
		c = c.withState(now)
		for _, st := range checkinStates {
			v := 0.0
			if st == c.State {
				v = 1
			}
			out = append(out, model.Sample{Name: "vigil_checkin_state",
				Labels: map[string]string{"checkin": c.Name, "state": st, "severity": c.Severity}, Value: v, TS: ts})
		}
		if c.LastDone != nil {
			out = append(out, model.Sample{Name: "vigil_checkin_last_done_timestamp_seconds",
				Labels: map[string]string{"checkin": c.Name}, Value: float64(c.LastDone.Unix()), TS: ts})
		}
		if c.LastDuration != nil {
			out = append(out, model.Sample{Name: "vigil_checkin_duration_seconds",
				Labels: map[string]string{"checkin": c.Name}, Value: *c.LastDuration, TS: ts})
		}
	}
	return out
}
