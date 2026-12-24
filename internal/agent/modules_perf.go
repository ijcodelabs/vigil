package agent

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ijcodelabs/vigil/internal/module"
)

// perfParanoidPath is the kernel's setting of who may open perf events.
const perfParanoidPath = "/proc/sys/kernel/perf_event_paranoid"

// perfParanoid reads that setting; 0 where there is none to read.
func perfParanoid(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// moduleCaps is what the module runs with on this host: its catalog's
// capabilities, and CAP_SYS_ADMIN only where both the kernel wants it and
// the host's own file grants it. The upstream kernel stops at level 2,
// where CAP_PERFMON is enough; Debian adds level 3, which refuses perf
// events to everything without CAP_SYS_ADMIN.
func moduleCaps(e module.Entry, granted bool, paranoid int) []string {
	if granted && paranoid > 2 && e.PerfAdmin {
		return append(slices.Clone(e.Caps), "CAP_SYS_ADMIN") // never the catalog's own slice
	}
	return e.Caps
}

// perfHint says what to do when msg, a module's error, is perf events
// refused at that level; empty when it is not.
func perfHint(e module.Entry, granted bool, paranoid int, msg string) string {
	if granted || paranoid <= 2 || !e.PerfAdmin {
		return ""
	}
	low := strings.ToLower(msg)
	if !strings.Contains(low, "perf event") && !strings.Contains(low, "perf_event") {
		return "" // modules are refused other things too, and work without them
	}
	if !strings.Contains(low, "permission denied") && !strings.Contains(low, "not permitted") {
		return ""
	}
	return "this host has kernel.perf_event_paranoid=" + strconv.Itoa(paranoid) +
		", which can refuse perf events without CAP_SYS_ADMIN; to give the module that, add " + e.Name +
		" to modules_sys_admin in this host's agent.yaml"
}
