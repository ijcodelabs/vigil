package otlpjson

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/ijcodelabs/vigil/internal/otlp"
	"github.com/ijcodelabs/vigil/internal/otlpwire"
)

// What vigil keeps, turned back into OTLP, and OTLP turned into what
// Explore shows. The stores keep less than OTLP carries (every log field
// is text, a metric is a series of numbers), so the way back is a
// reasonable reading of what is stored, not the request that came in.

// resourceNames undoes the receiver's renaming of the resource attributes
// it keeps as stream labels. agent is vigil's own: the agent the line came
// through, which is not necessarily the host that wrote it.
var resourceNames = map[string]string{
	"service":                "service.name",
	"service_namespace":      "service.namespace",
	"service_instance":       "service.instance.id",
	"deployment_environment": "deployment.environment.name",
	"agent":                  "vigil.agent",
}

// logOwn are a stored line's fields that become parts of the log record
// rather than attributes.
var logOwn = map[string]bool{"_msg": true, "_time": true, "_stream": true, "_stream_id": true,
	"level": true, "trace_id": true, "span_id": true, "logger": true}

var streamPairRe = regexp.MustCompile(`([A-Za-z0-9_.:\-/]+)="((?:[^"\\]|\\.)*)"`)

// parseStream reads the log store's _stream, {agent="a",source="journald"}.
func parseStream(s string) map[string]string {
	out := map[string]string{}
	for _, m := range streamPairRe.FindAllStringSubmatch(s, -1) {
		v, err := strconv.Unquote(`"` + m[2] + `"`)
		if err != nil {
			v = m[2]
		}
		out[m[1]] = v
	}
	return out
}

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

// severityOf gives the OTLP severity number of a level name, the start of
// its range (INFO is 9 to 12).
func severityOf(level string) logspb.SeverityNumber {
	switch strings.ToLower(level) {
	case "trace":
		return logspb.SeverityNumber_SEVERITY_NUMBER_TRACE
	case "debug":
		return logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG
	case "info", "information", "notice":
		return logspb.SeverityNumber_SEVERITY_NUMBER_INFO
	case "warn", "warning":
		return logspb.SeverityNumber_SEVERITY_NUMBER_WARN
	case "error", "err":
		return logspb.SeverityNumber_SEVERITY_NUMBER_ERROR
	case "fatal", "crit", "critical", "alert", "emerg", "emergency", "panic":
		return logspb.SeverityNumber_SEVERITY_NUMBER_FATAL
	}
	return logspb.SeverityNumber_SEVERITY_NUMBER_UNSPECIFIED
}

func hexID(s string, n int) []byte {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != n {
		return nil
	}
	return b
}

// FromLogRows turns stored log lines (as the log store answers them) into
// one export request: a resource per stream, a scope per logger.
func FromLogRows(rows []map[string]string) *otlpwire.LogsRequest {
	out := &otlpwire.LogsRequest{}
	resources := map[string]*logspb.ResourceLogs{}
	scopes := map[string]*logspb.ScopeLogs{}
	for _, row := range rows {
		stream := parseStream(row["_stream"])
		if len(stream) == 0 && row["agent"] != "" {
			stream["agent"] = row["agent"]
		}
		key := row["_stream"]
		if key == "" {
			key = "agent=" + row["agent"]
		}
		rl := resources[key]
		if rl == nil {
			rl = &logspb.ResourceLogs{Resource: &resourcepb.Resource{}}
			names := make([]string, 0, len(stream))
			for k := range stream {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				name := k
				if n, ok := resourceNames[k]; ok {
					name = n
				}
				rl.Resource.Attributes = append(rl.Resource.Attributes, str(name, stream[k]))
			}
			resources[key] = rl
			out.ResourceLogs = append(out.ResourceLogs, rl)
		}
		sk := key + "\x00" + row["logger"]
		sl := scopes[sk]
		if sl == nil {
			sl = &logspb.ScopeLogs{}
			if row["logger"] != "" {
				sl.Scope = &commonpb.InstrumentationScope{Name: row["logger"]}
			}
			scopes[sk] = sl
			rl.ScopeLogs = append(rl.ScopeLogs, sl)
		}
		rec := &logspb.LogRecord{
			Body:           &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: row["_msg"]}},
			SeverityText:   row["level"],
			SeverityNumber: severityOf(row["level"]),
			TraceId:        hexID(row["trace_id"], 16),
			SpanId:         hexID(row["span_id"], 8),
		}
		if t, err := time.Parse(time.RFC3339Nano, row["_time"]); err == nil {
			rec.TimeUnixNano = uint64(t.UnixNano())
		}
		names := make([]string, 0, len(row))
		for k := range row {
			if !logOwn[k] && stream[k] == "" {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		for _, k := range names {
			name := k
			// The receiver kept an attribute named like a stream label as attr_<name>.
			if rest, ok := strings.CutPrefix(k, "attr_"); ok && stream[rest] != "" {
				name = rest
			}
			rec.Attributes = append(rec.Attributes, str(name, row[k]))
		}
		sl.LogRecords = append(sl.LogRecords, rec)
	}
	return out
}

// Point is one sample of a series.
type Point struct {
	T time.Time
	V float64
}

// Series is a metric query's series: its labels, __name__ among them.
type Series struct {
	Labels map[string]string
	Points []Point
}

// FromSeries turns a query's result into gauges, one metric per name.
// A query's result is a set of numbers over time whatever the metric was
// at the source, and a gauge is the type that says exactly that. The query
// itself is kept as each metric's description.
func FromSeries(series []Series, query string) *otlpwire.MetricsRequest {
	sm := &metricspb.ScopeMetrics{Scope: &commonpb.InstrumentationScope{Name: "vigil"}}
	byName := map[string]*metricspb.Metric{}
	for _, s := range series {
		name := s.Labels["__name__"]
		if name == "" {
			name = "query_result"
		}
		m := byName[name]
		if m == nil {
			m = &metricspb.Metric{Name: name, Description: query, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{}}}
			byName[name] = m
			sm.Metrics = append(sm.Metrics, m)
		}
		keys := make([]string, 0, len(s.Labels))
		for k := range s.Labels {
			if k != "__name__" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var attrs []*commonpb.KeyValue
		for _, k := range keys {
			attrs = append(attrs, str(k, s.Labels[k]))
		}
		g := m.GetGauge()
		for _, p := range s.Points {
			g.DataPoints = append(g.DataPoints, &metricspb.NumberDataPoint{Attributes: attrs,
				TimeUnixNano: uint64(p.T.UnixNano()), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: p.V}})
		}
	}
	return &otlpwire.MetricsRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: &resourcepb.Resource{}, ScopeMetrics: []*metricspb.ScopeMetrics{sm}}}}
}

// SeriesOf reads the metrics of a request as series under the names the
// metric store would give them: numbers as they are, histograms and
// summaries as their _count and _sum. Points with no time are left out.
func SeriesOf(in *otlpwire.MetricsRequest) []Series {
	var out []Series
	index := map[string]int{}
	add := func(name string, labels map[string]string, ts uint64, v float64) {
		if ts == 0 || math.IsNaN(v) {
			return
		}
		l := make(map[string]string, len(labels)+1)
		for k, v := range labels {
			l[k] = v
		}
		l["__name__"] = name
		b, _ := json.Marshal(l) // map keys are sorted: one key per label set
		i, ok := index[string(b)]
		if !ok {
			i = len(out)
			index[string(b)] = i
			out = append(out, Series{Labels: l})
		}
		out[i].Points = append(out[i].Points, Point{T: time.Unix(0, int64(ts)).UTC(), V: v})
	}
	num := func(p *metricspb.NumberDataPoint) float64 {
		if x, ok := p.GetValue().(*metricspb.NumberDataPoint_AsInt); ok {
			return float64(x.AsInt)
		}
		return p.GetAsDouble()
	}
	for _, rm := range in.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				name := otlp.Sanitize(m.GetName())
				labels := func(attrs []*commonpb.KeyValue) map[string]string { return otlp.Labels(rm.GetResource(), attrs) }
				switch d := m.GetData().(type) {
				case *metricspb.Metric_Gauge:
					for _, p := range d.Gauge.GetDataPoints() {
						add(name, labels(p.GetAttributes()), p.GetTimeUnixNano(), num(p))
					}
				case *metricspb.Metric_Sum:
					for _, p := range d.Sum.GetDataPoints() {
						add(name, labels(p.GetAttributes()), p.GetTimeUnixNano(), num(p))
					}
				case *metricspb.Metric_Histogram:
					for _, p := range d.Histogram.GetDataPoints() {
						add(name+"_count", labels(p.GetAttributes()), p.GetTimeUnixNano(), float64(p.GetCount()))
						add(name+"_sum", labels(p.GetAttributes()), p.GetTimeUnixNano(), p.GetSum())
					}
				case *metricspb.Metric_ExponentialHistogram:
					for _, p := range d.ExponentialHistogram.GetDataPoints() {
						add(name+"_count", labels(p.GetAttributes()), p.GetTimeUnixNano(), float64(p.GetCount()))
						add(name+"_sum", labels(p.GetAttributes()), p.GetTimeUnixNano(), p.GetSum())
					}
				case *metricspb.Metric_Summary:
					for _, p := range d.Summary.GetDataPoints() {
						add(name+"_count", labels(p.GetAttributes()), p.GetTimeUnixNano(), float64(p.GetCount()))
						add(name+"_sum", labels(p.GetAttributes()), p.GetTimeUnixNano(), p.GetSum())
					}
				}
			}
		}
	}
	for i := range out {
		sort.Slice(out[i].Points, func(a, b int) bool { return out[i].Points[a].T.Before(out[i].Points[b].T) })
	}
	return out
}
