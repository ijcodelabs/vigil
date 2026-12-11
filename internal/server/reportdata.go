package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The server runs a dashboard's panels itself for a scheduled email and
// for a share link: what the interface does in the browser (dashboards.js,
// run), done here so that neither a mail reader nor a visitor without an
// account ever sends a query. Only the stored panel queries run, with the
// variable values the schedule or link fixed.

const (
	reportMaxSeries = 40  // series read per timeseries panel, as the interface draws
	reportMaxRows   = 200 // rows of a table panel
	reportMaxLines  = 50  // log lines of a logs panel
	reportPoints    = 200 // points per series over the range
)

// panelData is what one panel showed over the range.
type panelData struct {
	Panel  Panel
	Series []seriesData // timeseries
	Total  int          // timeseries: series the queries returned, before the cut
	Values []valueData  // stat and table: one value per series and query
	Lines  []map[string]string
	Err    string
	// Skipped says why a panel is not shown outside vigil (maps).
	Skipped string
}

type seriesData struct {
	Name   string
	Labels map[string]string
	T      []int64 // unix seconds
	V      []float64
}

// stats are the last value, the lowest, the highest and the mean.
func (s seriesData) stats() (last, lo, hi, avg float64) {
	if len(s.V) == 0 {
		return math.NaN(), math.NaN(), math.NaN(), math.NaN()
	}
	lo, hi = math.Inf(1), math.Inf(-1)
	sum := 0.0
	for _, v := range s.V {
		lo, hi, sum = math.Min(lo, v), math.Max(hi, v), sum+v
	}
	return s.V[len(s.V)-1], lo, hi, sum / float64(len(s.V))
}

type valueData struct {
	Labels map[string]string
	Name   string
	Value  float64
	Q      int // which query
}

var (
	dashVarRe = regexp.MustCompile(`\$([a-z][a-z0-9_]*)`)
	legendRe  = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
)

// fillQuery puts the variables' values into an expression the way the
// interface does: a variable without a value (All) matches everything,
// and $__range / $__range_s are the length of the range.
func fillQuery(expr string, vars []Variable, values map[string]string, span time.Duration) string {
	expr = dashVarRe.ReplaceAllStringFunc(expr, func(m string) string {
		name := m[1:]
		for _, v := range vars {
			if v.Name == name {
				if values[name] != "" {
					return values[name]
				}
				return ".*"
			}
		}
		return m
	})
	secs := max(60, int(span.Round(time.Second).Seconds()))
	expr = strings.ReplaceAll(expr, "$__range_s", strconv.Itoa(secs))
	return strings.ReplaceAll(expr, "$__range", strconv.Itoa(secs)+"s")
}

func legendOf(q Query, labels map[string]string) string {
	if q.Legend != "" {
		return legendRe.ReplaceAllStringFunc(q.Legend, func(m string) string {
			return labels[legendRe.FindStringSubmatch(m)[1]]
		})
	}
	return seriesName(labels)
}

// seriesName is name{a="1", b="2"}, as Explore writes it.
func seriesName(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + `="` + labels[k] + `"`
	}
	name := labels["__name__"]
	switch {
	case len(parts) > 0:
		return name + "{" + strings.Join(parts, ", ") + "}"
	case name != "":
		return name
	}
	return "{}"
}

// runPanels runs every panel of a dashboard over [from, to].
func (s *Server) runPanels(ctx context.Context, d *Dashboard, values map[string]string, from, to time.Time) []panelData {
	out := make([]panelData, len(d.Panels))
	for i, p := range d.Panels {
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		out[i] = s.runPanel(pctx, p, d.Variables, values, from, to)
		cancel()
	}
	return out
}

func (s *Server) runPanel(ctx context.Context, p Panel, vars []Variable, values map[string]string, from, to time.Time) panelData {
	pd := panelData{Panel: p}
	// Maps show the layout of what a system reaches; in vigil only admins
	// see them, so they never leave it.
	if p.Type == "map" {
		pd.Skipped = "Maps are shown in vigil only."
		return pd
	}
	logs := p.Source == "logs" || p.Type == "logs"
	store, prefix := s.metrics, "/api/v1/"
	switch {
	case logs:
		store, prefix = s.logs, "/select/logsql/"
	case p.Source == "history":
		if s.history == nil {
			pd.Err = "no history store is set up"
			return pd
		}
		store = s.history
	}
	span := to.Sub(from)
	exprs := make([]string, len(p.Queries))
	for i, q := range p.Queries {
		exprs[i] = fillQuery(q.Expr, vars, values, span)
	}
	unix := func(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
	var err error
	switch p.Type {
	case "logs":
		limit := p.Limit
		if limit <= 0 || limit > reportMaxLines {
			limit = reportMaxLines
		}
		pd.Lines, err = s.panelLogLines(ctx, exprs[0], from, to, limit)
	case "timeseries":
		minStep := 5.0
		if logs {
			minStep = 10
		}
		step := int(math.Max(minStep, math.Ceil(span.Seconds()/reportPoints)))
		for i, q := range p.Queries {
			form := url.Values{"query": {exprs[i]}, "start": {unix(from)}, "end": {unix(to)}, "step": {strconv.Itoa(step)}}
			op := "query_range"
			if logs {
				op, form["step"] = "stats_query_range", []string{strconv.Itoa(step) + "s"}
			}
			var res []storeSeries
			if res, err = s.askStore(ctx, store, prefix+op, form); err != nil {
				break
			}
			for _, r := range res {
				pd.Total++
				if len(pd.Series) < reportMaxSeries {
					pd.Series = append(pd.Series, seriesData{Name: legendOf(q, r.Metric), Labels: r.Metric, T: r.T, V: r.V})
				}
			}
		}
	default: // stat and table: one value per series at the end of the range
		for i, q := range p.Queries {
			form := url.Values{"query": {exprs[i]}, "time": {unix(to)}}
			op := "query"
			if logs {
				op = "stats_query"
				form.Set("query", fmt.Sprintf("_time:[%s, %s] %s", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), exprs[i]))
			}
			var res []storeSeries
			if res, err = s.askStore(ctx, store, prefix+op, form); err != nil {
				break
			}
			for _, r := range res {
				if len(r.V) > 0 && len(pd.Values) < reportMaxRows*len(p.Queries) {
					pd.Values = append(pd.Values, valueData{Labels: r.Metric, Name: legendOf(q, r.Metric), Value: r.V[len(r.V)-1], Q: i})
				}
			}
		}
	}
	if err != nil {
		pd.Err = err.Error()
	}
	return pd
}

type storeSeries struct {
	Metric map[string]string
	T      []int64
	V      []float64
}

// askStore sends one query to a store's Prometheus-style API (the log
// store answers its stats queries in the same shape) and reads vectors,
// matrices and scalars alike.
func (s *Server) askStore(ctx context.Context, store *url.URL, path string, form url.Values) ([]storeSeries, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, store.JoinPath(path).String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, errors.New("the store did not answer")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("query refused (HTTP %d): %s", resp.StatusCode, msg)
	}
	var res struct {
		Data struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, errors.New("unreadable answer from the store")
	}
	num := func(v any) (float64, bool) {
		str, _ := v.(string)
		f, err := strconv.ParseFloat(str, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	ts := func(v any) int64 { f, _ := v.(float64); return int64(f) }
	var out []storeSeries
	switch res.Data.ResultType {
	case "matrix":
		var rows []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		}
		if err := json.Unmarshal(res.Data.Result, &rows); err != nil {
			return nil, errors.New("unreadable answer from the store")
		}
		for _, r := range rows {
			sr := storeSeries{Metric: r.Metric}
			for _, p := range r.Values {
				if v, ok := num(p[1]); ok {
					sr.T, sr.V = append(sr.T, ts(p[0])), append(sr.V, v)
				}
			}
			out = append(out, sr)
		}
	case "vector":
		var rows []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		}
		if err := json.Unmarshal(res.Data.Result, &rows); err != nil {
			return nil, errors.New("unreadable answer from the store")
		}
		for _, r := range rows {
			if v, ok := num(r.Value[1]); ok {
				out = append(out, storeSeries{Metric: r.Metric, T: []int64{ts(r.Value[0])}, V: []float64{v}})
			}
		}
	case "scalar":
		var p [2]any
		if json.Unmarshal(res.Data.Result, &p) == nil {
			if v, ok := num(p[1]); ok {
				out = append(out, storeSeries{Metric: map[string]string{}, T: []int64{ts(p[0])}, V: []float64{v}})
			}
		}
	}
	for i := range out {
		if out[i].Metric == nil {
			out[i].Metric = map[string]string{}
		}
	}
	return out, nil
}

// panelLogLines reads the newest lines of a LogsQL query in the range.
func (s *Server) panelLogLines(ctx context.Context, expr string, from, to time.Time, limit int) ([]map[string]string, error) {
	form := url.Values{"query": {expr}, "start": {strconv.FormatInt(from.Unix(), 10)}, "end": {strconv.FormatInt(to.Unix(), 10)},
		"limit": {strconv.Itoa(limit)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.logs.JoinPath("/select/logsql/query").String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, errors.New("the log store did not answer")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("query refused (HTTP %d): %.300s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out []map[string]string
	for _, l := range strings.Split(string(body), "\n") {
		var row map[string]string
		if l = strings.TrimSpace(l); l != "" && json.Unmarshal([]byte(l), &row) == nil {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["_time"] > out[j]["_time"] })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
