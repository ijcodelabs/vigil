package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/module"
)

// The test binary doubles as a native module: started by the supervisor,
// it finds the module socket in its environment and plays the gpu module.
func TestMain(m *testing.M) {
	if os.Getenv(module.SocketEnv) != "" {
		fakeGPUModule()
		return
	}
	os.Exit(m.Run())
}

func fakeGPUModule() {
	conn, err := module.Dial(context.Background(), "gpu", "test")
	if err != nil {
		os.Exit(3)
	}
	send := func() {
		conn.Samples([]model.Sample{{Name: "vigil_gpu_test", Labels: map[string]string{
			"setting": conn.Config().Settings["mark"]}, Value: 1, TS: time.Now().UnixMilli()}})
	}
	send()
	conn.Health(module.Degraded, "no GPU here")
	for range conn.Changed {
		send()
	}
}

func testModules(t *testing.T, allow ...string) (*modules, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Agent{ModuleDir: filepath.Join(dir, "modules"), SpoolDir: filepath.Join(dir, "spool"), ModulesAllow: allow}
	m := newModules(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.requireRoot = false
	return m, cfg.ModuleDir
}

// installSelf puts the test binary where the gpu module goes.
func installSelf(t *testing.T, dir string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "gpu"), 0o755)
	if err := os.WriteFile(filepath.Join(dir, "gpu", "vigil-module-gpu"), b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func waitState(t *testing.T, m *modules, name, state string) ModuleState {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.report() {
			if st.Name == name && st.State == state {
				return st
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("module %s never reached %s: %+v", name, state, m.report())
	return ModuleState{}
}

func TestModuleNotAllowedOrUnknown(t *testing.T) {
	m, _ := testModules(t)
	m.apply(context.Background(), map[string]config.Module{"gpu": {}, "nonesuch": {}}, moduleSinks{})
	defer m.stopAll()
	if st := waitState(t, m, "gpu", modNotAllowed); !strings.Contains(st.Message, "modules_allow") {
		t.Errorf("message %q", st.Message)
	}
	waitState(t, m, "nonesuch", modUnknown)
	off := false
	m.apply(context.Background(), map[string]config.Module{"gpu": {Enabled: &off}}, moduleSinks{})
	if got := m.report(); len(got) != 0 {
		t.Errorf("a module switched off is still reported: %+v", got)
	}
}

func TestModuleMissing(t *testing.T) {
	m, _ := testModules(t, "gpu")
	m.apply(context.Background(), map[string]config.Module{"gpu": {}}, moduleSinks{})
	defer m.stopAll()
	if st := waitState(t, m, "gpu", modMissing); !strings.Contains(st.Message, "vigil-module-gpu") {
		t.Errorf("message %q", st.Message)
	}
}

func TestNativeModule(t *testing.T) {
	m, dir := testModules(t, "gpu")
	installSelf(t, dir)
	var mu sync.Mutex
	var got []model.Sample
	sinks := moduleSinks{samples: func(b []model.Sample) { mu.Lock(); got = append(got, b...); mu.Unlock() }}
	m.apply(context.Background(), map[string]config.Module{"gpu": {Settings: map[string]string{"mark": "one"}}}, sinks)
	defer m.stopAll()
	st := waitState(t, m, "gpu", modDegraded)
	if st.Message != "no GPU here" || st.Version != "test" {
		t.Errorf("state %+v", st)
	}
	// New settings reach the running module without a restart.
	m.apply(context.Background(), map[string]config.Module{"gpu": {Settings: map[string]string{"mark": "two"}}}, sinks)
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		var marks []string
		for _, s := range got {
			marks = append(marks, s.Labels["setting"])
		}
		mu.Unlock()
		if strings.Join(marks, ",") == "one,two" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("samples seen: %v", marks)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := m.report()[0]; st.Restarts != 0 {
		t.Errorf("restarted %d times", st.Restarts)
	}
	// Asked for no more: stopped and no longer reported.
	m.apply(context.Background(), nil, sinks)
	if got := m.report(); len(got) != 0 {
		t.Errorf("still reported: %+v", got)
	}
}

func TestModuleHashRefused(t *testing.T) {
	// obi is a program from elsewhere: a file that is not the catalog's
	// is never started. (On other systems it is refused as Linux-only.)
	m, dir := testModules(t, "obi")
	os.MkdirAll(filepath.Join(dir, "obi"), 0o755)
	os.WriteFile(filepath.Join(dir, "obi", "obi"), []byte("#!/bin/sh\necho started\n"), 0o755)
	m.apply(context.Background(), map[string]config.Module{"obi": {}}, moduleSinks{})
	defer m.stopAll()
	e, _ := module.Lookup("obi")
	if e.Linux && !onLinux {
		waitState(t, m, "obi", modUnsupported)
		return
	}
	if st := waitState(t, m, "obi", modFailed); !strings.Contains(st.Message, "SHA-256") {
		t.Errorf("message %q", st.Message)
	}
}

func TestOBIConfig(t *testing.T) {
	b, err := obiConfig(map[string]string{"open_ports": "80,8000-8999", "exe_path": "*/shop-api*"}, "http://127.0.0.1:41234")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"open_ports: 80,8000-8999", "exe_path: '*/shop-api*'", "endpoint: http://127.0.0.1:41234", "'*vigil-agent*'"} {
		if !strings.Contains(s, want) {
			t.Errorf("config lacks %q:\n%s", want, s)
		}
	}
	if _, err := obiConfig(map[string]string{"open_ports": "80; rm -rf /"}, "x"); err == nil {
		t.Error("bad ports taken")
	}
	if _, err := obiConfig(map[string]string{"typo": "1"}, "x"); err == nil {
		t.Error("unknown setting taken")
	}
}

func TestProfilerConfig(t *testing.T) {
	b, err := profilerConfig(map[string]string{"samples_per_second": "50"}, "http://127.0.0.1:40000")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"samples_per_second: 50", "endpoint: http://127.0.0.1:40000", "Bearer ${env:VIGIL_MODULE_TOKEN}",
		"level: none", "receivers:\n                - profiling"} {
		if !strings.Contains(s, want) {
			t.Errorf("config lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "8888") {
		t.Error("the collector's metrics port is open")
	}
	for _, bad := range []map[string]string{{"samples_per_second": "0"}, {"samples_per_second": "x"}, {"other": "1"}} {
		if _, err := profilerConfig(bad, "x"); err == nil {
			t.Errorf("%v taken", bad)
		}
	}
}
