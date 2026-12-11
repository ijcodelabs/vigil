package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/otlp"
	"github.com/ijcodelabs/vigil/internal/otlpjson"
	"github.com/ijcodelabs/vigil/internal/otlpwire"
	"github.com/ijcodelabs/vigil/internal/rules"
)

// OTLP JSON in and out of Explore. A log line, a metric query's result or
// a trace is downloaded as an OTLP export request, the form any
// OpenTelemetry tool reads, to attach to an incident or hand to someone.
// A file of that form can be opened in Explore to be looked at.
//
// The server builds the files rather than the browser: it has the stores
// (a trace comes whole from the trace store, a metric over the range from
// the metric store), and one Go mapping, tested both ways, serves the
// download, the opening of a file and the receiver's own reading of OTLP.
//
// Opening a file stores nothing. What it shows is what the receiver would
// have made of it, so it reads like the same data once it arrives.

const (
	maxImport       = 10 << 20 // an opened file
	maxExportLines  = 5000
	maxExportSeries = 2000
	maxExportPoints = 500000
	maxImportLines  = 10000
)

func (s *Server) otlpJSONRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/otlp/export/logs", s.asks(s.handleExportLogs))
	mux.HandleFunc("POST /api/v1/otlp/export/metrics", s.asks(s.handleExportMetrics))
	mux.HandleFunc("GET /api/v1/otlp/export/traces/{id}", s.viewer(s.handleExportTrace))
	mux.HandleFunc("POST /api/v1/otlp/import", s.asks(s.handleImport))
	mux.HandleFunc("POST /api/v1/attributes/logs", s.asks(func(w http.ResponseWriter, r *http.Request) {
		s.handleAttributes(w, r, s.logs)
	}))
	mux.HandleFunc("POST /api/v1/attributes/spans", s.asks(func(w http.ResponseWriter, r *http.Request) {
		if s.traces == nil {
			http.Error(w, "this server has no trace store; set storage.traces_url to a VictoriaTraces instance", http.StatusNotImplemented)
			return
		}
		s.handleAttributes(w, r, s.traces)
	}))
}

func sendOTLP(w http.ResponseWriter, name string, body []byte, err error) {
	if err != nil {
		http.Error(w, "encoding OTLP JSON: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name))
	w.Write(body)
}

func stamp(t time.Time) string { return t.UTC().Format("20060102-150405") }

// handleExportLogs takes lines as the log store answered them, the ones
// the interface shows, and gives them back as an ExportLogsServiceRequest.
func (s *Server) handleExportLogs(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Lines []map[string]string `json:"lines"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid JSON body: want {\"lines\": [...]}", http.StatusBadRequest)
		return
	}
	switch {
	case len(in.Lines) == 0:
		http.Error(w, "no lines", http.StatusBadRequest)
		return
	case len(in.Lines) > maxExportLines:
		http.Error(w, fmt.Sprintf("at most %d lines at once", maxExportLines), http.StatusRequestEntityTooLarge)
		return
	}
	name := "logs-" + stamp(time.Now()) + ".otlp.json"
	if len(in.Lines) == 1 {
		if t, err := time.Parse(time.RFC3339Nano, in.Lines[0]["_time"]); err == nil {
			name = "log-line-" + stamp(t) + ".otlp.json"
		}
	}
	body, err := otlpjson.MarshalLogs(otlpjson.FromLogRows(in.Lines))
	sendOTLP(w, name, body, err)
}

// when reads a time as the query APIs take it: Unix seconds or RFC 3339.
func when(s string) (time.Time, error) {
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Unix(0, int64(f*1e9)), nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

// handleExportMetrics runs a range query and gives its result as gauges.
func (s *Server) handleExportMetrics(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	query := strings.TrimSpace(r.Form.Get("query"))
	start, err1 := when(r.Form.Get("start"))
	end, err2 := when(r.Form.Get("end"))
	if query == "" || err1 != nil || err2 != nil || !end.After(start) {
		http.Error(w, "want query, start and end (Unix seconds or RFC 3339, end after start)", http.StatusBadRequest)
		return
	}
	step := time.Duration(0)
	if v := r.Form.Get("step"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			step = time.Duration(f * float64(time.Second))
		} else if d, err := time.ParseDuration(v); err == nil {
			step = d
		}
	}
	if step < time.Second {
		step = max(time.Second, end.Sub(start)/300)
	}
	if n := end.Sub(start) / step; n > 11000 {
		http.Error(w, "too many points per series; raise the step", http.StatusBadRequest)
		return
	}
	res, err := s.rangeMatrix(r.Context(), query, start, end, step)
	if err != nil {
		code := http.StatusBadGateway
		var qe *rules.QueryError
		if errors.As(err, &qe) && qe.Bad {
			code = http.StatusBadRequest
		}
		http.Error(w, err.Error(), code)
		return
	}
	if len(res) > maxExportSeries {
		http.Error(w, fmt.Sprintf("the query returns %d series; at most %d can be downloaded, narrow it", len(res), maxExportSeries), http.StatusRequestEntityTooLarge)
		return
	}
	series := make([]otlpjson.Series, 0, len(res))
	points := 0
	for _, m := range res {
		s := otlpjson.Series{Labels: m.labels}
		for _, p := range m.points {
			s.Points = append(s.Points, otlpjson.Point{T: p.t, V: p.v})
		}
		points += len(s.Points)
		series = append(series, s)
	}
	if points > maxExportPoints {
		http.Error(w, fmt.Sprintf("the result has %d points; at most %d can be downloaded, narrow the query or the range", points, maxExportPoints), http.StatusRequestEntityTooLarge)
		return
	}
	body, err := otlpjson.MarshalMetrics(otlpjson.FromSeries(series, query))
	sendOTLP(w, "metrics-"+stamp(end)+".otlp.json", body, err)
}

// handleExportTrace reads a whole trace from the trace store, the same
// answer the trace view draws, and gives it as an ExportTraceServiceRequest.
func (s *Server) handleExportTrace(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(r.PathValue("id"))
	if !traceIDRe.MatchString(id) {
		http.Error(w, "not a trace id", http.StatusBadRequest)
		return
	}
	if s.traces == nil {
		http.Error(w, "this server has no trace store; set storage.traces_url to a VictoriaTraces instance", http.StatusNotImplemented)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.traces.JoinPath("/select/jaeger/api/traces/"+id).String(), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp, err := s.http.Do(req)
	if err != nil {
		http.Error(w, "trace store unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		http.Error(w, "reading the trace store's answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	if resp.StatusCode == http.StatusNotFound {
		http.Error(w, "no spans are stored for this trace id", http.StatusNotFound)
		return
	}
	if resp.StatusCode != http.StatusOK {
		http.Error(w, fmt.Sprintf("trace store answered HTTP %d: %.300s", resp.StatusCode, body), http.StatusBadGateway)
		return
	}
	var ans struct {
		Data []otlpjson.JaegerTrace `json:"data"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber() // integer attributes keep every digit
	if err := dec.Decode(&ans); err != nil {
		http.Error(w, "unreadable answer from the trace store: "+err.Error(), http.StatusBadGateway)
		return
	}
	n := 0
	for _, t := range ans.Data {
		n += len(t.Spans)
	}
	if n == 0 {
		http.Error(w, "no spans are stored for this trace id", http.StatusNotFound)
		return
	}
	out, err := otlpjson.MarshalTraces(otlpjson.FromJaeger(ans.Data))
	sendOTLP(w, "trace-"+id+".otlp.json", out, err)
}

// ImportView is an opened file, in the forms Explore shows: log lines as
// the log store would answer them, series as a range query would, traces
// as the trace store's Jaeger API would.
type ImportView struct {
	Logs      []map[string]string    `json:"logs"`
	LogsTotal int                    `json:"logs_total"`
	Metrics   []ImportSeries         `json:"metrics"`
	From      float64                `json:"from,omitempty"`
	To        float64                `json:"to,omitempty"`
	Traces    []otlpjson.JaegerTrace `json:"traces"`
	Notes     []string               `json:"notes"`
}

type ImportSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImport))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, fmt.Sprintf("the file is larger than %d MB", maxImport>>20), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "reading the file: "+err.Error(), http.StatusBadRequest)
		return
	}
	reqs, err := otlpjson.Unmarshal(body)
	if err != nil {
		http.Error(w, "not an OTLP JSON file: "+err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, importView(reqs))
}

func importView(reqs *otlpjson.Requests) ImportView {
	v := ImportView{Logs: []map[string]string{}, Metrics: []ImportSeries{}, Traces: []otlpjson.JaegerTrace{}, Notes: []string{}}
	// One resource at a time, so the agent a line went through comes back
	// from a file vigil wrote (vigil.agent); the receiver itself keeps no
	// such attribute, an agent stamps its own name.
	var entries []model.LogEntry
	for _, rl := range reqs.Logs.ResourceLogs {
		got := otlp.LogEntries(&otlpwire.LogsRequest{ResourceLogs: []*logspb.ResourceLogs{rl}})
		for _, kv := range rl.GetResource().GetAttributes() {
			if kv.Key == "vigil.agent" {
				for i := range got {
					got[i].Fields["agent"] = otlp.AnyString(kv.Value)
				}
			}
		}
		entries = append(entries, got...)
	}
	v.LogsTotal = len(entries)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time > entries[j].Time })
	if len(entries) > maxImportLines {
		v.Notes = append(v.Notes, fmt.Sprintf("The file holds %d log lines; the newest %d are shown.", len(entries), maxImportLines))
		entries = entries[:maxImportLines]
	}
	for _, e := range entries {
		row := make(map[string]string, len(e.Fields)+len(e.Stream)+3)
		for k, val := range e.Fields {
			row[k] = val
		}
		keys := make([]string, 0, len(e.Stream))
		for k, val := range e.Stream {
			row[k] = val
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, k+"="+strconv.Quote(e.Stream[k]))
		}
		row["_stream"] = "{" + strings.Join(pairs, ",") + "}"
		row["_msg"] = e.Msg
		row["_time"] = time.Unix(0, e.Time).UTC().Format(time.RFC3339Nano)
		v.Logs = append(v.Logs, row)
	}
	lo, hi := int64(0), int64(0)
	for _, s := range otlpjson.SeriesOf(&reqs.Metrics) {
		is := ImportSeries{Metric: s.Labels}
		for _, p := range s.Points {
			ns := p.T.UnixNano()
			if lo == 0 || ns < lo {
				lo = ns
			}
			hi = max(hi, ns)
			is.Values = append(is.Values, [2]any{float64(ns) / 1e9, strconv.FormatFloat(p.V, 'g', -1, 64)})
		}
		v.Metrics = append(v.Metrics, is)
	}
	if lo > 0 {
		v.From, v.To = float64(lo)/1e9, float64(hi)/1e9
	}
	v.Traces = otlpjson.ToJaeger(&reqs.Traces)
	if n := len(reqs.Logs.ResourceLogs); n > 0 && v.LogsTotal == 0 {
		v.Notes = append(v.Notes, "The file has log records, but none with a message.")
	}
	return v
}

// Which attributes exist: every field of the records a query matches in a
// time window, how many records carry it, what type its values look like
// and its most common values. The log store and the trace store (spans
// as rows) both answer it, with their field_names and a top pipe.

const (
	attrFields     = 40 // fields whose values are looked up
	attrValues     = 5
	attrConcurrent = 6
)

type AttrValue struct {
	Value string `json:"value"`
	Hits  int64  `json:"hits"`
}

type Attribute struct {
	Name   string      `json:"name"`
	Hits   int64       `json:"hits"`
	Type   string      `json:"type"` // number, bool, string; from the most common values
	Values []AttrValue `json:"values"`
}

type AttributeSummary struct {
	Total      int64       `json:"total"` // records the query matches
	Attributes []Attribute `json:"attributes"`
	More       int         `json:"more"` // fields left out, the least common
	Errors     []string    `json:"errors"`
}

func (s *Server) handleAttributes(w http.ResponseWriter, r *http.Request, store *url.URL) {
	r.ParseForm()
	query := strings.TrimSpace(r.Form.Get("query"))
	if query == "" {
		query = "*"
	}
	sum, err := s.attributeSummary(r.Context(), store, query, r.Form.Get("start"), r.Form.Get("end"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, sum)
}

func (s *Server) attributeSummary(ctx context.Context, store *url.URL, query, start, end string) (AttributeSummary, error) {
	sum := AttributeSummary{Attributes: []Attribute{}, Errors: []string{}}
	form := url.Values{"query": {query}}
	if start != "" {
		form.Set("start", start)
	}
	if end != "" {
		form.Set("end", end)
	}
	var names struct {
		Values []struct {
			Value string `json:"value"`
			Hits  int64  `json:"hits"`
		} `json:"values"`
	}
	if err := s.logsqlJSON(ctx, store, "field_names", form, &names); err != nil {
		return sum, err
	}
	for _, n := range names.Values {
		if n.Value == "_time" {
			sum.Total = n.Hits
		}
		if strings.HasPrefix(n.Value, "_") {
			continue // the store's own: _msg, _time, _stream, _stream_id
		}
		sum.Attributes = append(sum.Attributes, Attribute{Name: n.Value, Hits: n.Hits, Values: []AttrValue{}})
	}
	sort.SliceStable(sum.Attributes, func(i, j int) bool {
		a, b := sum.Attributes[i], sum.Attributes[j]
		return a.Hits > b.Hits || a.Hits == b.Hits && a.Name < b.Name
	})
	if len(sum.Attributes) > attrFields {
		sum.More = len(sum.Attributes) - attrFields
		sum.Attributes = sum.Attributes[:attrFields]
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, attrConcurrent)
	for i := range sum.Attributes {
		wg.Add(1)
		go func(a *Attribute) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			f := strconv.Quote(a.Name)
			q := url.Values{"query": {fmt.Sprintf("%s | filter %s:* | top %d by (%s)", query, f, attrValues, f)}}
			for k, v := range form {
				if k != "query" {
					q[k] = v
				}
			}
			rows, err := s.logsqlRows(ctx, store, q)
			if err != nil {
				mu.Lock()
				sum.Errors = append(sum.Errors, a.Name+": "+err.Error())
				mu.Unlock()
				return
			}
			for _, row := range rows {
				h, _ := strconv.ParseInt(row["hits"], 10, 64)
				a.Values = append(a.Values, AttrValue{Value: row[a.Name], Hits: h})
			}
			sort.SliceStable(a.Values, func(i, j int) bool { return a.Values[i].Hits > a.Values[j].Hits })
			a.Type = typeOf(a.Values)
		}(&sum.Attributes[i])
	}
	wg.Wait()
	sort.Strings(sum.Errors)
	return sum, nil
}

// typeOf guesses a field's type from its values. The stores keep text, so
// this is what the values look like, which is what a filter or a matcher
// written against them needs to know.
func typeOf(values []AttrValue) string {
	if len(values) == 0 {
		return "string"
	}
	isNum, isBool := true, true
	for _, v := range values {
		if _, err := strconv.ParseFloat(v.Value, 64); err != nil {
			isNum = false
		}
		if v.Value != "true" && v.Value != "false" {
			isBool = false
		}
	}
	switch {
	case isBool:
		return "bool"
	case isNum:
		return "number"
	}
	return "string"
}

func (s *Server) logsqlPost(ctx context.Context, store *url.URL, op string, form url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, store.JoinPath("/select/logsql/"+op).String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("store unreachable: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		return nil, fmt.Errorf("query refused (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (s *Server) logsqlJSON(ctx context.Context, store *url.URL, op string, form url.Values, into any) error {
	resp, err := s.logsqlPost(ctx, store, op, form)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(into)
}

func (s *Server) logsqlRows(ctx context.Context, store *url.URL, form url.Values) ([]map[string]string, error) {
	resp, err := s.logsqlPost(ctx, store, "query", form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []map[string]string
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 4<<20))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var m map[string]string
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			out = append(out, m)
		}
	}
	return out, sc.Err()
}
