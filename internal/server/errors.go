package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/errtrack"
)

// Error tracking: every minute the server reads the error lines that came
// in since its last pass (and failed spans with an exception, when there
// is a trace store), gives each a fingerprint (internal/errtrack) and
// counts it against an issue. An issue someone resolved that is seen
// again opens again as a regression and raises an alert; an ignored one
// is counted and never alerts.
//
// The scan reads the stores rather than the agents' batches on their way
// in: ingest stays as fast as it is, a missed minute is read on the next
// pass, and lines from tools that write to the log store directly count
// too.

const (
	errorEvery     = time.Minute
	errorLag       = 30 * time.Second // lines arrive late; read up to this long ago
	errorFirstLook = time.Hour        // the first pass looks this far back
	errorMaxBack   = 24 * time.Hour   // after a long stop, no further than this
	errorMaxLines  = 5000             // lines per pass and origin, unless set
	errorMaxIssues = 10000            // beyond this, new fingerprints are counted, not kept
	errorExample   = 8 << 10          // bytes of the last example kept
	errorKeepHours = 14 * 24          // hourly counts kept
	errorAlertTTL  = 10 * time.Minute // a raised alert ends by itself after this
)

// errorLevels are the level values that make a line an error. Journald's
// priorities (emerg, alert, crit, error), OTLP's (error, fatal) and what
// loggers write themselves, in any case.
const errorLevels = `level:~"(?i)^(err|error|fatal|crit|critical|alert|emerg|emergency|panic|severe)$"`

// unlevelled finds errors in lines without a level, such as a container's
// stderr: a panic, a traceback or a stack frame joined to the line.
const unlevelled = `(level:"" _msg:~"(^|\\n)(panic: |fatal error: |Traceback \\(most recent call last\\):|goroutine \\d+ \\[running\\]:)|\\n\\s+at \\S")`

// serviceFields name where a line came from, the first one set wins.
var serviceFields = []string{"service", "app", "container", "pod", "unit", "identifier"}

// releaseFields hold the version of the program that wrote the line.
var releaseFields = []string{"service.version", "service_version", "version", "release", "app_version"}

// Issue is one fault and what is known about it.
type Issue struct {
	ID           int64     `json:"id"`
	Fingerprint  string    `json:"fingerprint"`
	Origin       string    `json:"origin"` // logs or traces
	Type         string    `json:"type,omitempty"`
	Title        string    `json:"title"`
	ServiceField string    `json:"service_field,omitempty"` // which field named the service: app, container…
	Service      string    `json:"service"`
	Lang         string    `json:"lang,omitempty"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	Count        int64     `json:"count"`
	Example      string    `json:"example"`
	ExampleAgent string    `json:"example_agent,omitempty"`
	FirstRelease string    `json:"first_release,omitempty"`
	LastRelease  string    `json:"last_release,omitempty"`
	Status       string    `json:"status"` // open, resolved, ignored
	StatusAt     time.Time `json:"status_at,omitzero"`
	StatusBy     string    `json:"status_by,omitempty"`
	Regressions  int       `json:"regressions"`
	RegressedAt  time.Time `json:"regressed_at,omitzero"`
	// Regression: open because it came back after being resolved.
	Regression bool   `json:"regression"`
	Query      string `json:"query"` // LogsQL that finds its lines in Explore
	// Hours is the last 24 hours' counts, oldest first, in the list.
	Hours []int64 `json:"hours,omitempty"`
}

// errorSeen is one error the scan found.
type errorSeen struct {
	at                  time.Time
	err                 errtrack.Error
	fp                  string
	origin              string
	field, service      string
	agent, release, raw string
	query               string
}

// issueEvent is what a pass found worth an alert.
type issueEvent struct {
	issue Issue
	kind  string // new or regression
}

// ErrorScan is how the scan goes, for the page.
type ErrorScan struct {
	Enabled  bool      `json:"enabled"`
	Origins  []string  `json:"origins"`
	LastRun  time.Time `json:"last_run,omitzero"`
	Lines    int64     `json:"lines"`   // read since the server started
	Skipped  int64     `json:"skipped"` // over max_lines in a pass, since the server started
	Overflow int64     `json:"overflow"`
	Error    string    `json:"error,omitempty"`
}

type errorScanState struct {
	lastRun                  atomic.Int64
	lines, skipped, overflow atomic.Int64
	lastErr                  atomic.Pointer[string]
}

func initErrors(db *sql.DB) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS error_issues (id INTEGER PRIMARY KEY AUTOINCREMENT, fingerprint TEXT NOT NULL UNIQUE,
			origin TEXT NOT NULL, type TEXT NOT NULL, title TEXT NOT NULL, service_field TEXT NOT NULL, service TEXT NOT NULL,
			lang TEXT NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, count INTEGER NOT NULL,
			example TEXT NOT NULL, example_agent TEXT NOT NULL, first_release TEXT NOT NULL, last_release TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'open', status_at INTEGER NOT NULL DEFAULT 0, status_by TEXT NOT NULL DEFAULT '',
			regressions INTEGER NOT NULL DEFAULT 0, regressed_at INTEGER NOT NULL DEFAULT 0, query TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS error_issues_last ON error_issues (last_seen)`,
		`CREATE TABLE IF NOT EXISTS error_counts (issue INTEGER NOT NULL, hour INTEGER NOT NULL, n INTEGER NOT NULL,
			PRIMARY KEY (issue, hour))`,
		`CREATE INDEX IF NOT EXISTS error_counts_hour ON error_counts (hour)`,
		// Where each origin's scan has read up to, so a restart neither
		// counts lines twice nor misses the minutes it was down.
		`CREATE TABLE IF NOT EXISTS error_scan (origin TEXT PRIMARY KEY, position INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

const issueCols = `id, fingerprint, origin, type, title, service_field, service, lang, first_seen, last_seen, count, example,
	example_agent, first_release, last_release, status, status_at, status_by, regressions, regressed_at, query`

func scanIssue(row interface{ Scan(...any) error }) (Issue, error) {
	var i Issue
	var first, last, statusAt, regressed int64
	err := row.Scan(&i.ID, &i.Fingerprint, &i.Origin, &i.Type, &i.Title, &i.ServiceField, &i.Service, &i.Lang, &first, &last,
		&i.Count, &i.Example, &i.ExampleAgent, &i.FirstRelease, &i.LastRelease, &i.Status, &statusAt, &i.StatusBy,
		&i.Regressions, &regressed, &i.Query)
	if err != nil {
		return i, err
	}
	i.FirstSeen, i.LastSeen = time.UnixMilli(first), time.UnixMilli(last)
	if statusAt > 0 {
		i.StatusAt = time.UnixMilli(statusAt)
	}
	if regressed > 0 {
		i.RegressedAt = time.UnixMilli(regressed)
	}
	i.Regression = i.Status == "open" && regressed > 0
	return i, nil
}

func (s *Store) errorPosition(origin string) (time.Time, error) {
	var ns int64
	err := s.db.QueryRow(`SELECT position FROM error_scan WHERE origin = ?`, origin).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns), nil
}

// IssueFilter is what the list asks for.
type IssueFilter struct {
	Status  string // open (default), resolved, ignored or all
	Service string
	Text    string // in the title, type or service
	Sort    string // last_seen (default), count, first_seen
	Limit   int
}

func (s *Store) Issues(f IssueFilter) ([]Issue, error) {
	q := `SELECT ` + issueCols + ` FROM error_issues WHERE 1=1`
	var args []any
	if f.Status != "all" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.Service != "" {
		q += ` AND service = ?`
		args = append(args, f.Service)
	}
	if f.Text != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(f.Text)) + "%"
		q += ` AND (lower(title) LIKE ? ESCAPE '\' OR lower(type) LIKE ? ESCAPE '\' OR lower(service) LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}
	switch f.Sort {
	case "count":
		q += ` ORDER BY count DESC, last_seen DESC`
	case "first_seen":
		q += ` ORDER BY first_seen DESC`
	default:
		q += ` ORDER BY last_seen DESC`
	}
	q += ` LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Issue{}
	for rows.Next() {
		i, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (s *Store) Issue(id int64) (Issue, bool, error) {
	i, err := scanIssue(s.db.QueryRow(`SELECT `+issueCols+` FROM error_issues WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// IssueServices lists the services that have issues, for the filter.
func (s *Store) IssueServices() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT service FROM error_issues ORDER BY service`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// IssueHours gives hourly counts from the hour from on, for the given
// issues (all when ids is nil): issue -> hour -> count.
func (s *Store) IssueHours(ids []int64, from int64) (map[int64]map[int64]int64, error) {
	q := `SELECT issue, hour, n FROM error_counts WHERE hour >= ?`
	args := []any{from}
	if ids != nil {
		if len(ids) == 0 {
			return map[int64]map[int64]int64{}, nil
		}
		q += ` AND issue IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[int64]int64{}
	for rows.Next() {
		var id, h, n int64
		if err := rows.Scan(&id, &h, &n); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[int64]int64{}
		}
		out[id][h] = n
	}
	return out, rows.Err()
}

// SetIssueStatus resolves, ignores or reopens an issue by hand. It clears
// the regression flag: someone has looked at it.
func (s *Store) SetIssueStatus(id int64, status, by string, now time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE error_issues SET status = ?, status_at = ?, status_by = ?, regressed_at = 0 WHERE id = ?`,
		status, now.UnixMilli(), by, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// recordErrors counts what a pass found against the issues, in one
// transaction with the new position of the scan, and says which issues
// are new and which came back. maxIssues bounds how many issues there
// can be; the second result is how many errors found no room.
func (s *Store) recordErrors(origin string, position time.Time, seen []errorSeen, now time.Time, maxIssues int) ([]issueEvent, int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()

	type group struct {
		first, last errorSeen // by time
		n           int64
		hours       map[int64]int64
		release     string // of the latest line that had one
		firstRel    string
	}
	groups := map[string]*group{}
	var order []string
	for _, e := range seen {
		g := groups[e.fp]
		if g == nil {
			g = &group{first: e, last: e, hours: map[int64]int64{}}
			groups[e.fp] = g
			order = append(order, e.fp)
		}
		g.n++
		g.hours[e.at.Unix()/3600]++
		if e.at.Before(g.first.at) {
			g.first = e
		}
		if !e.at.Before(g.last.at) {
			g.last = e
		}
		if e.release != "" {
			if g.firstRel == "" {
				g.firstRel = e.release
			}
			g.release = e.release
		}
	}
	var total int
	if err := tx.QueryRow(`SELECT count(*) FROM error_issues`).Scan(&total); err != nil {
		return nil, 0, err
	}
	var events []issueEvent
	overflow := 0
	for _, fp := range order {
		g := groups[fp]
		i, err := scanIssue(tx.QueryRow(`SELECT `+issueCols+` FROM error_issues WHERE fingerprint = ?`, fp))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if total >= maxIssues {
				overflow += int(g.n)
				continue
			}
			e := g.last
			res, err := tx.Exec(`INSERT INTO error_issues (fingerprint, origin, type, title, service_field, service, lang,
				first_seen, last_seen, count, example, example_agent, first_release, last_release, query)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				fp, e.origin, e.err.Type, e.err.Title(), e.field, e.service, e.err.Lang, g.first.at.UnixMilli(), e.at.UnixMilli(),
				g.n, e.raw, e.agent, g.firstRel, g.release, e.query)
			if err != nil {
				return nil, 0, err
			}
			total++
			if i.ID, err = res.LastInsertId(); err != nil {
				return nil, 0, err
			}
			i, err = scanIssue(tx.QueryRow(`SELECT `+issueCols+` FROM error_issues WHERE id = ?`, i.ID))
			if err != nil {
				return nil, 0, err
			}
			events = append(events, issueEvent{i, "new"})
		case err != nil:
			return nil, 0, err
		default:
			last := max(i.LastSeen.UnixMilli(), g.last.at.UnixMilli())
			example, agent := i.Example, i.ExampleAgent
			if !g.last.at.Before(i.LastSeen) {
				example, agent = g.last.raw, g.last.agent
			}
			rel := i.LastRelease
			if g.release != "" {
				rel = g.release
			}
			firstRel := i.FirstRelease
			if firstRel == "" {
				firstRel = g.firstRel
			}
			// Back after it was resolved: a line written after the
			// resolution, not one that was only read after it.
			back := i.Status == "resolved" && g.last.at.After(i.StatusAt)
			if back {
				_, err = tx.Exec(`UPDATE error_issues SET last_seen = ?, count = count + ?, example = ?, example_agent = ?,
					first_release = ?, last_release = ?, status = 'open', status_at = ?, status_by = '', regressions = regressions + 1,
					regressed_at = ? WHERE id = ?`, last, g.n, example, agent, firstRel, rel, now.UnixMilli(), now.UnixMilli(), i.ID)
			} else {
				_, err = tx.Exec(`UPDATE error_issues SET last_seen = ?, count = count + ?, example = ?, example_agent = ?,
					first_release = ?, last_release = ? WHERE id = ?`, last, g.n, example, agent, firstRel, rel, i.ID)
			}
			if err != nil {
				return nil, 0, err
			}
			if back {
				i, err = scanIssue(tx.QueryRow(`SELECT `+issueCols+` FROM error_issues WHERE id = ?`, i.ID))
				if err != nil {
					return nil, 0, err
				}
				events = append(events, issueEvent{i, "regression"})
			}
		}
		for h, n := range g.hours {
			if _, err := tx.Exec(`INSERT INTO error_counts (issue, hour, n) VALUES (?, ?, ?)
				ON CONFLICT (issue, hour) DO UPDATE SET n = n + excluded.n`, i.ID, h, n); err != nil {
				return nil, 0, err
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM error_counts WHERE hour < ?`, now.Unix()/3600-errorKeepHours); err != nil {
		return nil, 0, err
	}
	if _, err := tx.Exec(`INSERT INTO error_scan (origin, position) VALUES (?, ?)
		ON CONFLICT (origin) DO UPDATE SET position = excluded.position`, origin, position.UnixNano()); err != nil {
		return nil, 0, err
	}
	return events, overflow, tx.Commit()
}

func (s *Server) errorsOn() bool {
	e := s.cfg.ErrorTracking.Enabled
	return e == nil || *e
}

// errorFilter is the LogsQL that finds error lines. Security detections
// have their own alerts and are left out.
func (s *Server) errorFilter() string {
	f := `(` + errorLevels + ` OR ` + unlevelled + `) -source:=security -source:=profile`
	if extra := strings.TrimSpace(s.cfg.ErrorTracking.Filter); extra != "" {
		f += ` (` + extra + `)`
	}
	return f
}

func (s *Server) errorLoop(ctx context.Context) {
	if !s.errorsOn() {
		return
	}
	t := time.NewTicker(errorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := s.errorPass(ctx, now); err != nil && ctx.Err() == nil {
				s.log.Warn("error tracking pass failed", "err", err)
			}
		}
	}
}

// errorPass reads what came in since the last pass from each origin.
func (s *Server) errorPass(ctx context.Context, now time.Time) error {
	s.errScan.lastRun.Store(now.UnixMilli())
	var errs []string
	origins := []string{"logs"}
	if s.traces != nil {
		origins = append(origins, "traces")
	}
	for _, origin := range origins {
		if err := s.errorPassOf(ctx, origin, now); err != nil {
			errs = append(errs, origin+": "+err.Error())
		}
	}
	msg := strings.Join(errs, "; ")
	s.errScan.lastErr.Store(&msg)
	if msg != "" {
		return errors.New(msg)
	}
	return nil
}

func (s *Server) errorPassOf(ctx context.Context, origin string, now time.Time) error {
	pos, err := s.store.errorPosition(origin)
	if err != nil {
		return err
	}
	from := now.Add(-errorFirstLook)
	if !pos.IsZero() {
		from = pos.Add(time.Nanosecond)
		if oldest := now.Add(-errorMaxBack); from.Before(oldest) {
			from = oldest
		}
	}
	to := now.Add(-errorLag)
	if !to.After(from) {
		return nil
	}
	limit := s.cfg.ErrorTracking.MaxLines
	if limit == 0 {
		limit = errorMaxLines
	}
	store, filter := s.logs, s.errorFilter()
	if origin == "traces" {
		store, filter = s.traces, `status_code:2`
	}
	rows, err := s.storeQuery(ctx, store, filter+fmt.Sprintf(` | sort by (_time) | limit %d`, limit), from, to, limit)
	if err != nil {
		return err
	}
	if len(rows) >= limit {
		// A burst: the rest of this window is counted and passed over, so
		// that the scan keeps up rather than falling further behind.
		if n, err := s.countRows(ctx, store, filter, from, to); err == nil && n > len(rows) {
			s.errScan.skipped.Add(int64(n - len(rows)))
		}
	}
	s.errScan.lines.Add(int64(len(rows)))
	seen := make([]errorSeen, 0, len(rows))
	for _, r := range rows {
		var e errorSeen
		var ok bool
		if origin == "traces" {
			e, ok = spanError(r)
		} else {
			e, ok = lineError(r)
		}
		if ok {
			seen = append(seen, e)
		}
	}
	events, overflow, err := s.store.recordErrors(origin, to, seen, now, errorMaxIssues)
	if err != nil {
		return err
	}
	s.errScan.overflow.Add(int64(overflow))
	s.raiseIssueAlerts(ctx, events, now)
	return nil
}

func (s *Server) countRows(ctx context.Context, store *url.URL, filter string, from, to time.Time) (int, error) {
	rows, err := s.storeQuery(ctx, store, filter+` | stats count() n`, from, to, 1)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return strconv.Atoi(rows[0]["n"])
}

// lineError reads an error from a log line. An OTLP record that carries
// the exception as attributes (exception.type, .message, .stacktrace,
// stored as exception_type…) is read from those.
func lineError(r map[string]string) (errorSeen, bool) {
	at, err := time.Parse(time.RFC3339Nano, r["_time"])
	if err != nil {
		return errorSeen{}, false
	}
	// Secrets are masked before anything is read from the line, so that
	// neither the example nor the title or the query holds one.
	msg := masked(r["_msg"])
	text := msg
	if st := r["exception_stacktrace"]; st != "" {
		text = masked(st)
	}
	e := errtrack.Parse(text)
	if t := r["exception_type"]; t != "" {
		e.Type = t
		if m := r["exception_message"]; m != "" {
			e.Message = masked(m)
		}
	}
	field, service := "", ""
	for _, f := range serviceFields {
		if v := r[f]; v != "" {
			field, service = f, v
			break
		}
	}
	if service == "" {
		field, service = "agent", r["agent"]
	}
	rel := ""
	for _, f := range releaseFields {
		if v := r[f]; v != "" {
			rel = v
			break
		}
	}
	return errorSeen{at: at, err: e, fp: errtrack.Fingerprint(e, field+"="+service), origin: "logs", field: field,
		service: service, agent: r["agent"], release: clean(rel, 100), raw: clean(msg, errorExample),
		query: issueQuery(field, service, e)}, true
}

// spanError reads the exception of a failed span. The trace store keeps a
// span's events as fields whose names end in the attribute's name; the
// first exception found counts. A failed span without one is left out:
// the service's error rate already counts it.
func spanError(r map[string]string) (errorSeen, bool) {
	at, err := time.Parse(time.RFC3339Nano, r["_time"])
	if err != nil {
		return errorSeen{}, false
	}
	var typ, msg, stack string
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Strings(keys) // event 0 before event 1
	for _, k := range keys {
		switch {
		case typ == "" && strings.HasSuffix(k, "exception.type"):
			typ = r[k]
		case msg == "" && strings.HasSuffix(k, "exception.message"):
			msg = r[k]
		case stack == "" && strings.HasSuffix(k, "exception.stacktrace"):
			stack = r[k]
		}
	}
	if typ == "" && msg == "" {
		return errorSeen{}, false
	}
	msg, stack = masked(msg), masked(stack)
	e := errtrack.Parse(stack)
	if stack == "" {
		e = errtrack.Parse(msg)
	}
	if typ != "" {
		e.Type = typ
	}
	e.Message = msg
	service := r["resource_attr:service.name"]
	if service == "" {
		service = "unknown"
	}
	raw := typ + ": " + msg
	if stack != "" {
		raw = stack
	}
	if name := r["name"]; name != "" {
		raw = "span " + name + "\n" + raw
	}
	return errorSeen{at: at, err: e, fp: errtrack.Fingerprint(e, "service="+service), origin: "traces", field: "service",
		service: service, agent: r["agent"], release: clean(r["resource_attr:service.version"], 100), raw: clean(raw, errorExample),
		query: fmt.Sprintf(`"resource_attr:service.name":=%s status_code:2`, strconv.Quote(service))}, true
}

// masked is a text with secrets and e-mail addresses masked, uncut.
func masked(s string) string {
	return emailRe.ReplaceAllString(outboundMask.String(s), "[email]")
}

// issueQuery is the LogsQL that finds an issue's lines in Explore: its
// source, an error level and the error's type, or for a message without
// one, lines like it (linePattern, as Context on a log line does).
func issueQuery(field, service string, e errtrack.Error) string {
	q := field + ":=" + strconv.Quote(service)
	switch {
	case e.Type != "":
		q += " _msg:" + strconv.Quote(e.Type)
	case e.Message != "":
		// The message had its secrets masked; in the store they are
		// still there, so a masked part matches any word.
		p := linePattern(e.Message)
		for _, m := range []string{`\[redacted\]`, `\[email\]`} {
			p = strings.ReplaceAll(p, m, `\S+`)
		}
		q += " _msg:~" + strconv.Quote(p)
	}
	return q
}

// raiseIssueAlerts hands regressions (and new issues, when asked for) to
// Alertmanager, the way detections are: an alert per issue that ends by
// itself, so it is sent once per regression.
func (s *Server) raiseIssueAlerts(ctx context.Context, events []issueEvent, now time.Time) {
	sev := s.cfg.ErrorTracking.Severity
	if sev == "" {
		sev = "warning"
	}
	base := strings.TrimRight(s.cfg.ExternalURL, "/")
	var alerts []alerting.Alert
	for _, ev := range events {
		i := ev.issue
		if i.Status == "ignored" || ev.kind == "new" && !s.cfg.ErrorTracking.AlertNew {
			continue
		}
		name, summary := "ErrorIssueBack", fmt.Sprintf("Resolved error is back in %s: %s", i.Service, i.Title)
		if ev.kind == "new" {
			name, summary = "ErrorIssueNew", fmt.Sprintf("New error in %s: %s", i.Service, i.Title)
		}
		labels := map[string]string{"alertname": name, "severity": sev, "source": "errors",
			"issue": strconv.FormatInt(i.ID, 10), "service": i.Service}
		if i.ExampleAgent != "" {
			labels["agent"] = i.ExampleAgent
		}
		ann := map[string]string{"summary": summary, "issue": base + "/#/errors/" + strconv.FormatInt(i.ID, 10)}
		if i.LastRelease != "" {
			ann["release"] = i.LastRelease
		}
		alerts = append(alerts, alerting.Alert{Labels: labels, Annotations: ann, StartsAt: now,
			EndsAt: now.Add(errorAlertTTL), GeneratorURL: base + "/#/errors/" + strconv.FormatInt(i.ID, 10)})
	}
	if len(alerts) == 0 {
		return
	}
	if err := s.am.Send(ctx, alerts); err != nil {
		s.log.Error("raising error issue alerts failed", "err", err)
	}
}

func (s *Server) errorScan() ErrorScan {
	sc := ErrorScan{Enabled: s.errorsOn(), Origins: []string{"logs"}, Lines: s.errScan.lines.Load(),
		Skipped: s.errScan.skipped.Load(), Overflow: s.errScan.overflow.Load()}
	if s.traces != nil {
		sc.Origins = append(sc.Origins, "traces")
	}
	if ms := s.errScan.lastRun.Load(); ms > 0 {
		sc.LastRun = time.UnixMilli(ms)
	}
	if e := s.errScan.lastErr.Load(); e != nil {
		sc.Error = *e
	}
	return sc
}

func (s *Server) errorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/errors", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f := IssueFilter{Status: q.Get("status"), Service: q.Get("service"), Text: q.Get("q"), Sort: q.Get("sort"), Limit: 200}
		switch f.Status {
		case "":
			f.Status = "open"
		case "open", "resolved", "ignored", "all":
		default:
			http.Error(w, "status is open, resolved, ignored or all", http.StatusBadRequest)
			return
		}
		if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 1000 {
			f.Limit = n
		}
		list, err := s.store.Issues(f)
		if err == nil {
			err = s.addHours(list, time.Now())
		}
		var services []string
		if err == nil {
			services, err = s.store.IssueServices()
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for i := range list {
			list[i].Example = forViewer(r, list[i].Example)
		}
		writeJSON(w, map[string]any{"issues": list, "services": services, "scan": s.errorScan()})
	}))
	mux.HandleFunc("GET /api/v1/errors/{id}", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "no such issue", http.StatusNotFound)
			return
		}
		i, found, err := s.store.Issue(id)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		case !found:
			http.Error(w, "no such issue", http.StatusNotFound)
			return
		}
		i.Example = forViewer(r, i.Example)
		now := time.Now()
		hour := now.Unix() / 3600
		counts, err := s.store.IssueHours([]int64{id}, hour-errorKeepHours+1)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type point struct {
			T time.Time `json:"t"`
			N int64     `json:"n"`
		}
		// The last 48 hours by hour, and the last 14 days by day (UTC).
		hours := make([]point, 0, 48)
		for h := hour - 47; h <= hour; h++ {
			hours = append(hours, point{time.Unix(h*3600, 0).UTC(), counts[id][h]})
		}
		days := make([]point, 0, 14)
		today := hour / 24
		for d := today - 13; d <= today; d++ {
			var n int64
			for h := d * 24; h < d*24+24; h++ {
				n += counts[id][h]
			}
			days = append(days, point{time.Unix(d*86400, 0).UTC(), n})
		}
		writeJSON(w, map[string]any{"issue": i, "hours": hours, "days": days})
	}))
	mux.HandleFunc("POST /api/v1/errors/{id}/status", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "no such issue", http.StatusNotFound)
			return
		}
		var in struct {
			Status string `json:"status"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		switch in.Status {
		case "open", "resolved", "ignored":
		default:
			http.Error(w, "status is open, resolved or ignored", http.StatusBadRequest)
			return
		}
		found, err := s.store.SetIssueStatus(id, in.Status, author(r), time.Now())
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such issue", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

// addHours puts each issue's last 24 hourly counts on it, for the list's
// sparklines.
func (s *Server) addHours(list []Issue, now time.Time) error {
	ids := make([]int64, len(list))
	for i, is := range list {
		ids[i] = is.ID
	}
	hour := now.Unix() / 3600
	counts, err := s.store.IssueHours(ids, hour-23)
	if err != nil {
		return err
	}
	for i := range list {
		list[i].Hours = make([]int64, 24)
		for h := range 24 {
			list[i].Hours[h] = counts[list[i].ID][hour-23+int64(h)]
		}
	}
	return nil
}
