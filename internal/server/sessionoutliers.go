package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/promwire"
)

// Unusual AI coding sessions: Claude Code sessions far above the usual in
// cost or length, measured against the sessions of the last 30 days.
//
// Session ids are dropped from Claude Code's metrics (each session would be
// a series of its own), so everything here comes from its events in the
// log store: one api_request line per API call with its cost and tokens,
// one tool_result per tool call, one user_prompt per prompt.
//
// A session is unusual in a measure when it is above the 95th percentile
// of the window and at least twice the median. The second condition keeps
// a tight spread (every session costing about the same) from flagging the
// top 5% of it, which would be noise. "Times the usual" is the value over
// the median.
//
// While a session is still going the server writes its cost so far and the
// window's 95th percentile as metrics, and the ai_module_claude rule
// ClaudeCodeSessionCostOutlier alerts when one runs far past it.

const (
	outlierDays        = 30
	outlierMinSessions = 20 // fewer sessions than this make no usual to compare with
	outlierMinTimes    = 2.0
	outlierCacheFor    = 10 * time.Minute
	outlierMaxSessions = 10000
	runningWithin      = 15 * time.Minute // a session that made an API call this recently is still going
)

// outlierMeasures are the measures compared, in the order they are shown.
var outlierMeasures = []string{"cost_usd", "tokens", "api_calls", "tool_calls", "prompts", "duration_seconds"}

// SessionTotals is one session's totals in the window.
type SessionTotals struct {
	Session string             `json:"session_id"`
	Agent   string             `json:"agent"`
	Person  string             `json:"user_email,omitempty"`
	Started time.Time          `json:"started"`
	Last    time.Time          `json:"last"`
	Values  map[string]float64 `json:"values"`
}

// MeasureBaseline is the usual of one measure.
type MeasureBaseline struct {
	Median float64 `json:"median"`
	P95    float64 `json:"p95"`
}

// OutlierMeasure is one measure in which a session is far above the usual.
type OutlierMeasure struct {
	Measure string  `json:"measure"`
	Value   float64 `json:"value"`
	Median  float64 `json:"median"`
	P95     float64 `json:"p95"`
	Times   float64 `json:"times,omitempty"` // value / median; left out when the median is 0
}

// SessionOutlier is a session that is far above the usual in one measure or more.
type SessionOutlier struct {
	SessionTotals
	Running  bool             `json:"running"`
	Measures []OutlierMeasure `json:"measures"`
	Times    float64          `json:"times"` // the largest of the measures' times
}

// OutlierBaseline is what "usual" means for one window.
type OutlierBaseline struct {
	From     time.Time                  `json:"from"`
	To       time.Time                  `json:"to"`
	Days     int                        `json:"days"`
	Sessions int                        `json:"sessions"`
	Enough   bool                       `json:"enough"` // at least MinSessions sessions; without, nothing is called unusual
	Min      int                        `json:"min_sessions"`
	Measures map[string]MeasureBaseline `json:"measures"`
}

type outlierCache struct {
	mu       sync.Mutex
	key      string
	at       time.Time
	baseline OutlierBaseline
	sessions []SessionTotals
}

func (s *Server) sessionOutlierRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/sessions/outliers", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		to, from := now, now.Add(-24*time.Hour)
		if v := r.URL.Query().Get("to"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				http.Error(w, "to: unix seconds", http.StatusBadRequest)
				return
			}
			if t := time.Unix(n, 0); t.Before(now) {
				to = t
			}
			from = to.Add(-24 * time.Hour)
		}
		if v := r.URL.Query().Get("from"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				http.Error(w, "from: unix seconds", http.StatusBadRequest)
				return
			}
			from = time.Unix(n, 0)
		}
		days := outlierDays
		if v := r.URL.Query().Get("days"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 90 {
				http.Error(w, "days: 1 to 90", http.StatusBadRequest)
				return
			}
			days = n
		}
		base, sessions, err := s.sessionTotals(r.Context(), to, days)
		if err != nil {
			http.Error(w, "the log store did not answer: "+err.Error(), http.StatusBadGateway)
			return
		}
		list := findOutliers(base, sessions, from, to, now)
		if list == nil {
			list = []SessionOutlier{}
		}
		writeJSON(w, map[string]any{"baseline": base, "outliers": list})
	}))
}

// sessionTotals reads every session of the days before to, with the
// baseline, from a cache that is kept outlierCacheFor: the window is long
// and moves little in that time.
func (s *Server) sessionTotals(ctx context.Context, to time.Time, days int) (OutlierBaseline, []SessionTotals, error) {
	if s.logs == nil {
		return OutlierBaseline{Days: days, Min: outlierMinSessions, Measures: map[string]MeasureBaseline{}}, nil, nil
	}
	// A window that ends now (or within the cache time) shares one entry.
	end := to
	if time.Since(to) < outlierCacheFor {
		end = time.Time{}
	}
	key := fmt.Sprintf("%d/%d", days, end.Truncate(outlierCacheFor).Unix())
	c := &s.outliers
	c.mu.Lock()
	if c.key == key && time.Since(c.at) < outlierCacheFor {
		b, l := c.baseline, c.sessions
		c.mu.Unlock()
		return b, l, nil
	}
	c.mu.Unlock()
	if end.IsZero() {
		end = time.Now()
	}
	from := end.Add(-time.Duration(days) * 24 * time.Hour)
	calls, err := s.logQuery(ctx, `service:~"^claude-code" _msg:"claude_code.api_request" | stats by (session_id, user_email, agent)
		sum(cost_usd) as usd, count() as calls, sum(input_tokens) as input, sum(output_tokens) as output,
		sum(cache_read_tokens) as cache_read, sum(cache_creation_tokens) as cache_write, min(_time) as started, max(_time) as last
		| limit `+strconv.Itoa(outlierMaxSessions), from, end, outlierMaxSessions)
	if err != nil {
		return OutlierBaseline{}, nil, err
	}
	var tools, prompts []map[string]string
	if len(calls) > 0 {
		if tools, err = s.logQuery(ctx, `service:~"^claude-code" _msg:"claude_code.tool_result" | stats by (session_id) count() as n`, from, end, 4*outlierMaxSessions); err != nil {
			return OutlierBaseline{}, nil, err
		}
		if prompts, err = s.logQuery(ctx, `service:~"^claude-code" _msg:"claude_code.user_prompt" | stats by (session_id) count() as n`, from, end, 4*outlierMaxSessions); err != nil {
			return OutlierBaseline{}, nil, err
		}
	}
	sessions := sessionRows(calls, tools, prompts)
	base := baselineOf(sessions)
	base.From, base.To, base.Days = from, end, days
	c.mu.Lock()
	c.key, c.at, c.baseline, c.sessions = key, time.Now(), base, sessions
	c.mu.Unlock()
	return base, sessions, nil
}

// sessionRows works the store's rows into one SessionTotals per session.
// A session that made no API call in the window is left out: it cost
// nothing to compare.
func sessionRows(calls, tools, prompts []map[string]string) []SessionTotals {
	count := func(rows []map[string]string) map[string]float64 {
		m := map[string]float64{}
		for _, r := range rows {
			m[r["session_id"]] += fieldNum(r["n"])
		}
		return m
	}
	tc, pc := count(tools), count(prompts)
	byID := map[string]int{}
	var out []SessionTotals
	for _, r := range calls {
		id := r["session_id"]
		if id == "" {
			continue
		}
		started, err1 := time.Parse(time.RFC3339Nano, r["started"])
		last, err2 := time.Parse(time.RFC3339Nano, r["last"])
		if err1 != nil || err2 != nil {
			continue
		}
		v := map[string]float64{
			"cost_usd":  fieldNum(r["usd"]),
			"tokens":    fieldNum(r["input"]) + fieldNum(r["output"]) + fieldNum(r["cache_read"]) + fieldNum(r["cache_write"]),
			"api_calls": fieldNum(r["calls"]),
		}
		// One session reported under two people or machines (it should not
		// happen) is added up into one.
		if i, ok := byID[id]; ok {
			o := &out[i]
			for k, x := range v {
				o.Values[k] += x
			}
			if started.Before(o.Started) {
				o.Started = started
			}
			if last.After(o.Last) {
				o.Last = last
			}
			o.Values["duration_seconds"] = o.Last.Sub(o.Started).Seconds()
			continue
		}
		v["tool_calls"], v["prompts"] = tc[id], pc[id]
		v["duration_seconds"] = last.Sub(started).Seconds()
		byID[id] = len(out)
		out = append(out, SessionTotals{Session: id, Agent: r["agent"], Person: r["user_email"], Started: started, Last: last, Values: v})
	}
	return out
}

func fieldNum(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// baselineOf gives each measure's median and 95th percentile.
func baselineOf(sessions []SessionTotals) OutlierBaseline {
	b := OutlierBaseline{Sessions: len(sessions), Enough: len(sessions) >= outlierMinSessions, Min: outlierMinSessions,
		Measures: map[string]MeasureBaseline{}}
	if len(sessions) == 0 {
		return b
	}
	for _, m := range outlierMeasures {
		v := make([]float64, len(sessions))
		for i, s := range sessions {
			v[i] = s.Values[m]
		}
		sort.Float64s(v)
		b.Measures[m] = MeasureBaseline{Median: quantileSorted(v, 0.5), P95: quantileSorted(v, 0.95)}
	}
	return b
}

// quantileSorted interpolates between the two nearest ranks.
func quantileSorted(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	pos := q * float64(len(v)-1)
	lo := int(math.Floor(pos))
	if lo+1 >= len(v) {
		return v[len(v)-1]
	}
	return v[lo] + (v[lo+1]-v[lo])*(pos-float64(lo))
}

// findOutliers lists the sessions active between from and to that are far
// above the usual in at least one measure, the most unusual first.
func findOutliers(b OutlierBaseline, sessions []SessionTotals, from, to, now time.Time) []SessionOutlier {
	if !b.Enough {
		return nil
	}
	var out []SessionOutlier
	for _, s := range sessions {
		if s.Last.Before(from) || s.Started.After(to) {
			continue
		}
		o := SessionOutlier{SessionTotals: s, Running: now.Sub(s.Last) < runningWithin}
		for _, m := range outlierMeasures {
			mb, v := b.Measures[m], s.Values[m]
			if mb.P95 <= 0 || v <= mb.P95 || v < outlierMinTimes*mb.Median {
				continue
			}
			om := OutlierMeasure{Measure: m, Value: v, Median: mb.Median, P95: mb.P95}
			if mb.Median > 0 {
				om.Times = v / mb.Median
			}
			o.Measures = append(o.Measures, om)
			o.Times = math.Max(o.Times, om.Times)
		}
		if len(o.Measures) > 0 {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Times != out[j].Times {
			return out[i].Times > out[j].Times
		}
		return out[i].Last.After(out[j].Last)
	})
	return out
}

// sessionCostLoop writes, every minute while Claude Code sessions are
// going, vigil_ai_session_cost_usd{tool, agent, session_id, user_email}
// (each running session's cost so far) and vigil_ai_session_cost_p95_usd
// {tool} (the 95th percentile of the cost of whole sessions of the last 30
// days), which the ai_module_claude rule ClaudeCodeSessionCostOutlier
// compares. The 30-day query runs only while a session is going, and at
// most every outlierCacheFor.
func (s *Server) sessionCostLoop(ctx context.Context) {
	if s.logs == nil {
		return
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			samples, err := s.sessionCostSamples(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					s.log.Warn("reading session costs failed", "err", err)
				}
				continue
			}
			if len(samples) == 0 {
				continue
			}
			if err := s.forward(ctx, "", promwire.Encode(samples)); err != nil && ctx.Err() == nil {
				s.log.Warn("writing session costs failed", "err", err)
			}
		}
	}
}

func (s *Server) sessionCostSamples(ctx context.Context, now time.Time) ([]model.Sample, error) {
	// A session's cost so far: from the last day, which covers all but the
	// longest sessions.
	rows, err := s.logQuery(ctx, `service:~"^claude-code" _msg:"claude_code.api_request" | stats by (session_id, user_email, agent) sum(cost_usd) as usd, max(_time) as last`,
		now.Add(-24*time.Hour), now, outlierMaxSessions)
	if err != nil {
		return nil, err
	}
	samples := runningCostSamples(rows, now)
	if len(samples) == 0 {
		return nil, nil
	}
	base, _, err := s.sessionTotals(ctx, now, outlierDays)
	if err != nil {
		return nil, err
	}
	if base.Enough {
		samples = append(samples, model.Sample{Name: "vigil_ai_session_cost_p95_usd", Labels: map[string]string{"tool": "claude_code"},
			Value: base.Measures["cost_usd"].P95, TS: now.UnixMilli()})
	}
	return samples, nil
}

// runningCostSamples gives the cost so far of each session that made an
// API call within runningWithin.
func runningCostSamples(rows []map[string]string, now time.Time) []model.Sample {
	var out []model.Sample
	for _, r := range rows {
		last, err := time.Parse(time.RFC3339Nano, r["last"])
		if r["session_id"] == "" || err != nil || now.Sub(last) > runningWithin {
			continue
		}
		out = append(out, model.Sample{Name: "vigil_ai_session_cost_usd", Labels: map[string]string{
			"tool": "claude_code", "agent": r["agent"], "session_id": r["session_id"], "user_email": r["user_email"]},
			Value: fieldNum(r["usd"]), TS: now.UnixMilli()})
	}
	return out
}
