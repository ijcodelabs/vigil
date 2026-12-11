package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/otlpjson"
	"github.com/ijcodelabs/vigil/internal/server"
)

// fakeStores answers as the metric, log and trace stores would, for the
// OTLP JSON and attribute routes.
func fakeStores(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/api/v1/query_range":
			if q == "bad(" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"status":"error","error":"unparseable"}`)
				return
			}
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[`+
				`{"metric":{"__name__":"otlpjsontest_temp","room":"a"},"values":[[1765447200,"21.5"],[1765447260,"22"]]}]}}`)
		case "/select/logsql/field_names":
			fmt.Fprint(w, `{"values":[{"value":"_msg","hits":10},{"value":"_time","hits":10},{"value":"agent","hits":10},`+
				`{"value":"status","hits":8},{"value":"cached","hits":3},{"value":"path","hits":8}]}`)
		case "/select/logsql/query":
			switch {
			case strings.Contains(q, `top 5 by ("status")`):
				fmt.Fprint(w, "{\"status\":\"200\",\"hits\":\"6\"}\n{\"status\":\"500\",\"hits\":\"2\"}\n")
			case strings.Contains(q, `top 5 by ("cached")`):
				fmt.Fprint(w, "{\"cached\":\"true\",\"hits\":\"3\"}\n")
			case strings.Contains(q, `top 5 by ("path")`):
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, "no")
			default:
				fmt.Fprint(w, "{\"agent\":\"web-01\",\"hits\":\"10\"}\n")
			}
		case "/select/jaeger/api/traces/0af7651916cd43dd8448eb211c80319c":
			fmt.Fprint(w, `{"data":[{"traceID":"af7651916cd43dd8448eb211c80319c","spans":[{"traceID":"af7651916cd43dd8448eb211c80319c",`+
				`"spanID":"f067aa0ba902b7","operationName":"GET /checkout","references":[],"startTime":1765447200000000,"duration":250000,`+
				`"tags":[{"key":"span.kind","type":"string","value":"server"},{"key":"http.status_code","type":"int64","value":500},`+
				`{"key":"error","type":"bool","value":true}],"logs":[],"processID":"p1"}],`+
				`"processes":{"p1":{"serviceName":"shop-api","tags":[{"key":"host.name","type":"string","value":"web-01"}]}}}]}`)
		case "/select/jaeger/api/traces/00000000000000000000000000000001":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func otlpServer(t *testing.T, traces bool) (*httptest.Server, func(method, path, ctype, body string) (int, http.Header, string)) {
	store := fakeStores(t)
	t.Cleanup(store.Close)
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin",
		HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = store.URL, store.URL
	if traces {
		cfg.Storage.TracesURL = store.URL
	}
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	central := httptest.NewServer(srv.Handler())
	t.Cleanup(central.Close)
	do := func(method, path, ctype, body string) (int, http.Header, string) {
		req, _ := http.NewRequest(method, central.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	return central, do
}

const form = "application/x-www-form-urlencoded"

func TestExportOTLPJSON(t *testing.T) {
	_, do := otlpServer(t, true)

	// A log line.
	code, h, body := do("POST", "/api/v1/otlp/export/logs", "application/json",
		`{"lines":[{"_msg":"payment refused","_time":"2026-12-11T10:00:00Z","_stream":"{agent=\"web-01\"}","agent":"web-01","level":"error","order":"1234"}]}`)
	if code != 200 || !strings.Contains(h.Get("Content-Disposition"), "log-line-20261211-100000.otlp.json") {
		t.Fatalf("%d %v %s", code, h, body)
	}
	r, err := otlpjson.Unmarshal([]byte(body))
	if err != nil || len(r.Logs.ResourceLogs) != 1 {
		t.Fatalf("%v %s", err, body)
	}
	if !strings.Contains(body, `"severityNumber": 17`) || !strings.Contains(body, `"vigil.agent"`) {
		t.Fatalf("log line:\n%s", body)
	}
	// Opened again, it is the line it was.
	code, _, opened := do("POST", "/api/v1/otlp/import", "application/json", body)
	var v server.ImportView
	json.Unmarshal([]byte(opened), &v)
	if code != 200 || len(v.Logs) != 1 || v.Logs[0]["agent"] != "web-01" || v.Logs[0]["order"] != "1234" || v.Logs[0]["level"] != "error" ||
		v.Logs[0]["_time"] != "2026-12-11T10:00:00Z" {
		t.Fatalf("opened again: %d %s", code, opened)
	}
	if code, _, _ := do("POST", "/api/v1/otlp/export/logs", "application/json", `{"lines":[]}`); code != 400 {
		t.Fatalf("no lines: %d", code)
	}

	// A metric query over a range.
	code, _, body = do("POST", "/api/v1/otlp/export/metrics", form, "query=otlpjsontest_temp&start=1765447200&end=1765447300&step=60")
	if code != 200 || !strings.Contains(body, `"gauge"`) || !strings.Contains(body, `"timeUnixNano": "1765447260000000000"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, body := do("POST", "/api/v1/otlp/export/metrics", form, "query=bad(&start=1765447200&end=1765447300"); code != 400 {
		t.Fatalf("bad query: %d %s", code, body)
	}
	if code, _, _ := do("POST", "/api/v1/otlp/export/metrics", form, "query=x&start=10&end=5"); code != 400 {
		t.Fatalf("end before start: %d", code)
	}

	// A trace, with the leading zeros the Jaeger answer left out put back.
	code, h, body = do("GET", "/api/v1/otlp/export/traces/0af7651916cd43dd8448eb211c80319c", "", "")
	if code != 200 || !strings.Contains(h.Get("Content-Disposition"), "trace-0af7651916cd43dd8448eb211c80319c") {
		t.Fatalf("%d %s", code, body)
	}
	for _, want := range []string{`"traceId": "0af7651916cd43dd8448eb211c80319c"`, `"spanId": "00f067aa0ba902b7"`, `"kind": 2`,
		`"code": 2`, `"intValue": "500"`, `"stringValue": "shop-api"`, `"endTimeUnixNano": "1765447200250000000"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
	if code, _, _ := do("GET", "/api/v1/otlp/export/traces/00000000000000000000000000000001", "", ""); code != 404 {
		t.Fatalf("empty trace: %d", code)
	}
	if code, _, _ := do("GET", "/api/v1/otlp/export/traces/nothex", "", ""); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
}

func TestExportTraceWithoutStore(t *testing.T) {
	_, do := otlpServer(t, false)
	if code, _, _ := do("GET", "/api/v1/otlp/export/traces/0af7651916cd43dd8448eb211c80319c", "", ""); code != 501 {
		t.Fatalf("%d", code)
	}
	if code, _, _ := do("POST", "/api/v1/attributes/spans", form, "query=*"); code != 501 {
		t.Fatalf("%d", code)
	}
}

func TestImportOTLPJSON(t *testing.T) {
	_, do := otlpServer(t, false)
	file := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop-api"}}]},"scopeLogs":[{"logRecords":[` +
		`{"timeUnixNano":"1765447200000000000","severityNumber":17,"body":{"stringValue":"payment refused"},"traceId":"0AF7651916CD43DD8448EB211C80319C",` +
		`"attributes":[{"key":"order","value":{"intValue":"1234"}}]}]}]}]}` + "\n" +
		`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"otlpjsontest.temp","gauge":{"dataPoints":[{"asDouble":21.5,"timeUnixNano":"1765447200000000000"}]}}]}]}]}` + "\n" +
		`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop-api"}}]},"scopeSpans":[{"spans":[` +
		`{"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"00f067aa0ba902b7","name":"GET /checkout","kind":2,` +
		`"startTimeUnixNano":"1765447200000000000","endTimeUnixNano":"1765447200250000000","status":{"code":2}}]}]}]}`
	code, _, body := do("POST", "/api/v1/otlp/import", "application/json", file)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var v server.ImportView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Logs) != 1 || v.Logs[0]["_msg"] != "payment refused" || v.Logs[0]["level"] != "error" || v.Logs[0]["service"] != "shop-api" ||
		v.Logs[0]["order"] != "1234" || v.Logs[0]["trace_id"] != "0af7651916cd43dd8448eb211c80319c" || v.Logs[0]["_time"] != "2025-12-11T10:00:00Z" {
		t.Fatalf("logs %v", v.Logs)
	}
	if len(v.Metrics) != 1 || v.Metrics[0].Metric["__name__"] != "otlpjsontest_temp" || v.From != 1765447200 {
		t.Fatalf("metrics %+v", v.Metrics)
	}
	if len(v.Traces) != 1 || len(v.Traces[0].Spans) != 1 || v.Traces[0].Processes["p1"].ServiceName != "shop-api" {
		t.Fatalf("traces %+v", v.Traces)
	}
	failed := false
	for _, tag := range v.Traces[0].Spans[0].Tags {
		failed = failed || tag.Key == "error" && tag.Value == true
	}
	if !failed {
		t.Fatalf("the failed span is not marked: %+v", v.Traces[0].Spans[0].Tags)
	}

	for in, want := range map[string]string{
		`{"hello":1}`: "not an OTLP export request",
		`[1,2`:        "not JSON",
		`{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"12"}]}]}]}`: "spanId",
	} {
		if code, _, body := do("POST", "/api/v1/otlp/import", "application/json", in); code != 400 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", in, code, body)
		}
	}
	big := `{"resourceLogs":[],"pad":"` + strings.Repeat("x", 10<<20) + `"}`
	if code, _, body := do("POST", "/api/v1/otlp/import", "application/json", big); code != 413 {
		t.Fatalf("too big: %d %s", code, body)
	}
}

func TestAttributeSummary(t *testing.T) {
	_, do := otlpServer(t, false)
	code, _, body := do("POST", "/api/v1/attributes/logs", form, "query=*&start=1765447200&end=1765447300")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var s server.AttributeSummary
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Total != 10 || len(s.Attributes) != 4 {
		t.Fatalf("%+v", s)
	}
	// Most common first, ties by name; the store's own fields left out.
	names := []string{}
	for _, a := range s.Attributes {
		names = append(names, a.Name)
	}
	if strings.Join(names, ",") != "agent,path,status,cached" {
		t.Fatalf("order %v", names)
	}
	status, cached := s.Attributes[2], s.Attributes[3]
	if status.Type != "number" || len(status.Values) != 2 || status.Values[0].Value != "200" || status.Values[0].Hits != 6 {
		t.Fatalf("status %+v", status)
	}
	if cached.Type != "bool" || s.Attributes[0].Type != "string" {
		t.Fatalf("types %+v %+v", cached, s.Attributes[0])
	}
	// A field the store would not summarise is named, the rest still shown.
	if len(s.Errors) != 1 || !strings.HasPrefix(s.Errors[0], "path:") {
		t.Fatalf("errors %v", s.Errors)
	}
}
