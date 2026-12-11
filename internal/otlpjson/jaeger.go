package otlpjson

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ijcodelabs/vigil/internal/otlp"
	"github.com/ijcodelabs/vigil/internal/otlpwire"
)

// The trace store answers whole traces through its Jaeger API, which is
// also what the trace view in the interface draws. These turn a trace in
// that form into OTLP and back, with the names OpenTelemetry uses when it
// maps between the two (span.kind, otel.status_code, otel.scope.name).
// Jaeger counts in microseconds, so nanoseconds below that are lost.

// JaegerTrace is one trace as the Jaeger API answers it.
type JaegerTrace struct {
	TraceID   string                   `json:"traceID"`
	Spans     []JaegerSpan             `json:"spans"`
	Processes map[string]JaegerProcess `json:"processes"`
}

type JaegerSpan struct {
	TraceID       string      `json:"traceID"`
	SpanID        string      `json:"spanID"`
	OperationName string      `json:"operationName"`
	References    []JaegerRef `json:"references"`
	Flags         uint32      `json:"flags,omitempty"`
	StartTime     int64       `json:"startTime"` // microseconds since the epoch
	Duration      int64       `json:"duration"`  // microseconds
	Tags          []JaegerTag `json:"tags"`
	Logs          []JaegerLog `json:"logs"`
	ProcessID     string      `json:"processID"`
}

type JaegerRef struct {
	RefType string `json:"refType"`
	TraceID string `json:"traceID"`
	SpanID  string `json:"spanID"`
}

type JaegerTag struct {
	Key   string `json:"key"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type JaegerLog struct {
	Timestamp int64       `json:"timestamp"`
	Fields    []JaegerTag `json:"fields"`
}

type JaegerProcess struct {
	ServiceName string      `json:"serviceName"`
	Tags        []JaegerTag `json:"tags"`
}

var kindNames = map[tracepb.Span_SpanKind]string{
	tracepb.Span_SPAN_KIND_INTERNAL: "internal", tracepb.Span_SPAN_KIND_SERVER: "server",
	tracepb.Span_SPAN_KIND_CLIENT: "client", tracepb.Span_SPAN_KIND_PRODUCER: "producer",
	tracepb.Span_SPAN_KIND_CONSUMER: "consumer",
}

// padID gives an id its full length: Jaeger may leave out leading zeros.
func padID(s string, n int) []byte {
	s = strings.ToLower(s)
	if len(s) < 2*n {
		s = strings.Repeat("0", 2*n-len(s)) + s
	}
	return hexID(s, n)
}

func tagValue(t JaegerTag) *commonpb.AnyValue {
	text := func() string {
		switch v := t.Value.(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		case nil:
			return ""
		}
		b, _ := json.Marshal(t.Value)
		return string(b)
	}
	num := func() (float64, bool) {
		switch v := t.Value.(type) {
		case float64:
			return v, true
		case json.Number:
			f, err := v.Float64()
			return f, err == nil
		case string:
			f, err := strconv.ParseFloat(v, 64)
			return f, err == nil
		}
		return 0, false
	}
	typ := strings.ToLower(t.Type)
	if typ == "" { // no type given: the JSON value's own
		switch t.Value.(type) {
		case bool:
			typ = "bool"
		case float64, json.Number:
			typ = "float64"
			if n, ok := t.Value.(json.Number); ok && !strings.ContainsAny(n.String(), ".eE") {
				typ = "int64"
			}
		}
	}
	switch typ {
	case "bool":
		b, ok := t.Value.(bool)
		if !ok {
			b = text() == "true"
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: b}}
	case "int64":
		if n, ok := t.Value.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: i}}
			}
		}
		if f, ok := num(); ok {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(f)}}
		}
	case "float64":
		if f, ok := num(); ok {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: f}}
		}
	case "binary":
		if b, err := base64.StdEncoding.DecodeString(text()); err == nil {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: b}}
		}
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text()}}
}

func tagOf(key string, v *commonpb.AnyValue) JaegerTag {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_BoolValue:
		return JaegerTag{key, "bool", x.BoolValue}
	case *commonpb.AnyValue_IntValue:
		return JaegerTag{key, "int64", x.IntValue}
	case *commonpb.AnyValue_DoubleValue:
		return JaegerTag{key, "float64", x.DoubleValue}
	case *commonpb.AnyValue_BytesValue:
		return JaegerTag{key, "binary", base64.StdEncoding.EncodeToString(x.BytesValue)}
	}
	return JaegerTag{key, "string", anyText(v)}
}

// anyText is a value as text; lists and maps as JSON.
func anyText(v *commonpb.AnyValue) string {
	if s, ok := v.GetValue().(*commonpb.AnyValue_StringValue); ok {
		return s.StringValue
	}
	return otlp.AnyString(v)
}

// FromJaeger turns traces in the Jaeger form into one export request: a
// resource per process, a scope per instrumentation scope within it.
func FromJaeger(traces []JaegerTrace) *otlpwire.TraceRequest {
	out := &otlpwire.TraceRequest{}
	for _, tr := range traces {
		resources := map[string]*tracepb.ResourceSpans{}
		scopes := map[string]*tracepb.ScopeSpans{}
		for _, sp := range tr.Spans {
			rs := resources[sp.ProcessID]
			if rs == nil {
				p := tr.Processes[sp.ProcessID]
				res := &resourcepb.Resource{}
				if p.ServiceName != "" {
					res.Attributes = append(res.Attributes, str("service.name", p.ServiceName))
				}
				for _, t := range p.Tags {
					if t.Key != "service.name" {
						res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: t.Key, Value: tagValue(t)})
					}
				}
				rs = &tracepb.ResourceSpans{Resource: res}
				resources[sp.ProcessID] = rs
				out.ResourceSpans = append(out.ResourceSpans, rs)
			}
			span := &tracepb.Span{
				TraceId: padID(sp.TraceID, 16), SpanId: padID(sp.SpanID, 8), Name: sp.OperationName, Flags: sp.Flags,
				StartTimeUnixNano: uint64(sp.StartTime) * 1000, EndTimeUnixNano: uint64(sp.StartTime+sp.Duration) * 1000,
			}
			var scope commonpb.InstrumentationScope
			failed := false
			for _, t := range sp.Tags {
				v := tagValue(t)
				switch t.Key {
				case "span.kind":
					for k, n := range kindNames {
						if n == anyText(v) {
							span.Kind = k
						}
					}
				case "otel.status_code":
					switch strings.ToUpper(anyText(v)) {
					case "OK":
						span.Status = statusWith(span.Status, tracepb.Status_STATUS_CODE_OK)
					case "ERROR":
						span.Status = statusWith(span.Status, tracepb.Status_STATUS_CODE_ERROR)
					}
				case "otel.status_description":
					if span.Status == nil {
						span.Status = &tracepb.Status{}
					}
					span.Status.Message = anyText(v)
				case "error":
					failed = anyText(v) == "true"
				case "otel.scope.name", "otel.library.name":
					scope.Name = anyText(v)
				case "otel.scope.version", "otel.library.version":
					scope.Version = anyText(v)
				case "w3c.tracestate":
					span.TraceState = anyText(v)
				case "internal.span.format":
					// The Jaeger query service's own note on where the span came from.
				default:
					span.Attributes = append(span.Attributes, &commonpb.KeyValue{Key: t.Key, Value: v})
				}
			}
			if failed && span.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_UNSET {
				span.Status = statusWith(span.Status, tracepb.Status_STATUS_CODE_ERROR)
			}
			parentSet := false
			for _, ref := range sp.References {
				if ref.RefType == "CHILD_OF" && !parentSet && (ref.TraceID == "" || strings.EqualFold(strings.TrimLeft(ref.TraceID, "0"), strings.TrimLeft(sp.TraceID, "0"))) {
					span.ParentSpanId, parentSet = padID(ref.SpanID, 8), true
					continue
				}
				tid := ref.TraceID
				if tid == "" {
					tid = sp.TraceID
				}
				span.Links = append(span.Links, &tracepb.Span_Link{TraceId: padID(tid, 16), SpanId: padID(ref.SpanID, 8)})
			}
			for _, l := range sp.Logs {
				ev := &tracepb.Span_Event{TimeUnixNano: uint64(l.Timestamp) * 1000}
				for _, f := range l.Fields {
					if f.Key == "event" {
						ev.Name = anyText(tagValue(f))
						continue
					}
					ev.Attributes = append(ev.Attributes, &commonpb.KeyValue{Key: f.Key, Value: tagValue(f)})
				}
				span.Events = append(span.Events, ev)
			}
			key := sp.ProcessID + "\x00" + scope.Name + "\x00" + scope.Version
			ss := scopes[key]
			if ss == nil {
				ss = &tracepb.ScopeSpans{}
				if scope.Name != "" || scope.Version != "" {
					ss.Scope = &commonpb.InstrumentationScope{Name: scope.Name, Version: scope.Version}
				}
				scopes[key] = ss
				rs.ScopeSpans = append(rs.ScopeSpans, ss)
			}
			ss.Spans = append(ss.Spans, span)
		}
	}
	return out
}

func statusWith(s *tracepb.Status, code tracepb.Status_StatusCode) *tracepb.Status {
	if s == nil {
		s = &tracepb.Status{}
	}
	s.Code = code
	return s
}

// ToJaeger turns the spans of a request into traces in the Jaeger form,
// one per trace id, in the order they first appear.
func ToJaeger(in *otlpwire.TraceRequest) []JaegerTrace {
	var out []JaegerTrace
	index := map[string]int{}
	for ri, rs := range in.GetResourceSpans() {
		pid := fmt.Sprintf("p%d", ri+1)
		proc := JaegerProcess{ServiceName: "unknown", Tags: []JaegerTag{}}
		for _, kv := range rs.GetResource().GetAttributes() {
			if kv.Key == "service.name" {
				proc.ServiceName = anyText(kv.Value)
				continue
			}
			proc.Tags = append(proc.Tags, tagOf(kv.Key, kv.Value))
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				tid := hex.EncodeToString(sp.GetTraceId())
				i, ok := index[tid]
				if !ok {
					i = len(out)
					index[tid] = i
					out = append(out, JaegerTrace{TraceID: tid, Processes: map[string]JaegerProcess{}})
				}
				out[i].Processes[pid] = proc
				js := JaegerSpan{TraceID: tid, SpanID: hex.EncodeToString(sp.GetSpanId()), OperationName: sp.GetName(),
					Flags: sp.GetFlags(), StartTime: int64(sp.GetStartTimeUnixNano() / 1000), ProcessID: pid,
					References: []JaegerRef{}, Tags: []JaegerTag{}, Logs: []JaegerLog{}}
				if end := sp.GetEndTimeUnixNano(); end > sp.GetStartTimeUnixNano() {
					js.Duration = int64(end/1000) - js.StartTime
				}
				if p := sp.GetParentSpanId(); len(p) > 0 {
					js.References = append(js.References, JaegerRef{"CHILD_OF", tid, hex.EncodeToString(p)})
				}
				for _, l := range sp.GetLinks() {
					js.References = append(js.References, JaegerRef{"FOLLOWS_FROM", hex.EncodeToString(l.GetTraceId()), hex.EncodeToString(l.GetSpanId())})
				}
				for _, kv := range sp.GetAttributes() {
					js.Tags = append(js.Tags, tagOf(kv.Key, kv.Value))
				}
				if n, ok := kindNames[sp.GetKind()]; ok {
					js.Tags = append(js.Tags, JaegerTag{"span.kind", "string", n})
				}
				switch sp.GetStatus().GetCode() {
				case tracepb.Status_STATUS_CODE_OK:
					js.Tags = append(js.Tags, JaegerTag{"otel.status_code", "string", "OK"})
				case tracepb.Status_STATUS_CODE_ERROR:
					js.Tags = append(js.Tags, JaegerTag{"otel.status_code", "string", "ERROR"}, JaegerTag{"error", "bool", true})
				}
				if m := sp.GetStatus().GetMessage(); m != "" {
					js.Tags = append(js.Tags, JaegerTag{"otel.status_description", "string", m})
				}
				if sc := ss.GetScope(); sc.GetName() != "" {
					js.Tags = append(js.Tags, JaegerTag{"otel.scope.name", "string", sc.GetName()})
				}
				if sc := ss.GetScope(); sc.GetVersion() != "" {
					js.Tags = append(js.Tags, JaegerTag{"otel.scope.version", "string", sc.GetVersion()})
				}
				if ts := sp.GetTraceState(); ts != "" {
					js.Tags = append(js.Tags, JaegerTag{"w3c.tracestate", "string", ts})
				}
				for _, ev := range sp.GetEvents() {
					l := JaegerLog{Timestamp: int64(ev.GetTimeUnixNano() / 1000), Fields: []JaegerTag{{"event", "string", ev.GetName()}}}
					for _, kv := range ev.GetAttributes() {
						l.Fields = append(l.Fields, tagOf(kv.Key, kv.Value))
					}
					js.Logs = append(js.Logs, l)
				}
				out[i].Spans = append(out[i].Spans, js)
			}
		}
	}
	return out
}
