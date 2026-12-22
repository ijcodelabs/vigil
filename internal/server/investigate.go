package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

// Investigations: when an alert first fires, the server looks at once at
// what degraded and what changed in the hour before it started, and at
// the likely causes in the incident's evidence, and keeps what it found.
// No model is involved, so it works offline and costs nothing per alert.
// Kept, the evidence outlives the stores' retention, and the finding's
// one line can still make the alert's first message: Alertmanager waits
// for the route's group_wait (30 s by default) before sending, and the
// investigation usually takes a few seconds.

const (
	investigationTimeout = 30 * time.Second
	investigationsAtOnce = 4
	// At most this many automatic ones in investigationBurstWindow: in an
	// alert storm the first ones say the most, and the stores are busy.
	investigationBurst       = 30
	investigationBurstWindow = 10 * time.Minute
	// An investigation belongs to an alert episode, or to an incident, if
	// it was run after that started (less this much); the newest wins.
	// Run time, not the start it looked before: an incident can stay open
	// across alert episodes (the server lost an alert's state, the alert
	// came back), and a person's Run again looks before the incident's
	// start, not the alert's.
	investigationSlack = 2 * time.Minute
	findingsMax        = 12
	summaryChars       = 300
	// The annotation with the one line, for message templates.
	investigationAnnotation = "investigation"
)

// Finding is one thing that degraded or changed before the start.
type Finding struct {
	Title   string    `json:"title"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Related bool      `json:"related"` // the same host or service as the incident
	// Own: about the incident's own service, or its own container. Only
	// such a change goes into the summary line: a change elsewhere on the
	// same host is often unrelated, and the line is read without context.
	Own   bool `json:"own,omitempty"`
	Score int  `json:"score"` // 3 measured and clear, 2 likely relevant, 1 background
}

// Investigation is what one run found.
type Investigation struct {
	ID       int64      `json:"id"`
	Key      string     `json:"key"`
	Start    time.Time  `json:"start"` // when the alert started: it looks before this
	At       time.Time  `json:"at"`
	Trigger  string     `json:"trigger"` // "alert", or who asked
	Took     float64    `json:"took_seconds"`
	Summary  string     `json:"summary"`
	Causes   []Cause    `json:"causes"`
	Degraded []Finding  `json:"degraded"`
	Changed  []Finding  `json:"changed"`
	Evidence []Evidence `json:"evidence"` // as gathered then
	Failed   []string   `json:"failed,omitempty"`
}

func initInvestigations(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS investigations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		key TEXT NOT NULL,
		start INTEGER NOT NULL,
		at INTEGER NOT NULL,
		summary TEXT NOT NULL,
		body TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS investigations_key ON investigations (key, start);
	CREATE INDEX IF NOT EXISTS investigations_key_at ON investigations (key, at)`)
	return err
}

func (s *Store) saveInvestigation(inv *Investigation) error {
	body, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO investigations (key, start, at, summary, body) VALUES (?, ?, ?, ?, ?)`,
		inv.Key, inv.Start.Unix(), inv.At.Unix(), inv.Summary, string(body))
	if err != nil {
		return err
	}
	inv.ID, err = res.LastInsertId()
	return err
}

// latestInvestigation is the newest run of key since an episode or
// incident started at since; found is false if there is none.
func (s *Store) latestInvestigation(key string, since time.Time) (inv Investigation, found bool, err error) {
	var id int64
	var body string
	err = s.db.QueryRow(`SELECT id, body FROM investigations WHERE key = ? AND at >= ? ORDER BY at DESC, id DESC LIMIT 1`,
		key, since.Add(-investigationSlack).Unix()).Scan(&id, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return inv, false, nil
	}
	if err != nil {
		return inv, false, err
	}
	if err := json.Unmarshal([]byte(body), &inv); err != nil {
		return inv, false, err
	}
	inv.ID = id
	return inv, true, nil
}

func (s *Store) pruneInvestigations(before time.Time) error {
	_, err := s.db.Exec(`DELETE FROM investigations WHERE at < ?`, before.Unix())
	return err
}

// investigator runs the automatic investigations and remembers each
// alert's line for its annotation.
type investigator struct {
	mu      sync.Mutex
	running map[string]bool
	lines   map[string]investigationLine // by incident key
	started []time.Time                  // automatic runs in the burst window
	slots   chan struct{}
}

type investigationLine struct {
	at   time.Time // when it was run
	text string
}

func (iv *investigator) init() {
	if iv.running == nil {
		iv.running = map[string]bool{}
		iv.lines = map[string]investigationLine{}
		iv.slots = make(chan struct{}, investigationsAtOnce)
	}
}

// line is the alert's finding, if its investigation is done.
func (iv *investigator) line(key string) string {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.init()
	return iv.lines[key].text
}

func (iv *investigator) remember(key string, at time.Time, text string) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.init()
	iv.lines[key] = investigationLine{at, text}
}

// covers says whether the alert's line was run since its episode started.
// A line of an earlier episode is forgotten, so the alert does not carry
// an old finding.
func (iv *investigator) covers(key string, start time.Time) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.init()
	l, ok := iv.lines[key]
	if ok && !l.at.Before(start.Add(-investigationSlack)) {
		return true
	}
	delete(iv.lines, key)
	return false
}

// claim says whether an automatic run should start now, and marks it
// running if so.
func (iv *investigator) claim(key string, now time.Time) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.init()
	if iv.running[key] {
		return false
	}
	kept := iv.started[:0]
	for _, t := range iv.started {
		if now.Sub(t) < investigationBurstWindow {
			kept = append(kept, t)
		}
	}
	iv.started = kept
	if len(iv.started) >= investigationBurst {
		return false
	}
	iv.started = append(iv.started, now)
	iv.running[key] = true
	return true
}

func (iv *investigator) done(key string) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	delete(iv.running, key)
}

// forget drops lines run long ago.
func (iv *investigator) forget(before time.Time) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	for k, l := range iv.lines {
		if l.at.Before(before) {
			delete(iv.lines, k)
		}
	}
}

// alertFiring is Alertmanager's Firing hook: the first time an episode is
// seen, its investigation starts in the background (or an earlier one is
// read back after a restart).
func (s *Server) alertFiring(labels map[string]string, startsAt time.Time) {
	if labels["alertname"] == "AlertsSilenced" || startsAt.IsZero() {
		return
	}
	sig := incidents.FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels, StartsAt: startsAt}})
	if s.inv.covers(sig.Key, startsAt) {
		return
	}
	// One run since the episode started is enough: read back at once (after
	// a restart, or a person's Run again), so Annotate adds it to this very
	// send and it does not count as a new run.
	if inv, found, err := s.store.latestInvestigation(sig.Key, startsAt); err == nil && found {
		s.inv.remember(sig.Key, inv.At, inv.Summary)
		return
	}
	if !s.inv.claim(sig.Key, time.Now()) {
		return
	}
	go func() {
		defer s.inv.done(sig.Key)
		ctx, cancel := context.WithTimeout(s.runCtx, investigationTimeout)
		defer cancel()
		select {
		case s.inv.slots <- struct{}{}:
			defer func() { <-s.inv.slots }()
		case <-ctx.Done():
			return
		}
		inv, err := s.investigate(ctx, s.incidentOf(ctx, sig), "alert")
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("investigating an alert failed", "alert", labels["alertname"], "err", err)
			}
			return
		}
		s.inv.remember(sig.Key, inv.At, inv.Summary)
		if s.am != nil {
			if err := s.am.AddAnnotations(ctx, labels, map[string]string{investigationAnnotation: inv.Summary}); err != nil {
				s.log.Debug("adding the investigation to the alert failed", "err", err)
			}
		}
	}()
}

// investigationAnnotations is the finding's line, for Annotate.
func (s *Server) investigationAnnotations(labels map[string]string) map[string]string {
	if labels["alertname"] == "AlertsSilenced" {
		return nil
	}
	key := incidents.FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels}}).Key
	if line := s.inv.line(key); line != "" {
		return map[string]string{investigationAnnotation: line}
	}
	return nil
}

// incidentOf is the incident a signal belongs to: the tracker's, if it is
// still open (it may have started before this alert episode: then it looks
// before the incident's start) or was opened for this episode, else one
// made from the signal.
func (s *Server) incidentOf(ctx context.Context, sig incidents.Signal) incidents.Incident {
	if in, err := s.incidents.ByKey(ctx, sig.Key); err == nil &&
		(in.State != incidents.StateResolved || in.FirstSeen.Sub(sig.Since).Abs() <= investigationSlack) {
		return in
	}
	return incidents.Incident{Key: sig.Key, Kind: sig.Kind, Resource: sig.Resource, ParentRes: sig.ParentResource,
		Agent: sig.Agent, Title: sig.Title, Severity: sig.Severity, State: incidents.StateOpen,
		FirstSeen: sig.Since, LastSeen: time.Now(), Labels: sig.Labels, Annotations: sig.Annotations}
}

// investigate runs one investigation and keeps it.
func (s *Server) investigate(ctx context.Context, in incidents.Incident, trigger string) (Investigation, error) {
	began := time.Now()
	var events []incidents.Event
	if in.ID != 0 {
		_, events, _ = s.incidents.Get(ctx, in.ID)
	}
	// Built for this server only, like the likely causes: nothing leaves it.
	b := s.bundleFor(ctx, in, events, true)
	inv := Investigation{Key: in.Key, Start: in.FirstSeen, Trigger: trigger,
		Causes: likelyCauses(b), Evidence: b.Items}
	rel := relation{agent: in.Agent, service: incidentService(in), container: in.Labels["container"]}
	inv.Degraded, inv.Failed = s.degraded(ctx, in.FirstSeen, rel)
	changed, failed := s.changed(ctx, in, rel)
	inv.Changed, inv.Failed = changed, append(inv.Failed, failed...)
	inv.Summary = investigationSummary(inv)
	inv.At = time.Now()
	inv.Took = math.Round(inv.At.Sub(began).Seconds()*10) / 10
	if ctx.Err() != nil {
		return inv, ctx.Err()
	}
	return inv, s.store.saveInvestigation(&inv)
}

func incidentService(in incidents.Incident) string {
	if v := in.Labels["service"]; v != "" {
		return v
	}
	if v, ok := strings.CutPrefix(in.Resource, "service:"); ok {
		return v
	}
	return ""
}

// relation says which findings are about the incident's own host or
// service, so they come first.
type relation struct{ agent, service, container string }

// own says whether labels name the incident's service, or its container
// on its host.
func (r relation) own(l map[string]string) bool {
	return (r.service != "" && l["service"] == r.service) ||
		(r.container != "" && r.agent != "" && l["agent"] == r.agent && l["container"] == r.container)
}

func (r relation) of(l map[string]string) bool {
	return (r.agent != "" && l["agent"] == r.agent) || (r.service != "" && l["service"] == r.service)
}

// probe is one query for degraded or changed things: each series it
// returns is a finding.
type probe struct {
	expr  string
	score int
	title func(l map[string]string, v float64) string
}

func (s *Server) runProbes(ctx context.Context, at time.Time, rel relation, probes []probe) (out []Finding, failed []string) {
	for _, p := range probes {
		series, err := ruleBackend{s}.Query(ctx, "", p.expr, at)
		if err != nil {
			failed = append(failed, cutText(err.Error(), 200))
			continue
		}
		for _, sr := range series {
			if math.IsNaN(sr.Value) || math.IsInf(sr.Value, 0) {
				continue
			}
			out = append(out, Finding{Title: p.title(sr.Labels, sr.Value), Related: rel.of(sr.Labels), Own: rel.own(sr.Labels), Score: p.score})
		}
	}
	return out, failed
}

// The windows: the quarter hour before the start against the hour before
// that, and changes within the hour before against the six hours before.
const (
	invRecent = "15m"
	invChange = "1h"
	invPrior  = "6h"
)

// degraded finds what got worse just before at.
func (s *Server) degraded(ctx context.Context, at time.Time, rel relation) ([]Finding, []string) {
	const served = `kind=~"server|consumer"`
	ratio := func(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }
	secs := func(v float64) string { return strconv.FormatFloat(v, 'g', 3, 64) + " s" }
	// Error share and p95 come with what they were before, as a label the
	// query carries over (label_replace cannot hold a number, so the
	// comparison is done here).
	found, failed := s.compareServices(ctx, at, rel, ratio, secs, served)
	more, f2 := s.runProbes(ctx, at, rel, []probe{
		{fmt.Sprintf(`min by (agent, probe) (min_over_time(probe_success[%s])) == 0 and on (agent, probe) avg by (agent, probe) (avg_over_time(probe_success[%s] offset %s)) > 0.9`, invRecent, invChange, invRecent), 3,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("Check %s on %s started failing", l["probe"], l["agent"])
			}},
		{fmt.Sprintf(`max by (agent) (max_over_time(vigil_agent_up[%s] offset %s)) == 1 and on (agent) min by (agent) (min_over_time(vigil_agent_up[%s])) == 0`, invChange, invRecent, invRecent), 3,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("Host %s stopped reporting", l["agent"])
			}},
		{fmt.Sprintf(`max by (agent, container) (max_over_time(container_running[%s] offset %s)) == 1 and on (agent, container) min by (agent, container) (min_over_time(container_running[%s])) == 0`, invChange, invRecent, invRecent), 3,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("Container %s on %s stopped", l["container"], l["agent"])
			}},
		{fmt.Sprintf(`sum by (agent, container) (increase(container_restarts_total[%s])) >= 1`, invRecent), 2,
			func(l map[string]string, v float64) string {
				return fmt.Sprintf("Container %s on %s restarted %s", l["container"], l["agent"], times(v))
			}},
		{fmt.Sprintf(`sum by (agent) (increase(host_oom_kills_total[%s])) >= 1`, invRecent), 3,
			func(l map[string]string, v float64) string {
				return fmt.Sprintf("Out-of-memory kills on %s (%s)", l["agent"], times(v))
			}},
		{fmt.Sprintf(`max by (agent) (max_over_time(host_pressure_ratio[%s])) > 0.5 and on (agent) max by (agent) (avg_over_time(host_pressure_ratio[%s] offset %s)) < 0.2`, invRecent, invChange, invRecent), 2,
			func(l map[string]string, v float64) string {
				return fmt.Sprintf("Host %s came under pressure (up to %s of the time stalled)", l["agent"], ratio(v))
			}},
	})
	return rank(append(found, more...)), append(failed, f2...)
}

func times(v float64) string {
	n := int(math.Round(v))
	if n == 1 {
		return "once"
	}
	return strconv.Itoa(n) + " times"
}

// compareServices finds services whose error share or p95 rose: from the
// spans' counters, the last quarter hour against the hour before.
func (s *Server) compareServices(ctx context.Context, at time.Time, rel relation, ratio, secs func(float64) string, served string) ([]Finding, []string) {
	q := func(expr string) (map[string]float64, error) {
		series, err := ruleBackend{s}.Query(ctx, "", expr, at)
		out := map[string]float64{}
		for _, sr := range series {
			if !math.IsNaN(sr.Value) && !math.IsInf(sr.Value, 0) {
				out[sr.Labels["service"]] = sr.Value
			}
		}
		return out, err
	}
	var failed []string
	get := func(expr string) map[string]float64 {
		m, err := q(expr)
		if err != nil {
			failed = append(failed, cutText(err.Error(), 200))
		}
		return m
	}
	reqs := func(w, off string) string {
		return fmt.Sprintf(`sum by (service) (increase(traces_spans_total{%s}[%s]%s))`, served, w, off)
	}
	errs := func(w, off string) string {
		return fmt.Sprintf(`sum by (service) (increase(traces_spans_total{%s,status="error"}[%s]%s))`, served, w, off)
	}
	p95 := func(w, off string) string {
		return fmt.Sprintf(`histogram_quantile(0.95, sum by (service, le) (increase(traces_span_duration_seconds_bucket{%s}[%s]%s)))`, served, w, off)
	}
	before := " offset " + invRecent
	nowReqs, nowErrs, nowP95 := get(reqs(invRecent, "")), get(errs(invRecent, "")), get(p95(invRecent, ""))
	if len(nowReqs) == 0 {
		return nil, failed // no traced services
	}
	thenReqs, thenErrs, thenP95 := get(reqs(invChange, before)), get(errs(invChange, before)), get(p95(invChange, before))
	var out []Finding
	for svc, n := range nowReqs {
		if n < 20 { // too few requests to say anything
			continue
		}
		l := map[string]string{"service": svc}
		share, was := nowErrs[svc]/n, 0.0
		if thenReqs[svc] > 0 {
			was = thenErrs[svc] / thenReqs[svc]
		}
		if share >= 0.05 && share >= 2*was+0.01 {
			out = append(out, Finding{Title: fmt.Sprintf("%s: %s of requests failed (before: %s)", svc, ratio(share), ratio(was)),
				Related: rel.of(l), Own: rel.own(l), Score: 3})
		}
		if p, w := nowP95[svc], thenP95[svc]; w > 0 && p >= 1.5*w && p-w >= 0.05 {
			out = append(out, Finding{Title: fmt.Sprintf("%s: slowest 5%% of requests took over %s (before: %s)", svc, secs(p), secs(w)),
				Related: rel.of(l), Own: rel.own(l), Score: 2})
		}
	}
	return out, failed
}

// changed finds what changed before the incident started.
func (s *Server) changed(ctx context.Context, in incidents.Incident, rel relation) ([]Finding, []string) {
	at := in.FirstSeen
	// New values of a label for something that was there before: a new
	// version or image, not a new host or container.
	upgrade := func(metric, of, value string) string {
		by := of + ", " + value
		return fmt.Sprintf(`count by (%s) (last_over_time(%s[%s])) unless on (%s) count by (%s) (last_over_time(%s[%s] offset %s)) and on (%s) count by (%s) (last_over_time(%s[%s] offset %s))`,
			by, metric, invChange, by, by, metric, invPrior, invChange, of, of, metric, invPrior, invChange)
	}
	out, failed := s.runProbes(ctx, at, rel, []probe{
		{upgrade(`traces_spans_total{kind=~"server|consumer"}`, "service", "service_version"), 3,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("%s version %s first seen", l["service"], l["service_version"])
			}},
		{upgrade("container_running", "agent, container", "image"), 3,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("Container %s on %s now runs %s", l["container"], l["agent"], l["image"])
			}},
		{upgrade("vigil_agent_info", "agent", "version"), 1,
			func(l map[string]string, _ float64) string {
				return fmt.Sprintf("vigil agent on %s updated to %s", l["agent"], l["version"])
			}},
	})
	for i := range out {
		out[i].Detail = "in the hour before the start, not in the six hours before that"
	}

	// Fleet profiles saved or deleted.
	rows, err := s.store.db.QueryContext(ctx, `SELECT name, version, author, time, deleted FROM profile_versions
		WHERE time BETWEEN ? AND ? ORDER BY time DESC LIMIT 20`, at.Add(-6*time.Hour).Unix(), at.Unix())
	if err == nil {
		for rows.Next() {
			var name, author string
			var version, ts int64
			var deleted bool
			if rows.Scan(&name, &version, &author, &ts, &deleted) != nil {
				continue
			}
			what := "saved"
			if deleted {
				what = "deleted"
			}
			t := time.Unix(ts, 0)
			score := 1
			if at.Sub(t) <= time.Hour {
				score = 2
			}
			out = append(out, Finding{Title: fmt.Sprintf("Fleet profile %s %s (v%d) by %s", name, what, version, orSomeone(author)), At: t, Score: score})
		}
		rows.Close()
	} else {
		failed = append(failed, cutText(err.Error(), 200))
	}

	// Errors seen for the first time, or back after being resolved.
	if issues, err := s.store.Issues(IssueFilter{Status: "all", Sort: "first_seen", Limit: 200}); err == nil {
		from, to := at.Add(-time.Hour), at.Add(investigationSlack)
		for _, i := range issues {
			l := map[string]string{"service": i.Service, "agent": i.ExampleAgent}
			switch {
			case !i.FirstSeen.Before(from) && i.FirstSeen.Before(to):
				out = append(out, Finding{Title: fmt.Sprintf("New error in %s: %s", orUnknown(i.Service), cutText(i.Title, 160)), At: i.FirstSeen, Related: rel.of(l), Own: rel.own(l), Score: 3})
			case !i.RegressedAt.IsZero() && !i.RegressedAt.Before(from) && i.RegressedAt.Before(to):
				out = append(out, Finding{Title: fmt.Sprintf("Error back in %s: %s", orUnknown(i.Service), cutText(i.Title, 160)), At: i.RegressedAt, Related: rel.of(l), Own: rel.own(l), Score: 3})
			}
		}
	} else {
		failed = append(failed, cutText(err.Error(), 200))
	}

	// Incidents that started just before: often the first link of a chain.
	if list, err := s.incidents.Started(ctx, at.Add(-time.Hour), at.Add(-time.Second), 50); err == nil {
		for _, o := range list {
			if o.Key == in.Key {
				continue
			}
			l := map[string]string{"agent": o.Agent, "service": incidentService(o), "container": o.Labels["container"]}
			out = append(out, Finding{Title: "Incident before: " + o.Title, Detail: o.Resource, At: o.FirstSeen, Related: rel.of(l), Own: rel.own(l), Score: 2})
		}
	} else {
		failed = append(failed, cutText(err.Error(), 200))
	}
	return rank(out), failed
}

func orSomeone(s string) string {
	if s == "" {
		return "someone"
	}
	return s
}

func orUnknown(s string) string {
	if s == "" {
		return "an unknown service"
	}
	return s
}

// rank puts the incident's own host and service first, then the clearer
// signs, then the latest, and keeps the first findingsMax.
func rank(fs []Finding) []Finding {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.Related != b.Related {
			return a.Related
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Title < b.Title
	})
	if len(fs) > findingsMax {
		fs = fs[:findingsMax]
	}
	if fs == nil {
		fs = []Finding{}
	}
	return fs
}

// investigationSummary is the one line for the alert: the likeliest cause,
// the first thing that degraded and the first change to the incident's own
// service or container (others are in the panel).
func investigationSummary(inv Investigation) string {
	var parts []string
	if len(inv.Causes) > 0 {
		parts = append(parts, "Likely: "+inv.Causes[0].Title)
	}
	if len(inv.Degraded) > 0 && inv.Degraded[0].Score >= 2 {
		parts = append(parts, "Degraded: "+inv.Degraded[0].Title)
	}
	for _, c := range inv.Changed {
		if c.Own {
			parts = append(parts, "Changed: "+c.Title+ago(inv.Start, c.At))
			break
		}
	}
	if len(parts) == 0 {
		return "Nothing degraded or changed in the hour before that vigil can see."
	}
	return cutText(strings.Join(parts, " · "), summaryChars)
}

// ago says how long before start t was, if known.
func ago(start, t time.Time) string {
	if t.IsZero() || t.After(start) {
		return ""
	}
	d := start.Sub(t).Round(time.Minute)
	if d < time.Minute {
		return " (just before)"
	}
	return fmt.Sprintf(" (%d min before)", int(d.Minutes()))
}

// findingsText is an investigation as an evidence item for an explanation.
func findingsText(inv Investigation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Run at %s, looking before %s. Findings marked * are about the incident's own host or service.\n",
		inv.At.UTC().Format(time.RFC3339), inv.Start.UTC().Format(time.RFC3339))
	list := func(title string, fs []Finding) {
		fmt.Fprintf(&b, "%s:\n", title)
		if len(fs) == 0 {
			b.WriteString("- nothing found\n")
		}
		for _, f := range fs {
			mark := ""
			if f.Related {
				mark = "* "
			}
			fmt.Fprintf(&b, "- %s%s%s\n", mark, f.Title, ago(inv.Start, f.At))
		}
	}
	list("What degraded in the quarter hour before (against the hour before that)", inv.Degraded)
	list("What changed before", inv.Changed)
	return b.String()
}

func (s *Server) investigationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/incidents/{id}/investigation", s.viewer(s.handleInvestigation))
	mux.HandleFunc("POST /api/v1/incidents/{id}/investigation", s.viewer(s.handleInvestigate))
}

func (s *Server) handleInvestigation(w http.ResponseWriter, r *http.Request) {
	in, _, ok := s.incidentFor(w, r)
	if !ok {
		return
	}
	inv, found, err := s.store.latestInvestigation(in.Key, in.FirstSeen)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.inv.mu.Lock()
	running := s.inv.running[in.Key]
	s.inv.mu.Unlock()
	out := map[string]any{"running": running, "investigation": nil}
	if found {
		out["investigation"] = inv
	}
	writeJSON(w, out)
}

// handleInvestigate runs it again now, for anyone signed in: it only reads.
func (s *Server) handleInvestigate(w http.ResponseWriter, r *http.Request) {
	in, _, ok := s.incidentFor(w, r)
	if !ok {
		return
	}
	s.inv.mu.Lock()
	s.inv.init()
	busy := s.inv.running[in.Key]
	if !busy {
		s.inv.running[in.Key] = true
	}
	s.inv.mu.Unlock()
	if busy {
		http.Error(w, "an investigation of this incident is running", http.StatusConflict)
		return
	}
	defer s.inv.done(in.Key)
	ctx, cancel := context.WithTimeout(r.Context(), investigationTimeout)
	defer cancel()
	who := "someone"
	if p := caller(r); p != nil && p.User != "" {
		who = p.User
	}
	inv, err := s.investigate(ctx, in, who)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if in.State != incidents.StateResolved {
		s.inv.remember(in.Key, inv.At, inv.Summary)
	}
	writeJSON(w, map[string]any{"running": false, "investigation": inv})
}
