package agent

import (
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"
)

// profilerConfig is the collector config the eBPF profiler starts with:
// its receiver, and OTLP over HTTP to the module's private endpoint. The
// collector's own metrics endpoint is off (it would listen on :8888).
//
// Settings (optional):
//   - samples_per_second: how often each CPU is sampled, 1 to 100;
//     default 19 (an odd rate, so as not to beat with timers).
func profilerConfig(settings map[string]string, endpoint string) ([]byte, error) {
	rate := 19
	for k, v := range settings {
		switch k {
		case "samples_per_second":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 100 {
				return nil, fmt.Errorf("module profiler: samples_per_second is 1 to 100, not %q", v)
			}
			rate = n
		default:
			return nil, fmt.Errorf("module profiler has no setting %q (samples_per_second)", k)
		}
	}
	return yaml.Marshal(map[string]any{
		"receivers": map[string]any{"profiling": map[string]any{"samples_per_second": rate}},
		"exporters": map[string]any{"otlp_http": map[string]any{
			"endpoint":    endpoint,
			"compression": "gzip",
			"headers":     map[string]string{"Authorization": "Bearer ${env:VIGIL_MODULE_TOKEN}"},
		}},
		"service": map[string]any{
			"telemetry": map[string]any{
				"metrics": map[string]any{"level": "none"},
				"logs":    map[string]any{"level": "warn"},
			},
			"pipelines": map[string]any{"profiles": map[string]any{
				"receivers": []string{"profiling"}, "exporters": []string{"otlp_http"},
			}},
		},
	})
}
