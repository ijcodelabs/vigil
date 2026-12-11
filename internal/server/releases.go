package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Release comparison: a service's endpoints in one service.version against
// another, from the span metrics the agents count (they carry the version
// as service_version). No deploy time is assumed: the versions are ordered
// by when each was first seen in the window, and each version's numbers
// come only from its own spans, so two versions running side by side
// during a rollout compare correctly.
//
// The server works it out rather than the page: the per-version join, the
// first-seen order and the noise rules are the same for the page, the API
// and anything that asks on a person's behalf. The queries are fixed; the
// only thing the caller gives that reaches the store is the quoted service
// name. The versions are picked from the answer, never written into a query.

const (
	releaseMinRequests = 20 // fewer on either side: no verdict for that endpoint
	releaseMinWindow   = 5 * time.Minute
	releaseMaxWindow   = 31 * 24 * time.Hour
	releaseDefault     = 24 * time.Hour
	releasePoints      = 720 // the range query that finds first and last seen
)

// releaseVersion is one service.version seen in the window.
type releaseVersion struct {
	Version   string    `json:"version"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// BeforeWindow: it was already running when the window started, so
	// FirstSeen is the window's start, not when it appeared.
	BeforeWindow bool    `json:"before_window"`
	Requests     float64 `json:"requests"`
	Errors       float64 `json:"errors"`
	// Other: versions beyond what the agent counts per service at a time
	// are lumped together under "(other)"; they cannot be compared.
	Other bool `json:"other,omitempty"`
}

// releaseSide is one endpoint (or the whole service) in one version.
type releaseSide struct {
	Requests float64  `json:"requests"`
	Rate     float64  `json:"rate"` // per second while the version was seen
	ErrorPct float64  `json:"error_pct"`
	P50      *float64 `json:"p50"` // seconds
	P95      *float64 `json:"p95"`
}

// releaseRow compares one endpoint (or, with Name "", the whole service).
type releaseRow struct {
	Name string       `json:"name"`
	Kind string       `json:"kind,omitempty"`
	A    *releaseSide `json:"a"` // nil: the endpoint had no requests in a
	B    *releaseSide `json:"b"`
	// Enough: both sides have at least min_requests; without it there are
	// no verdicts.
	Enough  bool    `json:"enough"`
	Errors  string  `json:"errors,omitempty"` // a verdict: worse, better, no change
	P50     string  `json:"p50,omitempty"`
	P95     string  `json:"p95,omitempty"`
	Verdict string  `json:"verdict"` // the three together, or "not enough data", "new", "gone"
	Why     string  `json:"why,omitempty"`
	ErrorZ  float64 `json:"error_z,omitempty"`
}

type releaseResult struct {
	Service     string           `json:"service"`
	From        time.Time        `json:"from"`
	To          time.Time        `json:"to"`
	Step        string           `json:"step"`
	Versions    []releaseVersion `json:"versions"`    // oldest first, by first seen
	Unversioned float64          `json:"unversioned"` // requests from spans without service.version
	A           string           `json:"a,omitempty"` // the baseline
	B           string           `json:"b,omitempty"` // compared with it
	Total       *releaseRow      `json:"total,omitempty"`
	Endpoints   []releaseRow     `json:"endpoints"`
	MinRequests int              `json:"min_requests"`
	Verdict     string           `json:"verdict,omitempty"`
	Limits      []string         `json:"limits"`
}

func (s *Server) releaseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/services/{name}/releases", s.viewer(s.handleReleases))
}

func (s *Server) handleReleases(w http.ResponseWriter, r *http.Request) {
	service := strings.TrimSpace(r.PathValue("name"))
	if service == "" || len(service) > 200 {
		http.Error(w, "give a service name", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	to := time.Now()
	if v := q.Get("to"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			http.Error(w, "to is a time in Unix seconds", http.StatusBadRequest)
			return
		}
		to = time.Unix(0, int64(f*1e9))
	}
	from := to.Add(-releaseDefault)
	if v := q.Get("from"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			http.Error(w, "from is a time in Unix seconds", http.StatusBadRequest)
			return
		}
		from = time.Unix(0, int64(f*1e9))
	}
	if d := to.Sub(from); d < releaseMinWindow || d > releaseMaxWindow {
		http.Error(w, "the window is 5 minutes to 31 days", http.StatusBadRequest)
		return
	}
	a, b := q.Get("a"), q.Get("b")
	if len(a) > 200 || len(b) > 200 {
		http.Error(w, "version too long", http.StatusBadRequest)
		return
	}
	res, err := s.releases(r.Context(), service, from, to, a, b)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

// releaseKey is one endpoint in one version.
type releaseKey struct{ name, kind, version string }

func (s *Server) releases(ctx context.Context, service string, from, to time.Time, a, b string) (releaseResult, error) {
	window := to.Sub(from).Truncate(time.Second)
	step := max(time.Minute, (window / releasePoints).Truncate(time.Minute))
	res := releaseResult{Service: service, From: from.UTC(), To: to.UTC(), Step: windowName(step),
		Versions: []releaseVersion{}, Endpoints: []releaseRow{}, MinRequests: releaseMinRequests, Limits: []string{}}
	sel := fmt.Sprintf(`service=%s,kind=~"server|consumer"`, strconv.Quote(service))
	w := windowName(window)

	// When each version was seen: the steps in which its requests grew.
	seen, err := s.queryRange(ctx, fmt.Sprintf(`sum by (service_version) (increase(traces_spans_total{%s}[%s]))`, sel, windowName(step)), from, to, step)
	if err != nil {
		return res, err
	}
	type span struct{ first, last time.Time }
	spans := map[string]span{}
	for _, sr := range seen {
		v := sr.Labels["service_version"]
		for _, p := range sr.Points {
			if math.IsNaN(p.V) || p.V <= 0 {
				continue
			}
			sp, ok := spans[v]
			// A point covers the step that ends at it.
			start := p.T.Add(-step)
			if !ok || start.Before(sp.first) {
				sp.first = start
			}
			if !ok || p.T.After(sp.last) {
				sp.last = p.T
			}
			spans[v] = sp
		}
	}

	query := func(expr string) (map[releaseKey]float64, error) {
		series, err := ruleBackend{s}.Query(ctx, "", expr, to)
		if err != nil {
			return nil, err
		}
		out := map[releaseKey]float64{}
		for _, sr := range series {
			if math.IsNaN(sr.Value) || math.IsInf(sr.Value, 0) {
				continue
			}
			out[releaseKey{sr.Labels["span_name"], sr.Labels["kind"], sr.Labels["service_version"]}] = sr.Value
		}
		return out, nil
	}
	exprs := []string{
		fmt.Sprintf(`sum by (span_name, kind, service_version) (increase(traces_spans_total{%s}[%s]))`, sel, w),
		fmt.Sprintf(`sum by (span_name, kind, service_version) (increase(traces_spans_total{%s,status="error"}[%s]))`, sel, w),
		fmt.Sprintf(`histogram_quantile(0.5, sum by (span_name, kind, service_version, le) (increase(traces_span_duration_seconds_bucket{%s}[%s])))`, sel, w),
		fmt.Sprintf(`histogram_quantile(0.95, sum by (span_name, kind, service_version, le) (increase(traces_span_duration_seconds_bucket{%s}[%s])))`, sel, w),
		// The whole service per version: its quantiles cannot be made from the endpoints'.
		fmt.Sprintf(`histogram_quantile(0.5, sum by (service_version, le) (increase(traces_span_duration_seconds_bucket{%s}[%s])))`, sel, w),
		fmt.Sprintf(`histogram_quantile(0.95, sum by (service_version, le) (increase(traces_span_duration_seconds_bucket{%s}[%s])))`, sel, w),
	}
	answers := make([]map[releaseKey]float64, len(exprs))
	for i, e := range exprs {
		if answers[i], err = query(e); err != nil {
			return res, err
		}
	}
	reqs, errs, p50, p95, tp50, tp95 := answers[0], answers[1], answers[2], answers[3], answers[4], answers[5]

	// The versions, with their totals.
	totals := map[string]*releaseVersion{}
	for k, n := range reqs {
		if k.version == "" {
			res.Unversioned += n
			continue
		}
		v := totals[k.version]
		if v == nil {
			v = &releaseVersion{Version: k.version, Other: k.version == "(other)"}
			totals[k.version] = v
		}
		v.Requests += n
		v.Errors += errs[k]
	}
	for name, v := range totals {
		if v.Requests < 0.5 {
			continue // its series exist, but nothing in this window
		}
		sp, ok := spans[name]
		if !ok { // seen in the total but between the range's points: the window's end
			sp = span{to, to}
		}
		if !sp.first.After(from) {
			sp.first, v.BeforeWindow = from, true
		}
		v.FirstSeen, v.LastSeen = sp.first.UTC(), sp.last.UTC()
		res.Versions = append(res.Versions, *v)
	}
	sortVersions(res.Versions)
	if res.Unversioned > 0 {
		res.Limits = append(res.Limits, fmt.Sprintf("%.0f requests came from spans without service.version; they are in no version", res.Unversioned))
	}

	// Which two: as asked, or the newest against the one before.
	comparable := []string{}
	byName := map[string]releaseVersion{}
	for _, v := range res.Versions {
		byName[v.Version] = v
		if !v.Other {
			comparable = append(comparable, v.Version)
		}
	}
	if b == "" && len(comparable) > 0 {
		b = comparable[len(comparable)-1]
	}
	if a == b {
		a = "" // the one before it, then
	}
	if a == "" {
		for i, v := range comparable {
			if v == b && i > 0 {
				a = comparable[i-1]
			}
		}
	}
	if _, ok := byName[a]; !ok {
		a = ""
	}
	if _, ok := byName[b]; !ok {
		b = ""
	}
	if a == "" || b == "" {
		res.Limits = append(res.Limits, "Fewer than two versions with requests in this time: nothing to compare")
		return res, nil
	}
	res.A, res.B = a, b
	va, vb := byName[a], byName[b]
	if va.BeforeWindow && vb.BeforeWindow {
		res.Limits = append(res.Limits, "Both versions were already running when the window started; their order is by when they were last seen")
	}

	// A version's rate is per second of the time it was seen, so a version
	// that ran for an hour is not diluted by the rest of the window.
	active := func(v releaseVersion) float64 {
		return math.Max(v.LastSeen.Sub(v.FirstSeen).Seconds(), step.Seconds())
	}
	side := func(v releaseVersion, n, e float64, m50, m95 map[releaseKey]float64, k releaseKey) *releaseSide {
		if n < 0.5 {
			return nil
		}
		sd := &releaseSide{Requests: n, Rate: n / active(v), ErrorPct: 100 * e / n}
		if x, ok := m50[k]; ok {
			sd.P50 = &x
		}
		if x, ok := m95[k]; ok {
			sd.P95 = &x
		}
		return sd
	}
	total := releaseRow{
		A: side(va, va.Requests, va.Errors, tp50, tp95, releaseKey{version: a}),
		B: side(vb, vb.Requests, vb.Errors, tp50, tp95, releaseKey{version: b}),
	}
	judgeRelease(&total)
	res.Total = &total

	type ep struct{ name, kind string }
	eps := map[ep]bool{}
	for k := range reqs {
		if k.version == a || k.version == b {
			eps[ep{k.name, k.kind}] = true
		}
	}
	for e := range eps {
		ka, kb := releaseKey{e.name, e.kind, a}, releaseKey{e.name, e.kind, b}
		row := releaseRow{Name: e.name, Kind: e.kind,
			A: side(va, reqs[ka], errs[ka], p50, p95, ka),
			B: side(vb, reqs[kb], errs[kb], p50, p95, kb)}
		if row.A == nil && row.B == nil {
			continue
		}
		judgeRelease(&row)
		res.Endpoints = append(res.Endpoints, row)
	}
	// Worse first, then by traffic.
	rank := map[string]int{verdictWorse: 0, verdictMixed: 1, "new": 2, "gone": 3, verdictBetter: 4, verdictSame: 5, verdictNoData: 6}
	sort.Slice(res.Endpoints, func(i, j int) bool {
		x, y := res.Endpoints[i], res.Endpoints[j]
		if rank[x.Verdict] != rank[y.Verdict] {
			return rank[x.Verdict] < rank[y.Verdict]
		}
		nx, ny := requestsOf(x), requestsOf(y)
		if nx != ny {
			return nx > ny
		}
		return x.Name < y.Name
	})
	res.Verdict = total.Verdict
	worse := 0
	for _, e := range res.Endpoints {
		if e.Verdict == verdictWorse || e.Verdict == verdictMixed {
			worse++
		}
	}
	if worse > 0 && total.Verdict != verdictWorse {
		res.Verdict = verdictMixed
		if total.Verdict == verdictSame || total.Verdict == verdictNoData {
			res.Verdict = verdictWorse
		}
	}
	res.Limits = append(res.Limits,
		fmt.Sprintf("Endpoints with fewer than %d requests in either version get no verdict", releaseMinRequests),
		"Percentiles are estimated from the agent's duration buckets; small differences inside one bucket are not told apart",
		"Different traffic in the two versions' times (load, other changes) is not told apart")
	return res, nil
}

func requestsOf(r releaseRow) float64 {
	n := 0.0
	if r.A != nil {
		n += r.A.Requests
	}
	if r.B != nil {
		n += r.B.Requests
	}
	return n
}

// sortVersions orders by first seen, then last seen, then name: the order
// releases came in, as far as the spans show it.
func sortVersions(vs []releaseVersion) {
	sort.SliceStable(vs, func(i, j int) bool {
		x, y := vs[i], vs[j]
		if !x.FirstSeen.Equal(y.FirstSeen) {
			return x.FirstSeen.Before(y.FirstSeen)
		}
		if !x.LastSeen.Equal(y.LastSeen) {
			return x.LastSeen.Before(y.LastSeen)
		}
		return x.Version < y.Version
	})
}

// Thresholds of a change beyond noise. Failures: the share must move by at
// least a percentage point, to at least twice (or half) what it was, and
// the difference must be unlikely to be chance (two-proportion z of 2, about
// 95%). Latency: at least 25 ms (median) or 50 ms (95th percentile), and
// at least a quarter more (or less).
const (
	releaseErrMinDiff = 1.0
	releaseErrFactor  = 2.0
	releaseErrZ       = 2.0
	releaseP50MinDiff = 0.025
	releaseP95MinDiff = 0.05
	releaseLatFactor  = 1.25
)

// judgeRelease fills a row's verdicts from its two sides.
func judgeRelease(r *releaseRow) {
	switch {
	case r.A == nil && r.B == nil:
		r.Verdict = verdictNoData
		return
	case r.A == nil:
		r.Verdict, r.Why = "new", "no requests in the baseline version"
		return
	case r.B == nil:
		r.Verdict, r.Why = "gone", "no requests in the compared version"
		return
	}
	if r.A.Requests < releaseMinRequests || r.B.Requests < releaseMinRequests {
		r.Verdict, r.Why = verdictNoData, "too few requests"
		return
	}
	r.Enough = true
	var why []string
	r.ErrorZ = twoProportionZ(r.A.ErrorPct/100, r.A.Requests, r.B.ErrorPct/100, r.B.Requests)
	r.Errors = compareUp(r.A.ErrorPct, r.B.ErrorPct, releaseErrMinDiff, releaseErrFactor)
	if math.Abs(r.ErrorZ) < releaseErrZ {
		r.Errors = verdictSame
	}
	if r.Errors != verdictSame {
		why = append(why, fmt.Sprintf("failed %.1f%% → %.1f%%", r.A.ErrorPct, r.B.ErrorPct))
	}
	lat := func(a, b *float64, minDiff float64, name string) string {
		if a == nil || b == nil {
			return ""
		}
		v := compareUp(*a, *b, minDiff, releaseLatFactor)
		if v != verdictSame {
			why = append(why, fmt.Sprintf("%s %.0f ms → %.0f ms", name, 1000**a, 1000**b))
		}
		return v
	}
	r.P50 = lat(r.A.P50, r.B.P50, releaseP50MinDiff, "median")
	r.P95 = lat(r.A.P95, r.B.P95, releaseP95MinDiff, "95th percentile")
	sigs := []verifySignal{{Verdict: r.Errors}, {Verdict: r.P50}, {Verdict: r.P95}}
	r.Verdict = combine(sigs)
	r.Why = strings.Join(why, ", ")
}

// twoProportionZ is the z statistic of the difference between two shares
// (pb - pa), pooled; 0 when it cannot be told.
func twoProportionZ(pa, na, pb, nb float64) float64 {
	if na <= 0 || nb <= 0 {
		return 0
	}
	p := (pa*na + pb*nb) / (na + nb)
	se := math.Sqrt(p * (1 - p) * (1/na + 1/nb))
	if se == 0 {
		return 0
	}
	return (pb - pa) / se
}
