package agent

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// obiConfig is the config file OBI starts with (its config format v1).
//
// Settings (all optional):
//   - open_ports: which listening ports to instrument, "80,443,8000-8999";
//     default every program that listens on a port.
//   - exe_path: a glob on the program's path, "*/shop-api*"; with
//     open_ports, both must match.
//   - exclude_exe_path: a glob of programs left alone.
//
// vigil's own programs are always left out: the agent's OTLP endpoint is
// an HTTP server, and tracing it would trace OBI's own exports to it.
func obiConfig(settings map[string]string, endpoint string) ([]byte, error) {
	for k := range settings {
		switch k {
		case "open_ports", "exe_path", "exclude_exe_path":
		default:
			return nil, fmt.Errorf("module obi has no setting %q (open_ports, exe_path, exclude_exe_path)", k)
		}
	}
	ports := strings.TrimSpace(settings["open_ports"])
	if ports != "" && !portsRe.MatchString(ports) {
		return nil, fmt.Errorf("module obi: open_ports %q is not a list of ports and ranges like 80,443,8000-8999", ports)
	}
	sel := map[string]string{}
	if ports != "" {
		sel["open_ports"] = ports
	}
	if v := strings.TrimSpace(settings["exe_path"]); v != "" {
		sel["exe_path"] = v
	}
	if len(sel) == 0 {
		sel["open_ports"] = "1-65535"
	}
	exclude := []map[string]string{{"exe_path": "*vigil-agent*"}, {"exe_path": "*vigil-server*"},
		{"exe_path": "*vigil-relay*"}, {"exe_path": "*vigil-module-*"}}
	if v := strings.TrimSpace(settings["exclude_exe_path"]); v != "" {
		exclude = append(exclude, map[string]string{"exe_path": v})
	}
	return yaml.Marshal(map[string]any{
		"discovery": map[string]any{
			"instrument":         []map[string]string{sel},
			"exclude_instrument": exclude,
		},
		"otel_traces_export": map[string]any{"endpoint": endpoint},
	})
}

var portsRe = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?(,\s*\d{1,5}(-\d{1,5})?)*$`)
