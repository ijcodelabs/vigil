package server

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	pb "github.com/prometheus/alertmanager/silence/silencepb"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// The status page: components whose state comes from the alerts that match
// them, notices written by hand, the maintenance windows, and 90 days of
// history. Served at /status as a plain page (no script), and as JSON at
// /api/v1/status. Signed-in users only, unless the config says public:
// then anyone with the link sees it. It never shows alerts, hosts or
// labels, only the component titles, their states and what people wrote.

//go:embed status.html
var statusHTML string

var statusTmpl = template.Must(template.New("status").Funcs(template.FuncMap{
	"date": func(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04 UTC") },
}).Parse(statusHTML))

// Component states, worst last; history keeps the worst of each day.
var componentStates = []string{"operational", "maintenance", "degraded", "outage"}

var compNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// StatusConfig is the status page's YAML document.
type StatusConfig struct {
	Title      string            `yaml:"title" json:"title"`
	Public     bool              `yaml:"public" json:"public"`
	Components []StatusComponent `yaml:"components" json:"components"`
}

type StatusComponent struct {
	Name        string `yaml:"name" json:"name"`
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Group       string `yaml:"group,omitempty" json:"group,omitempty"` // a heading the page lists it under
	// Internal components are shown only to signed-in users: on a public
	// page, the parts behind the services (a secret store, a proxy, the
	// server itself) stay out of view, and so do their states.
	Internal bool     `yaml:"internal,omitempty" json:"internal,omitempty"`
	Matchers []string `yaml:"matchers,omitempty" json:"-"` // which alerts are about it; never shown
	// MatchAny lists more matcher sets: an alert that matches all of any
	// one set is about the component too. One service is usually seen
	// through several kinds of alert (its proxy backend, its containers,
	// its scrape target), which carry different labels.
	MatchAny [][]string `yaml:"match_any,omitempty" json:"-"`
}

// componentMatcher says whether an alert's labels are about a component.
func componentMatcher(c StatusComponent) func(map[string]string) bool {
	var sets [][]*pb.Matcher
	if len(c.Matchers) > 0 {
		ms, _ := alerting.ParseMatchers(c.Matchers)
		sets = append(sets, ms)
	}
	for _, m := range c.MatchAny {
		ms, _ := alerting.ParseMatchers(m)
		sets = append(sets, ms)
	}
	return func(l map[string]string) bool {
		for _, ms := range sets {
			if alerting.Matches(ms, l) {
				return true
			}
		}
		return false
	}
}

const statusConfigKey = "status_page"

const statusConfigExample = `# The status page (/status). A component's state comes from the alerts
# whose labels match all of its matchers: a critical one firing is an
# outage, any other a degradation, and alerts held back by a maintenance
# window show as maintenance. Matchers are never shown on the page.
title: Service status
public: false          # true: anyone with the link sees /status, without signing in
components: []
#  - name: api
#    title: API
#    description: What the apps talk to
#    matchers: [service=shop-api]
#  - name: website
#    title: Website
#    group: Shop            # components with the same group are listed under it
#    internal: false        # true: only signed-in users see it (and its state)
#    match_any:             # or: an alert matching all of any one set
#      - ['alertname=ProbeFailing', 'probe=shop-home']
#      - ['alertname=HaproxyBackendDown', 'proxy=shop_web']
`

func parseStatusConfig(doc string) (StatusConfig, error) {
	var c StatusConfig
	dec := yaml.NewDecoder(strings.NewReader(doc))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return c, err
	}
	if c.Title == "" {
		c.Title = "Service status"
	}
	seen := map[string]bool{}
	for i, comp := range c.Components {
		if !compNameRe.MatchString(comp.Name) {
			return c, fmt.Errorf("components[%d]: name is lowercase letters, digits, '.', '_' and '-'", i)
		}
		if seen[comp.Name] {
			return c, fmt.Errorf("component %s is there twice", comp.Name)
		}
		seen[comp.Name] = true
		if strings.TrimSpace(comp.Title) == "" {
			return c, fmt.Errorf("component %s needs a title", comp.Name)
		}
		if len(comp.Matchers) > 0 || len(comp.MatchAny) == 0 {
			if _, err := alerting.ParseMatchers(comp.Matchers); err != nil {
				return c, fmt.Errorf("component %s: %v", comp.Name, err)
			}
		}
		for j, set := range comp.MatchAny {
			if len(set) == 0 {
				return c, fmt.Errorf("component %s: match_any[%d] is empty (it would match every alert)", comp.Name, j)
			}
			if _, err := alerting.ParseMatchers(set); err != nil {
				return c, fmt.Errorf("component %s: match_any[%d]: %v", comp.Name, j, err)
			}
		}
		if len(comp.Group) > 80 {
			return c, fmt.Errorf("component %s: group is a short heading", comp.Name)
		}
	}
	return c, nil
}

func (s *Server) statusConfig() (StatusConfig, string) {
	doc, err := s.store.Setting(statusConfigKey, "")
	if err != nil || doc == "" {
		c, _ := parseStatusConfig("")
		return c, statusConfigExample
	}
	c, err := parseStatusConfig(doc)
	if err != nil {
		c, _ = parseStatusConfig("")
	}
	return c, doc
}

// Notice is a message written by hand: what is wrong, then updates until
// it is resolved.
type Notice struct {
	ID         int64          `json:"id"`
	Title      string         `json:"title"`
	Impact     string         `json:"impact"` // none, minor, major
	Components []string       `json:"components,omitempty"`
	Updates    []NoticeUpdate `json:"updates"` // newest last
	Created    time.Time      `json:"created"`
	Resolved   *time.Time     `json:"resolved,omitempty"`
}

type NoticeUpdate struct {
	Time    time.Time `json:"time"`
	State   string    `json:"state"` // investigating, identified, monitoring, resolved, scheduled
	Message string    `json:"message"`
	Author  string    `json:"-"` // kept, not shown publicly
}

var noticeStates = []string{"investigating", "identified", "monitoring", "resolved", "scheduled"}

func initStatusPage(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS status_notices (id INTEGER PRIMARY KEY AUTOINCREMENT, doc TEXT NOT NULL,
		created INTEGER NOT NULL, resolved INTEGER NOT NULL DEFAULT 0)`)
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS status_days (component TEXT NOT NULL, day TEXT NOT NULL, worst INTEGER NOT NULL,
			PRIMARY KEY (component, day))`)
	}
	return err
}

func (s *Store) Notices(since time.Time) ([]Notice, error) {
	rows, err := s.db.Query(`SELECT id, doc FROM status_notices WHERE resolved = 0 OR resolved >= ? ORDER BY created DESC`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		var id int64
		var doc string
		if err := rows.Scan(&id, &doc); err != nil {
			return nil, err
		}
		var n Notice
		if json.Unmarshal([]byte(doc), &n) == nil {
			n.ID = id
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

func (s *Store) Notice(id int64) (Notice, bool, error) {
	var doc string
	err := s.db.QueryRow(`SELECT doc FROM status_notices WHERE id = ?`, id).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, false, nil
	}
	if err != nil {
		return Notice{}, false, err
	}
	var n Notice
	err = json.Unmarshal([]byte(doc), &n)
	n.ID = id
	return n, err == nil, err
}

func (s *Store) PutNotice(n Notice) (int64, error) {
	doc, _ := json.Marshal(n)
	var resolved int64
	if n.Resolved != nil {
		resolved = n.Resolved.Unix()
	}
	if n.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO status_notices (doc, created, resolved) VALUES (?, ?, ?)`, string(doc), n.Created.Unix(), resolved)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE status_notices SET doc = ?, resolved = ? WHERE id = ?`, string(doc), resolved, n.ID)
	return n.ID, err
}

func (s *Store) DeleteNotice(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM status_notices WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RecordStatusDay keeps the worst state of each component per UTC day.
func (s *Store) RecordStatusDay(component, day string, level int) error {
	_, err := s.db.Exec(`INSERT INTO status_days (component, day, worst) VALUES (?, ?, ?)
		ON CONFLICT(component, day) DO UPDATE SET worst = MAX(worst, excluded.worst)`, component, day, level)
	if err == nil {
		_, err = s.db.Exec(`DELETE FROM status_days WHERE day < ?`, time.Now().UTC().AddDate(0, 0, -100).Format("2006-01-02"))
	}
	return err
}

func (s *Store) StatusDays(since string) (map[string]map[string]int, error) {
	rows, err := s.db.Query(`SELECT component, day, worst FROM status_days WHERE day >= ?`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]int{}
	for rows.Next() {
		var c, d string
		var w int
		if err := rows.Scan(&c, &d, &w); err != nil {
			return nil, err
		}
		if out[c] == nil {
			out[c] = map[string]int{}
		}
		out[c][d] = w
	}
	return out, rows.Err()
}

// ComponentStatus is a component as the page shows it.
type ComponentStatus struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Group       string   `json:"group,omitempty"`
	Internal    bool     `json:"internal,omitempty"`
	State       string   `json:"state"`
	Days        []string `json:"days"` // the last 90 UTC days, oldest first: a state, or "" for no data
}

// componentStates works out each component's state from the active alerts.
func (s *Server) componentStates(ctx context.Context, cfg StatusConfig, now time.Time) ([]ComponentStatus, error) {
	alerts, _, err := s.am.Active(ctx)
	if err != nil {
		return nil, err
	}
	windows, err := s.maintenanceNow(now)
	if err != nil {
		return nil, err
	}
	var running [][]*pb.Matcher // the matchers of each running maintenance window
	for _, w := range windows {
		if w.Active {
			if ms, err := alerting.ParseMatchers(w.Matchers); err == nil {
				running = append(running, ms)
			}
		}
	}
	out := make([]ComponentStatus, 0, len(cfg.Components))
	for _, c := range cfg.Components {
		about := componentMatcher(c)
		level := 0
		for _, a := range alerts {
			if !about(a.Labels) {
				continue
			}
			l := 2
			switch {
			case a.Silenced && inMaintenance(running, a.Labels):
				l = 1
			case a.Silenced:
				continue // silenced by hand: someone decided it does not count
			case a.Labels["severity"] == "critical":
				l = 3
			case a.Labels["severity"] == "info":
				continue
			}
			level = max(level, l)
		}
		out = append(out, ComponentStatus{Name: c.Name, Title: c.Title, Description: c.Description, Group: c.Group, Internal: c.Internal, State: componentStates[level]})
	}
	return out, nil
}

func inMaintenance(running [][]*pb.Matcher, l map[string]string) bool {
	for _, ms := range running {
		if alerting.Matches(ms, l) {
			return true
		}
	}
	return false
}

// statusLoop records each component's state once a minute for the history.
func (s *Server) statusLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			cfg, _ := s.statusConfig()
			if len(cfg.Components) == 0 {
				continue
			}
			list, err := s.componentStates(ctx, cfg, now)
			if err != nil {
				continue // no alert list: no record, rather than a wrong "operational"
			}
			day := now.UTC().Format("2006-01-02")
			for _, c := range list {
				if err := s.store.RecordStatusDay(c.Name, day, slices.Index(componentStates, c.State)); err != nil {
					s.log.Warn("recording status history failed", "err", err)
				}
			}
		}
	}
}

// StatusView is everything the page shows.
type StatusView struct {
	Title       string            `json:"title"`
	Overall     string            `json:"overall"` // the worst component state
	Components  []ComponentStatus `json:"components"`
	Notices     []Notice          `json:"notices"` // open, then resolved in the last 7 days
	Maintenance []PublicWindow    `json:"maintenance"`
	Updated     time.Time         `json:"updated"`
}

// PublicWindow is a maintenance window without its matchers.
type PublicWindow struct {
	Title  string    `json:"title"`
	Active bool      `json:"active"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
}

// statusView is the page's content; full includes the internal
// components (signed-in users). The banner follows only what is shown, so
// an internal part going down does not show on a public page.
func (s *Server) statusView(ctx context.Context, now time.Time, full bool) (StatusView, error) {
	cfg, _ := s.statusConfig()
	v := StatusView{Title: cfg.Title, Overall: "operational", Updated: now, Notices: []Notice{}, Maintenance: []PublicWindow{}}
	comps, err := s.componentStates(ctx, cfg, now)
	if err != nil {
		return v, err
	}
	if !full {
		comps = slices.DeleteFunc(comps, func(c ComponentStatus) bool { return c.Internal })
	}
	days, err := s.store.StatusDays(now.UTC().AddDate(0, 0, -89).Format("2006-01-02"))
	if err != nil {
		return v, err
	}
	for i := range comps {
		for d := 89; d >= 0; d-- {
			key := now.UTC().AddDate(0, 0, -d).Format("2006-01-02")
			st := ""
			if l, ok := days[comps[i].Name][key]; ok {
				st = componentStates[l]
			}
			comps[i].Days = append(comps[i].Days, st)
		}
		if slices.Index(componentStates, comps[i].State) > slices.Index(componentStates, v.Overall) {
			v.Overall = comps[i].State
		}
	}
	v.Components = comps
	notices, err := s.store.Notices(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		return v, err
	}
	v.Notices = append(v.Notices, notices...)
	// An open notice speaks for itself: the banner is at least as bad as
	// its impact says, even when no alert matches a component.
	for _, n := range notices {
		if n.Resolved != nil {
			continue
		}
		st := map[string]string{"minor": "degraded", "major": "outage"}[n.Impact]
		if slices.Index(componentStates, st) > slices.Index(componentStates, v.Overall) {
			v.Overall = st
		}
	}
	windows, err := s.maintenanceNow(now)
	if err != nil {
		return v, err
	}
	for _, w := range windows {
		switch {
		case w.Active && w.ActiveTill != nil:
			start := now
			if w.Start != nil && w.Weekly == nil {
				start = *w.Start
			}
			v.Maintenance = append(v.Maintenance, PublicWindow{Title: w.Title, Active: true, Start: start, End: *w.ActiveTill})
		case w.Next != nil && w.NextEnd != nil && w.Next.Sub(now) < 7*24*time.Hour:
			v.Maintenance = append(v.Maintenance, PublicWindow{Title: w.Title, Start: *w.Next, End: *w.NextEnd})
		}
	}
	return v, nil
}

func (s *Server) statusRoutes(mux *http.ServeMux) {
	// The page and its JSON: public when the config says so.
	open := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if cfg, _ := s.statusConfig(); cfg.Public {
				next(w, r)
				return
			}
			s.viewer(next)(w, r)
		}
	}
	// Signed in (a session or a token): every component, internal ones too.
	// A private page has checked the sign-in already (and taken the
	// credentials off the request); a public one asks here.
	signedIn := func(r *http.Request) bool {
		p := caller(r)
		if p == nil {
			p, _ = s.identify(r)
		}
		return p != nil && !p.Issuer
	}
	mux.HandleFunc("GET /api/v1/status", open(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.statusView(r.Context(), time.Now(), signedIn(r))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, v)
	}))
	mux.HandleFunc("GET /status", open(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.statusView(r.Context(), time.Now(), signedIn(r))
		if err != nil {
			http.Error(w, "the status is not available right now", http.StatusBadGateway)
			return
		}
		// The subscribe form, on a public page with email set up; its
		// component choice leaves out internal ones even for a signed-in
		// viewer, since mails never carry them.
		page := struct {
			StatusView
			Subscribe     bool
			SubscribeOff  bool
			SubComponents []ComponentStatus
		}{StatusView: v}
		if cfg, _ := s.statusConfig(); cfg.Public {
			page.Subscribe, _ = s.statusMailReady(cfg)
			page.SubscribeOff = !page.Subscribe
			for _, c := range v.Components {
				if !c.Internal {
					page.SubComponents = append(page.SubComponents, c)
				}
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Robots-Tag", "noindex")
		if err := statusTmpl.Execute(w, page); err != nil {
			s.log.Warn("status page", "err", err)
		}
	}))

	mux.HandleFunc("GET /api/v1/status/config", s.admin(func(w http.ResponseWriter, r *http.Request) {
		_, doc := s.statusConfig()
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		io.WriteString(w, doc)
	}))
	mux.HandleFunc("PUT /api/v1/status/config", s.admin(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, err := parseStatusConfig(string(body)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.store.SetSetting(statusConfigKey, string(body)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	// Notices: admins write them; POST one to start it, POST an update to
	// move it on (state "resolved" closes it).
	mux.HandleFunc("POST /api/v1/status/notices", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title      string   `json:"title"`
			Impact     string   `json:"impact"`
			Components []string `json:"components"`
			State      string   `json:"state"`
			Message    string   `json:"message"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Message) == "" {
			http.Error(w, "a notice needs a title and a message", http.StatusBadRequest)
			return
		}
		if in.Impact == "" {
			in.Impact = "minor"
		}
		if !slices.Contains([]string{"none", "minor", "major"}, in.Impact) {
			http.Error(w, "impact is none, minor or major", http.StatusBadRequest)
			return
		}
		if in.State == "" {
			in.State = "investigating"
		}
		if !slices.Contains(noticeStates, in.State) || in.State == "resolved" {
			http.Error(w, "state is investigating, identified, monitoring or scheduled", http.StatusBadRequest)
			return
		}
		now := time.Now()
		n := Notice{Title: strings.TrimSpace(in.Title), Impact: in.Impact, Components: in.Components, Created: now,
			Updates: []NoticeUpdate{{Time: now, State: in.State, Message: strings.TrimSpace(in.Message), Author: author(r)}}}
		id, err := s.store.PutNotice(n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		n.ID = id
		writeJSON(w, n)
	}))
	mux.HandleFunc("POST /api/v1/status/notices/{id}/updates", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var in struct{ State, Message string }
		if !readJSON(w, r, &in) {
			return
		}
		if !slices.Contains(noticeStates, in.State) || strings.TrimSpace(in.Message) == "" {
			http.Error(w, "an update needs a state (investigating, identified, monitoring, resolved, scheduled) and a message", http.StatusBadRequest)
			return
		}
		n, found, err := s.store.Notice(id)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		case !found:
			http.Error(w, "no such notice", http.StatusNotFound)
			return
		}
		now := time.Now()
		n.Updates = append(n.Updates, NoticeUpdate{Time: now, State: in.State, Message: strings.TrimSpace(in.Message), Author: author(r)})
		n.Resolved = nil
		if in.State == "resolved" {
			n.Resolved = &now
		}
		if _, err := s.store.PutNotice(n); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, n)
	}))
	mux.HandleFunc("DELETE /api/v1/status/notices/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		found, err := s.store.DeleteNotice(id)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such notice", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}
