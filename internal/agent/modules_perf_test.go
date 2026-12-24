package agent

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/module"
)

func TestModuleCaps(t *testing.T) {
	prof, _ := module.Lookup("profiler")
	gpu, _ := module.Lookup("gpu")
	obi, _ := module.Lookup("obi")
	for _, c := range []struct {
		name     string
		e        module.Entry
		granted  bool
		paranoid int
		admin    bool
	}{
		{"not granted", prof, false, 3, false},
		{"granted, kernel does not ask", prof, true, 2, false},
		{"granted and needed", prof, true, 3, true},
		{"obi too", obi, true, 3, true},
		{"no perf events", gpu, true, 3, false},
	} {
		if got := slices.Contains(moduleCaps(c.e, c.granted, c.paranoid), "CAP_SYS_ADMIN"); got != c.admin {
			t.Errorf("%s: CAP_SYS_ADMIN %v, want %v", c.name, got, c.admin)
		}
	}
	// The catalog itself must stay as it was, for every later start.
	if again, _ := module.Lookup("profiler"); slices.Contains(again.Caps, "CAP_SYS_ADMIN") {
		t.Error("the catalog's entry was changed")
	}
}

func TestPerfHint(t *testing.T) {
	prof, _ := module.Lookup("profiler")
	const refused = "exit status 1: perf_event_open: permission denied"
	if h := perfHint(prof, false, 3, refused); !strings.Contains(h, "modules_sys_admin") {
		t.Errorf("no hint: %q", h)
	}
	for name, h := range map[string]string{
		"granted already": perfHint(prof, true, 3, refused),
		"level 2":         perfHint(prof, false, 2, refused),
		"another error":   perfHint(prof, false, 3, "exit status 1: bad config"),
		"another refusal": perfHint(prof, false, 3, "mkdir /sys/fs/bpf/otel: permission denied"),
	} {
		if h != "" {
			t.Errorf("%s: hint %q", name, h)
		}
	}
}

func TestPerfParanoid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "level")
	if got := perfParanoid(p); got != 0 {
		t.Errorf("no file: %d", got)
	}
	for text, want := range map[string]int{"3\n": 3, "-1\n": -1} {
		os.WriteFile(p, []byte(text), 0o600)
		if got := perfParanoid(p); got != want {
			t.Errorf("%q: %d", text, got)
		}
	}
}

func TestModulesSysAdminNames(t *testing.T) {
	m := newModules(&config.Agent{SpoolDir: t.TempDir(), ModulesSysAdmin: []string{" profiler ", "gpu", "nonesuch"}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if len(m.sysAdmin) != 1 || !m.sysAdmin["profiler"] {
		t.Errorf("granted: %v", m.sysAdmin)
	}
	if m.allow["profiler"] {
		t.Error("modules_sys_admin must not allow a module to start")
	}
}
