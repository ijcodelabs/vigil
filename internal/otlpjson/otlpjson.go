// Package otlpjson reads and writes OTLP's JSON encoding: the three export
// requests (logs, metrics, traces) as the OTLP/HTTP JSON form and the
// collector's file exporter write them.
//
// That encoding is protobuf's JSON mapping with two differences, which is
// why protojson alone is not enough: trace and span ids are hex strings, not
// base64, and enums are integers. Writing follows the specification
// exactly; reading also takes base64 ids (what protojson itself writes, and
// what some tools save), told apart by their length.
package otlpjson

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ijcodelabs/vigil/internal/otlpwire"
)

// idLen is the length in bytes of every field holding an id.
var idLen = map[string]int{"traceId": 16, "spanId": 8, "parentSpanId": 8}

// MarshalLogs encodes an ExportLogsServiceRequest.
func MarshalLogs(r *otlpwire.LogsRequest) ([]byte, error) {
	return marshal("resourceLogs", r.GetResourceLogs())
}

// MarshalMetrics encodes an ExportMetricsServiceRequest.
func MarshalMetrics(r *otlpwire.MetricsRequest) ([]byte, error) {
	return marshal("resourceMetrics", r.GetResourceMetrics())
}

// MarshalTraces encodes an ExportTraceServiceRequest.
func MarshalTraces(r *otlpwire.TraceRequest) ([]byte, error) {
	return marshal("resourceSpans", r.GetResourceSpans())
}

func marshal[T proto.Message](field string, items []T) ([]byte, error) {
	opts := protojson.MarshalOptions{UseEnumNumbers: true}
	list := make([]any, 0, len(items))
	for _, m := range items {
		b, err := opts.Marshal(m)
		if err != nil {
			return nil, err
		}
		v, err := decodeAny(b)
		if err != nil {
			return nil, err
		}
		if err := walkIDs(v, toHex); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	// Through encoding/json once more: protojson's spacing is deliberately
	// unstable, and a file handed to people should read the same each time.
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{field: list}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Requests is what one file held. A file is one export request, or several
// one per line as the collector's file exporter writes them, of any kind.
type Requests struct {
	Logs    otlpwire.LogsRequest
	Metrics otlpwire.MetricsRequest
	Traces  otlpwire.TraceRequest
}

// Empty says whether nothing was read.
func (r *Requests) Empty() bool {
	return len(r.Logs.ResourceLogs) == 0 && len(r.Metrics.ResourceMetrics) == 0 && len(r.Traces.ResourceSpans) == 0
}

// Unmarshal reads one or more export requests. Unknown fields are skipped,
// as the specification asks of receivers.
func Unmarshal(data []byte) (*Requests, error) {
	out := &Requests{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	n := 0
	for {
		var top map[string]json.RawMessage
		err := dec.Decode(&top)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not JSON: %w", err)
		}
		n++
		known := false
		for key, raw := range top {
			var err error
			switch key {
			case "resourceLogs", "resource_logs":
				err = into(raw, &out.Logs.ResourceLogs, func() *logspb.ResourceLogs { return &logspb.ResourceLogs{} })
			case "resourceMetrics", "resource_metrics":
				err = into(raw, &out.Metrics.ResourceMetrics, func() *metricspb.ResourceMetrics { return &metricspb.ResourceMetrics{} })
			case "resourceSpans", "resource_spans":
				err = into(raw, &out.Traces.ResourceSpans, func() *tracepb.ResourceSpans { return &tracepb.ResourceSpans{} })
			default:
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("request %d, %s: %w", n, key, err)
			}
			known = true
		}
		if !known {
			return nil, fmt.Errorf("request %d holds none of resourceLogs, resourceMetrics or resourceSpans: not an OTLP export request", n)
		}
	}
	if n == 0 {
		return nil, errors.New("the file is empty")
	}
	return out, nil
}

func into[T proto.Message](raw json.RawMessage, list *[]T, fresh func() T) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return errors.New("not a list")
	}
	opts := protojson.UnmarshalOptions{DiscardUnknown: true}
	for i, item := range items {
		v, err := decodeAny(item)
		if err != nil {
			return err
		}
		if err := walkIDs(v, toBase64); err != nil {
			return fmt.Errorf("resource %d: %w", i+1, err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		m := fresh()
		if err := opts.Unmarshal(b, m); err != nil {
			return fmt.Errorf("resource %d: %w", i+1, err)
		}
		*list = append(*list, m)
	}
	return nil
}

func decodeAny(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // int64 values written as numbers keep every digit
	var v any
	return v, dec.Decode(&v)
}

// walkIDs rewrites every id field in place. The names are only ever ids
// in OTLP (spans, links, log records, exemplars), so where they are does
// not matter.
func walkIDs(v any, fix func(key, s string) (string, error)) error {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok && idLen[k] > 0 {
				f, err := fix(k, s)
				if err != nil {
					return err
				}
				x[k] = f
				continue
			}
			if err := walkIDs(e, fix); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := walkIDs(e, fix); err != nil {
				return err
			}
		}
	}
	return nil
}

func toHex(_ string, s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// toBase64 takes an id as the specification writes it (hex) or as
// protojson does (base64); the lengths differ, so they cannot be mistaken.
func toBase64(key, s string) (string, error) {
	if s == "" {
		return s, nil
	}
	want := idLen[key]
	if len(s) == 2*want {
		if b, err := hex.DecodeString(s); err == nil {
			return base64.StdEncoding.EncodeToString(b), nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == want {
		return s, nil
	}
	return "", fmt.Errorf("%s %q is not %d hex digits", key, s, 2*want)
}
