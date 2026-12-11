package otlpjson

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ijcodelabs/vigil/internal/otlp"
	"github.com/ijcodelabs/vigil/internal/otlpwire"
)

// The examples of the OTLP specification (opentelemetry-proto/examples),
// shortened: upper-case hex ids, enums as numbers, int64 as strings.
const specTrace = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"my.service"}}]},
 "scopeSpans":[{"scope":{"name":"my.library","version":"1.0.0"},"spans":[{
  "traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"EEE19B7EC3C1B174","parentSpanId":"EEE19B7EC3C1B173",
  "name":"I'm a server span","startTimeUnixNano":"1544712660000000000","endTimeUnixNano":"1544712661000000000","kind":2,
  "attributes":[{"key":"my.span.attr","value":{"stringValue":"some value"}}],"somethingNewer":true}]}]}]}`

const specLogs = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"my.service"}}]},
 "scopeLogs":[{"scope":{"name":"my.library","version":"1.0.0"},"logRecords":[{
  "timeUnixNano":"1544712660300000000","observedTimeUnixNano":"1544712660300000000","severityNumber":10,"severityText":"Information",
  "traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"EEE19B7EC3C1B174","body":{"stringValue":"Example log record"},
  "attributes":[{"key":"string.attribute","value":{"stringValue":"some string"}},{"key":"boolean.attribute","value":{"boolValue":true}},
   {"key":"int.attribute","value":{"intValue":"10"}},{"key":"double.attribute","value":{"doubleValue":637.704}}]}]}]}]}`

const specMetrics = `{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"my.service"}}]},
 "scopeMetrics":[{"scope":{"name":"my.library"},"metrics":[
  {"name":"my.counter","unit":"1","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[
    {"asDouble":5,"startTimeUnixNano":"1544712660300000000","timeUnixNano":"1544712660300000000","attributes":[{"key":"my.counter.attr","value":{"stringValue":"some value"}}]}]}},
  {"name":"my.gauge","gauge":{"dataPoints":[{"asDouble":10,"timeUnixNano":"1544712660300000000"},{"asInt":"12","timeUnixNano":"1544712670300000000"}]}},
  {"name":"my.histogram","histogram":{"aggregationTemporality":1,"dataPoints":[{"startTimeUnixNano":"1544712660300000000","timeUnixNano":"1544712660300000000",
    "count":"2","sum":2,"bucketCounts":["1","1"],"explicitBounds":[1],"min":0,"max":2}]}}]}]}]}`

func TestSpecTraceRoundTrip(t *testing.T) {
	r, err := Unmarshal([]byte(specTrace))
	if err != nil {
		t.Fatal(err)
	}
	sp := r.Traces.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if hex.EncodeToString(sp.TraceId) != "5b8efff798038103d269b633813fc60c" || hex.EncodeToString(sp.ParentSpanId) != "eee19b7ec3c1b173" {
		t.Fatalf("ids: %x %x", sp.TraceId, sp.ParentSpanId)
	}
	if sp.Kind != tracepb.Span_SPAN_KIND_SERVER || sp.StartTimeUnixNano != 1544712660000000000 {
		t.Fatalf("kind %v start %d", sp.Kind, sp.StartTimeUnixNano)
	}
	out, err := MarshalTraces(&r.Traces)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"traceId": "5b8efff798038103d269b633813fc60c"`, `"spanId": "eee19b7ec3c1b174"`,
		`"kind": 2`, `"startTimeUnixNano": "1544712660000000000"`, `"resourceSpans"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in\n%s", want, s)
		}
	}
	back, err := Unmarshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(back.Traces.ResourceSpans[0], r.Traces.ResourceSpans[0]) {
		t.Fatal("trace changed on the way out and back")
	}
}

func TestSpecLogsRoundTrip(t *testing.T) {
	r, err := Unmarshal([]byte(specLogs))
	if err != nil {
		t.Fatal(err)
	}
	rec := r.Logs.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if rec.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_INFO2 || rec.Attributes[2].Value.GetIntValue() != 10 {
		t.Fatalf("record: %v", rec)
	}
	out, err := MarshalLogs(&r.Logs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"intValue": "10"`) || !strings.Contains(string(out), `"severityNumber": 10`) {
		t.Fatalf("int64 and enums as the spec writes them:\n%s", out)
	}
	back, _ := Unmarshal(out)
	if !proto.Equal(back.Logs.ResourceLogs[0], r.Logs.ResourceLogs[0]) {
		t.Fatal("logs changed on the way out and back")
	}
}

func TestSpecMetricsAsSeries(t *testing.T) {
	r, err := Unmarshal([]byte(specMetrics))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, s := range SeriesOf(&r.Metrics) {
		got[s.Labels["__name__"]] = len(s.Points)
		if s.Labels["service"] != "my.service" {
			t.Errorf("%v: no service label", s.Labels)
		}
	}
	want := map[string]int{"my_counter": 1, "my_gauge": 2, "my_histogram_count": 1, "my_histogram_sum": 1}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: %d points, want %d (all: %v)", k, got[k], n, got)
		}
	}
	out, _ := MarshalMetrics(&r.Metrics)
	back, err := Unmarshal(out)
	if err != nil || !proto.Equal(back.Metrics.ResourceMetrics[0], r.Metrics.ResourceMetrics[0]) {
		t.Fatalf("metrics changed on the way out and back: %v", err)
	}
}

// protojson writes ids as base64; files saved that way are read too.
func TestBase64IDsAndLines(t *testing.T) {
	b, err := os.ReadFile("../otlp/testdata/claude_code/traces.json")
	if err != nil {
		t.Fatal(err)
	}
	// Two requests, one per line, as the collector's file exporter writes.
	var compact strings.Builder
	var v any
	json.Unmarshal(b, &v)
	line, _ := json.Marshal(v)
	compact.Write(line)
	compact.WriteString("\n")
	compact.WriteString(strings.ReplaceAll(specLogs, "\n", ""))
	r, err := Unmarshal([]byte(compact.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Traces.ResourceSpans) == 0 || len(r.Logs.ResourceLogs) != 1 {
		t.Fatalf("read %d resources of spans and %d of logs", len(r.Traces.ResourceSpans), len(r.Logs.ResourceLogs))
	}
	if n := len(r.Traces.ResourceSpans[0].ScopeSpans[0].Spans[0].TraceId); n != 16 {
		t.Fatalf("trace id of %d bytes", n)
	}
}

func TestUnmarshalErrors(t *testing.T) {
	for in, want := range map[string]string{
		``:                      "empty",
		`{"resourceLogs": [`:    "not JSON",
		`{"hello": 1}`:          "not an OTLP export request",
		`{"resourceSpans": {}}`: "not a list",
		`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"xyz"}]}]}]}`:          "traceId",
		`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"soon"}]}]}]}`: "resource 1",
	} {
		_, err := Unmarshal([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func TestLogRowsBack(t *testing.T) {
	rows := []map[string]string{{
		"_msg": "payment refused", "_time": "2026-12-11T10:00:00.123456789Z", "_stream_id": "0001",
		"_stream": `{agent="web-01",service="shop-api",source="otlp"}`, "agent": "web-01", "service": "shop-api", "source": "otlp",
		"level": "error", "trace_id": "5b8efff798038103d269b633813fc60c", "span_id": "eee19b7ec3c1b174",
		"logger": "shop.payments", "order": "1234", "attr_source": "checkout",
	}}
	req := FromLogRows(rows)
	rl := req.ResourceLogs[0]
	res := map[string]string{}
	for _, kv := range rl.Resource.Attributes {
		res[kv.Key] = kv.Value.GetStringValue()
	}
	if res["vigil.agent"] != "web-01" || res["service.name"] != "shop-api" || res["source"] != "otlp" || len(res) != 3 {
		t.Fatalf("resource %v", res)
	}
	sl := rl.ScopeLogs[0]
	rec := sl.LogRecords[0]
	if sl.Scope.Name != "shop.payments" || rec.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_ERROR ||
		rec.TimeUnixNano != uint64(time.Date(2026, 12, 11, 10, 0, 0, 123456789, time.UTC).UnixNano()) || len(rec.TraceId) != 16 {
		t.Fatalf("record %v", rec)
	}
	attrs := map[string]string{}
	for _, kv := range rec.Attributes {
		attrs[kv.Key] = kv.Value.GetStringValue()
	}
	if len(attrs) != 2 || attrs["order"] != "1234" || attrs["source"] != "checkout" {
		t.Fatalf("attributes %v", attrs)
	}
	// What the receiver makes of it is the line it came from.
	e := otlp.LogEntries(req)[0]
	if e.Msg != "payment refused" || e.Fields["level"] != "error" || e.Fields["trace_id"] != rows[0]["trace_id"] ||
		e.Fields["order"] != "1234" || e.Fields["attr_source"] != "checkout" || e.Stream["service"] != "shop-api" {
		t.Fatalf("received back as %+v", e)
	}
}

func TestSeriesToGauges(t *testing.T) {
	at := time.Unix(1765447200, 0)
	req := FromSeries([]Series{
		{Labels: map[string]string{"__name__": "otlpjsontest_temp", "room": "a"}, Points: []Point{{at, 21.5}, {at.Add(time.Minute), 22}}},
		{Labels: map[string]string{"room": "b"}, Points: []Point{{at, 1}}},
	}, `otlpjsontest_temp`)
	out, err := MarshalMetrics(req)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Unmarshal(out)
	if err != nil {
		t.Fatal(err)
	}
	ms := back.Metrics.ResourceMetrics[0].ScopeMetrics[0].Metrics
	if len(ms) != 2 || ms[0].Name != "otlpjsontest_temp" || ms[1].Name != "query_result" || ms[0].Description != "otlpjsontest_temp" {
		t.Fatalf("metrics %v", ms)
	}
	pts := ms[0].GetGauge().DataPoints
	if len(pts) != 2 || pts[1].GetAsDouble() != 22 || pts[0].Attributes[0].Key != "room" || pts[0].TimeUnixNano != uint64(at.UnixNano()) {
		t.Fatalf("points %v", pts)
	}
	series := SeriesOf(&back.Metrics)
	if len(series) != 2 || series[0].Labels["room"] != "a" || len(series[0].Points) != 2 {
		t.Fatalf("series %v", series)
	}
}

// A trace read from the trace store's Jaeger API comes out as it went in.
func TestJaegerRoundTrip(t *testing.T) {
	kv := func(k string, v *commonpb.AnyValue) *commonpb.KeyValue { return &commonpb.KeyValue{Key: k, Value: v} }
	s := func(v string) *commonpb.AnyValue {
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
	}
	tid, _ := hex.DecodeString("0af7651916cd43dd8448eb211c80319c")
	root, _ := hex.DecodeString("00f067aa0ba902b7")
	child, _ := hex.DecodeString("b7ad6b7169203331")
	in := &otlpwire.TraceRequest{ResourceSpans: []*tracepb.ResourceSpans{
		{Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", s("shop-api")), kv("host.name", s("web-01"))}},
			ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "net/http", Version: "1.2"}, Spans: []*tracepb.Span{{
				TraceId: tid, SpanId: root, Name: "GET /checkout", Kind: tracepb.Span_SPAN_KIND_SERVER,
				StartTimeUnixNano: 1765447200000000000, EndTimeUnixNano: 1765447200250000000,
				Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "boom"},
				Attributes: []*commonpb.KeyValue{kv("http.status_code", &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 500}}),
					kv("retry", &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}),
					kv("ratio", &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: 0.25}})},
				Events: []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: 1765447200200000000, Attributes: []*commonpb.KeyValue{kv("exception.message", s("no stock"))}}},
			}}}}},
		{Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", s("stock"))}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				TraceId: tid, SpanId: child, ParentSpanId: root, Name: "reserve", Kind: tracepb.Span_SPAN_KIND_INTERNAL,
				StartTimeUnixNano: 1765447200010000000, EndTimeUnixNano: 1765447200190000000, TraceState: "vendor=1",
				Links: []*tracepb.Span_Link{{TraceId: tid, SpanId: child}},
			}}}}},
	}}
	j := ToJaeger(in)
	if len(j) != 1 || len(j[0].Spans) != 2 || j[0].Processes["p1"].ServiceName != "shop-api" {
		t.Fatalf("jaeger %+v", j)
	}
	// Through JSON, as it comes from the store.
	b, _ := json.Marshal(j)
	var parsed []JaegerTrace
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		t.Fatal(err)
	}
	back := FromJaeger(parsed)
	if len(back.ResourceSpans) != 2 {
		t.Fatalf("%d resources", len(back.ResourceSpans))
	}
	for i := range in.ResourceSpans {
		if !proto.Equal(in.ResourceSpans[i], back.ResourceSpans[i]) {
			t.Errorf("resource %d:\n in  %v\n out %v", i, in.ResourceSpans[i], back.ResourceSpans[i])
		}
	}
}
