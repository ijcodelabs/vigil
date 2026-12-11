package otlp

import (
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/otlpwire"
)

// The server shows an OTLP file someone opens in Explore without storing
// it. These give it the same names the receiver would have stored, so what
// is shown matches what the same data looks like once it arrives.

// LogEntries maps log records exactly as the receiver does, with no
// emitter and nothing dropped.
func LogEntries(in *otlpwire.LogsRequest) []model.LogEntry { return convertLogs(in, "", nil) }

// Sanitize is the metric name the store would keep for an OTLP name.
func Sanitize(name string) string { return sanitize(name) }

// Labels are the labels of one data point: the resource attributes the
// receiver keeps, and the point's own attributes.
func Labels(res *resourcepb.Resource, attrs []*commonpb.KeyValue) map[string]string {
	return labelsOf(resourceOf(res), attrs)
}

// AnyString is an attribute value as text, as the receiver stores it.
func AnyString(v *commonpb.AnyValue) string { return anyString(v) }
