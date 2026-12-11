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

// Apdex and endpoint impact for the Services pages.
//
// Apdex is (satisfied + tolerating/2) / total over a service's requests
// (its server and consumer spans): satisfied took at most T, tolerating at
// most 4T, the rest and every failed request are frustrated. T is set per
// service (ServiceInfo.ApdexMs, default apdexDefaultMs).
//
// The counts come from traces_span_duration_seconds_bucket, which the
// agent counts from every span. Its bucket bounds are fixed
// (slo.SpanBuckets), so T or 4T often falls between two of them; there the
// count is interpolated linearly inside the bucket, the same assumption
// histogram_quantile makes, and the answer says so (interpolated). T of
// 25 ms, 250 ms or 2.5 s puts both T and 4T on bounds and is exact.
//
// Impact ranks a service's endpoints by their share of the time the
// service spent on requests (rate × average duration, which over a window
// is the duration sum): the endpoint on top costs its users the most time.
//
// Fixed queries only; the service name is checked and quoted.

const (
	apdexDefaultMs = 500
	apdexMaxMs     = 7500 // 4T then stays within the last bound, 30 s
	apdexMinWindow = time.Minute
	apdexMaxWindow = 31 * 24 * time.Hour
	apdexEntry     = `kind=~"server|consumer"`
)

// apdexCounts is one Apdex score with what it was worked out from.
type apdexCounts struct {
	Requests     float64  `json:"requests"`
	Satisfied    float64  `json:"satisfied"`
	Tolerating   float64  `json:"tolerating"`
	Frustrated   float64  `json:"frustrated"`
	Score        *float64 `json:"score"` // null without requests
	Band         string   `json:"band,omitempty"`
	Interpolated bool     `json:"interpolated,omitempty"` // T or 4T fell between bucket bounds
}

type apdexEndpoint struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	apdexCounts
	Rate      float64  `json:"rate"`       // requests per second over the window
	Errors    float64  `json:"errors"`     // failed requests
	Average   *float64 `json:"average"`    // seconds
	TimeSpent float64  `json:"time_spent"` // seconds of request time in the window
	Impact    float64  `json:"impact"`     // share of the service's request time, 0..1
}

type apdexService struct {
	TMs     int  `json:"t_ms"`
	Default bool `json:"default_t"` // T is the default, not set for this service
	apdexCounts
	Endpoints []apdexEndpoint `json:"endpoints,omitempty"`
}

type apdexResult struct {
	Start    time.Time               `json:"start"`
	End      time.Time               `json:"end"`
	Services map[string]apdexService `json:"services"`
}

// apdexBand names a score the usual way.
func apdexBand(score float64) string {
	switch {
	case score >= 0.94:
		return "excellent"
	case score >= 0.85:
		return "good"
	case score >= 0.70:
		return "fair"
	case score >= 0.50:
		return "poor"
	}
	return "unacceptable"
}

type histBucket struct{ le, n float64 }

// countBelow is how many of a cumulative histogram's observations were at
// most x, and whether that is exact (x is a bound). Between two bounds the
// observations are taken as spread evenly; above the last finite bound
// nothing more is known, so the count stays at that bound.
func countBelow(bs []histBucket, x float64) (float64, bool) {
	prevLe, prevN := 0.0, 0.0
	for _, b := range bs {
		if math.Abs(b.le-x) <= 1e-9*math.Max(1, x) {
			return b.n, true
		}
		if b.le > x {
			if math.IsInf(b.le, 1) {
				return prevN, false
			}
			return prevN + (x-prevLe)/(b.le-prevLe)*(b.n-prevN), false
		}
		prevLe, prevN = b.le, b.n
	}
	return prevN, false
}

// apdexOf works out the score from the buckets of the successful requests
// and the count of all of them (failed ones included).
func apdexOf(ok []histBucket, total float64, t float64) apdexCounts {
	sort.Slice(ok, func(i, j int) bool { return ok[i].le < ok[j].le })
	// increase() over separate series can come out a little non-monotone;
	// a cumulative count never falls.
	for i := 1; i < len(ok); i++ {
		ok[i].n = math.Max(ok[i].n, ok[i-1].n)
	}
	sat, exact1 := countBelow(ok, t)
	tol, exact2 := countBelow(ok, 4*t)
	sat, tol = math.Min(sat, total), math.Min(tol, total)
	c := apdexCounts{Requests: total, Satisfied: sat, Tolerating: tol - sat, Frustrated: total - tol, Interpolated: !exact1 || !exact2}
	if total > 0 {
		v := (sat + (tol-sat)/2) / total
		c.Score, c.Band = &v, apdexBand(v)
	}
	return c
}

func (s *Server) apdexRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/apdex", s.viewer(s.handleApdex))
}

func (s *Server) handleApdex(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := strings.TrimSpace(q.Get("service"))
	if service != "" && !serviceNameRe.MatchString(service) {
		http.Error(w, "not a service name", http.StatusBadRequest)
		return
	}
	end, start := time.Now(), time.Time{}
	if v := q.Get("end"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			http.Error(w, "end is Unix seconds", http.StatusBadRequest)
			return
		}
		end = time.Unix(0, int64(f*1e9))
	}
	start = end.Add(-time.Hour)
	if v := q.Get("start"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			http.Error(w, "start is Unix seconds", http.StatusBadRequest)
			return
		}
		start = time.Unix(0, int64(f*1e9))
	}
	if d := end.Sub(start); d < apdexMinWindow || d > apdexMaxWindow {
		http.Error(w, "the time range is 1 minute to 31 days", http.StatusBadRequest)
		return
	}
	res, err := s.apdex(r.Context(), service, start, end)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

// apdexT is the threshold of a service in milliseconds, and whether it is the default.
func (s *Server) apdexT(service string) (int, bool) {
	if m := s.serviceInfo.Load(); m != nil {
		if i, ok := (*m)[service]; ok && i.ApdexMs > 0 {
			return i.ApdexMs, false
		}
	}
	return apdexDefaultMs, true
}

// apdex scores every service (service empty) or one service and each of
// its endpoints, over [start, end]. The queries do not depend on T, so
// every service is scored with its own T from the same answers.
func (s *Server) apdex(ctx context.Context, service string, start, end time.Time) (apdexResult, error) {
	res := apdexResult{Start: start.UTC(), End: end.UTC(), Services: map[string]apdexService{}}
	w := fmt.Sprintf("%ds", int(math.Round(end.Sub(start).Seconds())))
	sel, by := apdexEntry, "service"
	if service != "" {
		sel = "service=" + strconv.Quote(service) + "," + apdexEntry
		by = "service, span_name, kind"
	}
	query := func(expr string) ([]map[string]string, []float64, error) {
		series, err := ruleBackend{s}.Query(ctx, "", expr, end)
		if err != nil {
			return nil, nil, err
		}
		labels, values := make([]map[string]string, 0, len(series)), make([]float64, 0, len(series))
		for _, x := range series {
			if math.IsNaN(x.Value) || math.IsInf(x.Value, 0) {
				continue
			}
			labels, values = append(labels, x.Labels), append(values, x.Value)
		}
		return labels, values, nil
	}
	bl, bv, err := query(fmt.Sprintf(`sum by (%s, le) (increase(traces_span_duration_seconds_bucket{%s,status="ok"}[%s]))`, by, sel, w))
	if err != nil {
		return res, err
	}
	tl, tv, err := query(fmt.Sprintf(`sum by (%s) (increase(traces_spans_total{%s}[%s]))`, by, sel, w))
	if err != nil {
		return res, err
	}
	var el, sl []map[string]string
	var ev, sv []float64
	if service != "" {
		if el, ev, err = query(fmt.Sprintf(`sum by (%s) (increase(traces_spans_total{%s,status="error"}[%s]))`, by, sel, w)); err != nil {
			return res, err
		}
		if sl, sv, err = query(fmt.Sprintf(`sum by (%s) (increase(traces_span_duration_seconds_sum{%s}[%s]))`, by, sel, w)); err != nil {
			return res, err
		}
	}
	return apdexBuild(res, service, end.Sub(start).Seconds(), s.apdexT, bl, bv, tl, tv, el, ev, sl, sv), nil
}

// apdexBuild puts the query answers together; split out to test it
// without a store.
func apdexBuild(res apdexResult, service string, seconds float64, tOf func(string) (int, bool),
	bl []map[string]string, bv []float64, tl []map[string]string, tv []float64,
	el []map[string]string, ev []float64, sl []map[string]string, sv []float64) apdexResult {
	type key struct{ service, name, kind string }
	k := func(l map[string]string) key { return key{l["service"], l["span_name"], l["kind"]} }
	buckets := map[key][]histBucket{}
	for i, l := range bl {
		le, err := strconv.ParseFloat(l["le"], 64)
		if err != nil {
			continue
		}
		buckets[k(l)] = append(buckets[k(l)], histBucket{le, bv[i]})
	}
	index := func(ls []map[string]string, vs []float64) map[key]float64 {
		m := map[key]float64{}
		for i, l := range ls {
			m[k(l)] += vs[i]
		}
		return m
	}
	totals, errs, spent := index(tl, tv), index(el, ev), index(sl, sv)

	// A service's buckets and total are the sum over its endpoints.
	svcBuckets, svcTotal := map[string]map[float64]float64{}, map[string]float64{}
	for kk, bs := range buckets {
		if svcBuckets[kk.service] == nil {
			svcBuckets[kk.service] = map[float64]float64{}
		}
		for _, b := range bs {
			svcBuckets[kk.service][b.le] += b.n
		}
	}
	for kk, n := range totals {
		svcTotal[kk.service] += n
	}
	for name, total := range svcTotal {
		if total <= 0 {
			continue
		}
		var bs []histBucket
		for le, n := range svcBuckets[name] {
			bs = append(bs, histBucket{le, n})
		}
		tMs, def := tOf(name)
		res.Services[name] = apdexService{TMs: tMs, Default: def, apdexCounts: apdexOf(bs, total, float64(tMs)/1000)}
	}
	if service == "" {
		return res
	}
	svc, ok := res.Services[service]
	if !ok {
		return res
	}
	var all float64
	for kk, v := range spent {
		if kk.service == service && v > 0 {
			all += v
		}
	}
	svc.Endpoints = []apdexEndpoint{}
	for kk, total := range totals {
		if kk.service != service || total <= 0 {
			continue
		}
		e := apdexEndpoint{Name: kk.name, Kind: kk.kind, apdexCounts: apdexOf(buckets[kk], total, float64(svc.TMs)/1000),
			Rate: total / seconds, Errors: errs[kk], TimeSpent: math.Max(spent[kk], 0)}
		if e.TimeSpent > 0 {
			avg := e.TimeSpent / total
			e.Average = &avg
		}
		if all > 0 {
			e.Impact = e.TimeSpent / all
		}
		svc.Endpoints = append(svc.Endpoints, e)
	}
	sort.Slice(svc.Endpoints, func(i, j int) bool {
		a, b := svc.Endpoints[i], svc.Endpoints[j]
		if a.TimeSpent != b.TimeSpent {
			return a.TimeSpent > b.TimeSpent
		}
		return a.Name < b.Name
	})
	res.Services = map[string]apdexService{service: svc}
	return res
}
