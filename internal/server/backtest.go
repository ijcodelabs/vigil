package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	commonmodel "github.com/prometheus/common/model"

	"github.com/ijcodelabs/vigil/internal/rules"
)

// Backtesting a rule: how often it would have fired over the last hours or
// days, shown before it is saved. The expression is run once as a range
// query at the group's interval and the rule is replayed over the result
// (rules.Backtest), so `for` and `keep_firing_for` count as they do live.
// Metric rules only: a log rule's `_time:5m` window slides with each
// evaluation, which a range query over the log store does not give.

const (
	backtestMaxSteps  = 10080 // a week at one minute
	backtestMaxSeries = 2000
	backtestMaxShown  = 200 // firings listed; the totals count all
)

type backtestRequest struct {
	Type          string `json:"type"`
	Expr          string `json:"expr"`
	For           string `json:"for"`
	KeepFiringFor string `json:"keep_firing_for"`
	Interval      string `json:"interval"` // the group's; 1m when empty
	Hours         int    `json:"hours"`    // how far back, 1 to 168
}

type backtestResponse struct {
	rules.BacktestResult
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	Step        float64   `json:"step_seconds"`
	Evaluations int       `json:"evaluations"`
	Series      int       `json:"series"` // series the expression returned at some point
	// Coarse is set when the range needed a longer step than the interval,
	// so `for` and short firings are seen less exactly.
	Coarse bool `json:"coarse,omitempty"`
	Shown  int  `json:"shown"` // firings listed, when there were more
	Total  int  `json:"total"`
}

func (s *Server) handleBacktest(w http.ResponseWriter, r *http.Request) {
	var req backtestRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.Expr = strings.TrimSpace(req.Expr)
	if req.Type == "" {
		req.Type = rules.TypeMetrics
	}
	dur := func(name, v string) (time.Duration, bool) {
		if strings.TrimSpace(v) == "" {
			return 0, true
		}
		d, err := commonmodel.ParseDuration(strings.TrimSpace(v))
		if err != nil {
			http.Error(w, fmt.Sprintf("%s: %v", name, err), http.StatusBadRequest)
			return 0, false
		}
		return time.Duration(d), true
	}
	hold, ok1 := dur("for", req.For)
	keep, ok2 := dur("keep_firing_for", req.KeepFiringFor)
	interval, ok3 := dur("interval", req.Interval)
	if !ok1 || !ok2 || !ok3 {
		return
	}
	switch {
	case req.Type == rules.TypeLogs:
		http.Error(w, "log rules cannot be backtested yet; only metric rules", http.StatusBadRequest)
		return
	case req.Type != rules.TypeMetrics:
		http.Error(w, "type must be metrics", http.StatusBadRequest)
		return
	case req.Expr == "":
		http.Error(w, "an expression is needed", http.StatusBadRequest)
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}
	if req.Hours <= 0 {
		req.Hours = 72
	}
	req.Hours = min(req.Hours, 168)

	span := time.Duration(req.Hours) * time.Hour
	step := max(interval.Truncate(time.Second), time.Second)
	coarse := false
	if n := span / step; n > backtestMaxSteps {
		// The shortest whole-second step that fits: a week of a 30s rule is read at 60s.
		per := time.Duration(backtestMaxSteps) * time.Second
		step = (span + per - 1) / per * time.Second
		coarse = true
	}
	now := time.Now()
	// Aligned to the step, so the store answers at the times asked for.
	end := now.Truncate(step)
	start := end.Add(-span).Truncate(step)

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	matrix, err := s.rangeMatrix(ctx, req.Expr, start, end, step)
	if err != nil {
		status := http.StatusBadGateway
		if qe, ok := err.(*rules.QueryError); ok && qe.Bad {
			status = http.StatusBadRequest
		}
		http.Error(w, err.Error(), status)
		return
	}
	if len(matrix) > backtestMaxSeries {
		http.Error(w, fmt.Sprintf("the expression returns %d series over this range; narrow it to at most %d", len(matrix), backtestMaxSeries), http.StatusBadRequest)
		return
	}

	n := int(end.Sub(start)/step) + 1
	steps := make([]rules.Step, n)
	for i := range steps {
		steps[i].At = start.Add(time.Duration(i) * step)
	}
	for _, m := range matrix {
		prev := -1
		for _, p := range m.points {
			i := int((p.t.Sub(start) + step/2) / step)
			switch {
			case i < 0 || i >= n:
			case i == prev: // a store answering off the grid: one value per step, the later one
				steps[i].Series[len(steps[i].Series)-1].Value = p.v
			default:
				steps[i].Series = append(steps[i].Series, rules.Series{Labels: m.labels, Value: p.v})
				prev = i
			}
		}
	}
	rule := rules.Rule{Alert: "Backtest", Expr: req.Expr, For: commonmodel.Duration(hold), KeepFiringFor: commonmodel.Duration(keep)}
	res, err := rules.Backtest(rules.Group{Name: "backtest", Type: rules.TypeMetrics}, rule, steps)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The name in the request is not known here; the alert's own labels are.
	for i := range res.Firings {
		delete(res.Firings[i].Labels, "alertname")
	}
	out := backtestResponse{BacktestResult: res, From: start, To: end, Step: step.Seconds(),
		Evaluations: n, Series: len(matrix), Coarse: coarse, Total: len(res.Firings)}
	if len(out.Firings) > backtestMaxShown {
		out.Firings = out.Firings[:backtestMaxShown]
	}
	out.Shown = len(out.Firings)
	writeJSON(w, out)
}

type matrixSeries struct {
	labels map[string]string
	points []struct {
		t time.Time
		v float64
	}
}

// rangeMatrix runs a range query against the metric store. Errors are
// rules.QueryError, Bad when the store refused the expression itself.
func (s *Server) rangeMatrix(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]matrixSeries, error) {
	u := s.metrics.JoinPath("/api/v1/query_range")
	u.RawQuery = url.Values{"query": {expr}, "start": {strconv.FormatInt(start.Unix(), 10)},
		"end": {strconv.FormatInt(end.Unix(), 10)}, "step": {strconv.Itoa(int(step.Seconds())) + "s"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, &rules.QueryError{Msg: "store unreachable: " + err.Error()}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, &rules.QueryError{Msg: "reading the store's answer: " + err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return nil, &rules.QueryError{Bad: resp.StatusCode/100 == 4, Msg: fmt.Sprintf("query refused (HTTP %d): %s", resp.StatusCode, msg)}
	}
	var res struct {
		Data struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, &rules.QueryError{Msg: "unreadable range response: " + err.Error()}
	}
	out := make([]matrixSeries, 0, len(res.Data.Result))
	for _, row := range res.Data.Result {
		m := matrixSeries{labels: row.Metric}
		if m.labels == nil {
			m.labels = map[string]string{}
		}
		for _, v := range row.Values {
			ts, _ := v[0].(float64)
			str, _ := v[1].(string)
			f, err := strconv.ParseFloat(str, 64)
			if err != nil {
				continue
			}
			m.points = append(m.points, struct {
				t time.Time
				v float64
			}{time.Unix(0, int64(ts*1e9)), f})
		}
		out = append(out, m)
	}
	return out, nil
}
