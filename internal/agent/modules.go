package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/module"
	"github.com/ijcodelabs/vigil/internal/otlp"
	"github.com/ijcodelabs/vigil/internal/profiles"
	"github.com/ijcodelabs/vigil/internal/promwire"
)

// Module states, as reported to the server and shown on the Fleet page.
const (
	modNotAllowed  = "not_allowed" // a profile asks, the host's file does not allow it
	modUnknown     = "unknown"     // not in this agent's catalog
	modUnsupported = "unsupported" // not on this operating system or architecture
	modMissing     = "missing"     // allowed, not installed
	modStarting    = "starting"
	modRunning     = "running" // started; an OTLP module says nothing more
	modHealthy     = "healthy"
	modDegraded    = "degraded"
	modFailed      = "failed"
)

// ModuleState is what the agent says about one module.
type ModuleState struct {
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Message  string    `json:"message,omitempty"`
	Version  string    `json:"version,omitempty"`
	Restarts int       `json:"restarts,omitempty"`
	Since    time.Time `json:"since"`
}

// moduleSinks is where what modules send goes. It changes with every
// collection config (labels, redaction), so modules read it each time.
type moduleSinks struct {
	samples func([]model.Sample) // labelled and limited by the caller
	spans   func([]byte) error   // nil: traces off
	traces  otlp.TraceOptions
	redact  func(string) string
	// profiles queues folded stack rows for the server.
	profiles func([]model.LogEntry) error
}

// modules supervises the module programs a config asks for. It lives as
// long as the agent: a new collection config changes only the modules
// whose settings changed.
type modules struct {
	dir         string
	runDir      string
	allow       map[string]bool
	sysAdmin    map[string]bool // granted CAP_SYS_ADMIN by the host, see moduleCaps
	log         *slog.Logger
	requireRoot bool

	mu      sync.Mutex
	sinks   moduleSinks
	running map[string]*modRun
	states  map[string]*ModuleState
}

type modRun struct {
	want   config.Module
	cancel context.CancelFunc
	done   chan struct{}
	// config reaches a native module that is connected.
	config chan module.Config
}

func newModules(cfg *config.Agent, log *slog.Logger) *modules {
	root := os.Geteuid() == 0
	// A module's working directory must be reachable by its user; the
	// spool directory is the agent's alone. As root the agent uses /run,
	// which is emptied at boot.
	runDir := filepath.Join(cfg.SpoolDir, "modules")
	if root && runtime.GOOS == "linux" {
		runDir = "/run/vigil/modules"
	}
	m := &modules{dir: cfg.ModuleDir, runDir: runDir, allow: map[string]bool{}, sysAdmin: map[string]bool{},
		log: log, requireRoot: root, running: map[string]*modRun{}, states: map[string]*ModuleState{}}
	for _, n := range cfg.ModulesAllow {
		m.allow[strings.TrimSpace(n)] = true
	}
	for _, n := range cfg.ModulesSysAdmin {
		n = strings.TrimSpace(n)
		if e, ok := module.Lookup(n); !ok || !e.PerfAdmin {
			log.Warn("modules_sys_admin names a module that has no use for it: ignored", "module", n)
			continue
		}
		m.sysAdmin[n] = true
	}
	return m
}

func (m *modules) setState(name, state, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.states[name]
	if st == nil {
		st = &ModuleState{Name: name}
		m.states[name] = st
	}
	if st.State != state || st.Message != msg {
		st.State, st.Message, st.Since = state, msg, time.Now()
	}
}

// report lists the modules the config asks for, for the config poll.
func (m *modules) report() []ModuleState {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModuleState, 0, len(m.states))
	for _, st := range m.states {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// metrics: vigil_module_up and restarts, for the agent's own source.
func (m *modules) metrics(add func(string, float64, ...string)) {
	for _, st := range m.report() {
		up := 0.0
		switch st.State {
		case modRunning, modHealthy, modDegraded:
			up = 1
		}
		// The state is not a label: a series per state would linger
		// after every change. It is on the Fleet page.
		add("vigil_module_up", up, "module", st.Name)
		add("vigil_module_restarts_total", float64(st.Restarts), "module", st.Name)
	}
}

// apply starts, restarts and stops modules to match a collection config.
func (m *modules) apply(ctx context.Context, want map[string]config.Module, sinks moduleSinks) {
	m.mu.Lock()
	m.sinks = sinks
	m.mu.Unlock()
	asked := map[string]config.Module{}
	for name, mod := range want {
		if !config.Off(mod.Enabled) {
			asked[name] = mod
		}
	}
	// Stopped: no longer asked for, or asked for with other settings.
	m.mu.Lock()
	var stop []*modRun
	for name, r := range m.running {
		next, ok := asked[name]
		if ok && maps.Equal(next.Settings, r.want.Settings) {
			continue
		}
		e, _ := module.Lookup(name)
		if ok && e.Kind == module.Native {
			// A native module takes new settings while it runs.
			r.want = next
			select {
			case r.config <- module.Config{Settings: next.Settings}:
			default:
			}
			continue
		}
		stop = append(stop, r)
		delete(m.running, name)
		if !ok {
			delete(m.states, name)
		}
	}
	for name := range m.states {
		if _, ok := asked[name]; !ok && m.running[name] == nil {
			delete(m.states, name)
		}
	}
	m.mu.Unlock()
	for _, r := range stop {
		r.cancel()
		<-r.done
	}
	for name, mod := range asked {
		m.mu.Lock()
		_, already := m.running[name]
		m.mu.Unlock()
		if already {
			continue
		}
		e, ok := module.Lookup(name)
		switch {
		case !ok:
			m.setState(name, modUnknown, "this agent's catalog has no module "+name+" (known: "+strings.Join(module.Names(), ", ")+")")
			continue
		case !m.allow[name]:
			m.setState(name, modNotAllowed, "add it to modules_allow in this host's agent.yaml to let it start")
			continue
		case e.Linux && runtime.GOOS != "linux":
			m.setState(name, modUnsupported, "runs on Linux only")
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		r := &modRun{want: mod, cancel: cancel, done: make(chan struct{}), config: make(chan module.Config, 1)}
		m.mu.Lock()
		m.running[name] = r
		m.mu.Unlock()
		go func() {
			defer close(r.done)
			m.supervise(rctx, e, r)
		}()
	}
}

// stopAll stops every module, when the agent stops.
func (m *modules) stopAll() {
	m.mu.Lock()
	runs := slices.Collect(maps.Values(m.running))
	m.running = map[string]*modRun{}
	m.mu.Unlock()
	for _, r := range runs {
		r.cancel()
		<-r.done
	}
}

// supervise runs one module until ctx ends, starting it again after it
// exits, waiting longer each time it fails quickly.
func (m *modules) supervise(ctx context.Context, e module.Entry, r *modRun) {
	backoff := 5 * time.Second
	for first := true; ; first = false {
		if !first {
			m.mu.Lock()
			if st := m.states[e.Name]; st != nil {
				st.Restarts++
			}
			m.mu.Unlock()
		}
		if err := module.Check(m.dir, e, m.requireRoot); err != nil {
			if errors.Is(err, module.ErrMissing) {
				hint := "install it with: vigil-agent module install " + e.Name
				if len(e.Downloads) == 0 {
					hint = "copy " + e.Binary + " from the release into " + filepath.Join(m.dir, e.Name)
				}
				m.setState(e.Name, modMissing, module.Path(m.dir, e)+" not found; "+hint)
			} else {
				m.setState(e.Name, modFailed, err.Error())
			}
		} else {
			m.setState(e.Name, modStarting, "")
			started := time.Now()
			err := m.run(ctx, e, r)
			if ctx.Err() != nil {
				return
			}
			msg := "exited"
			if err != nil {
				msg = err.Error()
			}
			// First, so that it is not lost behind a long error.
			if hint := perfHint(e, m.sysAdmin[e.Name], perfParanoid(perfParanoidPath), msg); hint != "" {
				msg = hint + " (" + msg + ")"
			}
			m.setState(e.Name, modFailed, msg)
			m.log.Warn("module stopped", "module", e.Name, "err", msg)
			if time.Since(started) > 10*time.Minute {
				backoff = 5 * time.Second // it ran a good while: not a crash loop
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, 5*time.Minute)
	}
}

// run starts the module once and returns when it exits.
func (m *modules) run(ctx context.Context, e module.Entry, r *modRun) error {
	dir := filepath.Join(m.runDir, e.Name)
	os.RemoveAll(dir) // what a previous run left: a socket, a token
	// The parent lets a module's user through to its own directory and
	// no further: 0711 lists nothing.
	if err := os.MkdirAll(m.runDir, 0o711); err != nil {
		return err
	}
	if err := os.Chmod(m.runDir, 0o711); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	user, err := moduleUser(m.requireRoot)
	if err != nil {
		return err
	}
	if err := user.own(dir); err != nil {
		return err
	}
	cmd := exec.Command(module.Path(m.dir, e))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + dir}
	if v := os.Getenv("HOST_PROC"); v != "" {
		cmd.Env = append(cmd.Env, "HOST_PROC="+v)
	}
	if v := os.Getenv("HOST_SYS"); v != "" {
		cmd.Env = append(cmd.Env, "HOST_SYS="+v)
	}
	caps := moduleCaps(e, m.sysAdmin[e.Name], perfParanoid(perfParanoidPath))
	if len(caps) > len(e.Caps) {
		m.log.Info("module gets CAP_SYS_ADMIN: modules_sys_admin grants it and perf_event_paranoid is above 2", "module", e.Name)
	}
	if err := user.apply(cmd, caps); err != nil {
		return err
	}
	var wait func() error
	switch e.Kind {
	case module.Native:
		wait, err = m.startNative(ctx, e, r, cmd, dir, user)
	case module.OTLP:
		wait, err = m.startOTLP(ctx, e, r, cmd, dir)
	default:
		err = fmt.Errorf("module kind %q", e.Kind)
	}
	if err != nil {
		return err
	}
	return wait()
}

// startProcess starts cmd with its output in the agent's log, and returns
// a wait that also stops it when ctx ends: a polite signal, then a kill.
func (m *modules) startProcess(ctx context.Context, e module.Entry, cmd *exec.Cmd) (func() error, error) {
	out, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = cmd.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", e.Name, err)
	}
	last := make(chan string, 1)
	go func() {
		var tail []string
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 64<<10)
		for sc.Scan() {
			line := sc.Text()
			m.log.Debug("module output", "module", e.Name, "line", line)
			m.checkOutput(e, line)
			if tail = append(tail, line); len(tail) > 20 {
				tail = tail[1:]
			}
		}
		// The reason a program stopped is usually its last error line,
		// not its last line (a shutdown message, a warning).
		why := ""
		for _, l := range tail {
			if strings.Contains(strings.ToLower(l), "error") {
				why = l
			}
		}
		if why == "" && len(tail) > 0 {
			why = tail[len(tail)-1]
		}
		last <- why
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return func() error {
		var err error
		select {
		case err = <-exited:
		case <-ctx.Done():
			stopProcess(cmd)
			select {
			case err = <-exited:
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				err = <-exited
			}
		}
		tail := <-last
		if err != nil && tail != "" {
			return fmt.Errorf("%w: %s", err, tail)
		}
		return err
	}, nil
}

// checkOutput looks for the one error that leaves a module running and
// blind: OBI goes on without its probes when perf events are refused.
func (m *modules) checkOutput(e module.Entry, line string) {
	hint := perfHint(e, m.sysAdmin[e.Name], perfParanoid(perfParanoidPath), line)
	if hint == "" {
		return
	}
	m.mu.Lock()
	st := m.states[e.Name]
	known := st != nil && st.State == modDegraded && st.Message == hint
	m.mu.Unlock()
	if known {
		return // it repeats the error every few seconds
	}
	m.setState(e.Name, modDegraded, hint)
	m.log.Warn("module cannot see anything", "module", e.Name, "err", hint)
}

// startNative: the agent listens on a socket only the module's user can
// reach, starts the module, and takes what it sends until it exits.
func (m *modules) startNative(ctx context.Context, e module.Entry, r *modRun, cmd *exec.Cmd, dir string, user moduleUserInfo) (func() error, error) {
	sock := filepath.Join(dir, "agent.sock")
	cleanup := func() {}
	if len(sock) > 100 {
		// A Unix socket's path has a short limit (104 bytes on macOS).
		short, err := os.MkdirTemp("", "vigil-mod-")
		if err != nil {
			return nil, err
		}
		if err := user.own(short); err != nil {
			return nil, err
		}
		sock = filepath.Join(short, "agent.sock")
		cleanup = func() { os.RemoveAll(short) }
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := user.own(sock); err != nil {
		ln.Close()
		return nil, err
	}
	cmd.Env = append(cmd.Env, module.SocketEnv+"="+sock)
	wait, err := m.startProcess(ctx, e, cmd)
	if err != nil {
		ln.Close()
		cleanup()
		return nil, err
	}
	conns := make(chan net.Conn, 1)
	go func() {
		defer ln.Close()
		c, err := ln.Accept()
		if err == nil {
			conns <- c
		}
		close(conns)
	}()
	connErr := make(chan error, 1)
	go func() {
		var c net.Conn
		select {
		case c = <-conns:
		case <-time.After(30 * time.Second):
			ln.Close()
		case <-ctx.Done():
			ln.Close()
		}
		if c == nil {
			connErr <- errors.New("the module did not connect")
			stopProcess(cmd)
			return
		}
		defer c.Close()
		go func() { <-ctx.Done(); c.Close() }()
		connErr <- m.serveNative(e, r, c)
		stopProcess(cmd)
	}()
	return func() error {
		defer cleanup()
		err := wait()
		if cerr := <-connErr; cerr != nil && err == nil && ctx.Err() == nil {
			err = cerr
		}
		return err
	}, nil
}

func (m *modules) serveNative(e module.Entry, r *modRun, c net.Conn) error {
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	typ, body, err := module.ReadFrame(c)
	if err != nil {
		return fmt.Errorf("no hello: %w", err)
	}
	var hello module.Hello
	if typ != module.FrameHello || json.Unmarshal(body, &hello) != nil {
		return errors.New("the module's first frame was not a hello")
	}
	if hello.Protocol != module.Protocol || hello.Name != e.Name {
		return fmt.Errorf("the module says it is %q, protocol %d; expected %q, protocol %d", hello.Name, hello.Protocol, e.Name, module.Protocol)
	}
	c.SetReadDeadline(time.Time{})
	m.mu.Lock()
	if st := m.states[e.Name]; st != nil {
		st.Version = hello.Version
	}
	settings := r.want.Settings
	m.mu.Unlock()
	var wmu sync.Mutex
	send := func(cfg module.Config) error {
		b, _ := json.Marshal(cfg)
		wmu.Lock()
		defer wmu.Unlock()
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return module.WriteFrame(c, module.FrameConfig, b)
	}
	if err := send(module.Config{Settings: settings}); err != nil {
		return err
	}
	m.setState(e.Name, modHealthy, "")
	stopCfg := make(chan struct{})
	defer close(stopCfg)
	go func() {
		for {
			select {
			case cfg := <-r.config:
				send(cfg)
			case <-stopCfg:
				return
			}
		}
	}()
	metrics := slices.Contains(e.Signals, "metrics")
	for {
		typ, body, err := module.ReadFrame(c)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		switch typ {
		case module.FrameSamples:
			if !metrics {
				continue
			}
			batch, err := promwire.Decode(body)
			if err != nil {
				m.log.Warn("module sent samples that do not decode", "module", e.Name, "err", err)
				continue
			}
			m.mu.Lock()
			emit := m.sinks.samples
			m.mu.Unlock()
			if emit != nil {
				emit(batch)
			}
		case module.FrameHealth:
			var h module.Health
			if json.Unmarshal(body, &h) == nil {
				state := modHealthy
				if h.State != module.Healthy {
					state = modDegraded
				}
				m.setState(e.Name, state, h.Message)
			}
		}
	}
}

// startOTLP: a private OTLP endpoint on loopback with a token only this
// module gets; what arrives passes the agent's receiver (counting,
// sampling, redaction, limits) and is stamped emitter=<module>.
func (m *modules) startOTLP(ctx context.Context, e module.Entry, r *modRun, cmd *exec.Cmd, dir string) (func() error, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tok := make([]byte, 24)
	rand.Read(tok)
	token := hex.EncodeToString(tok)
	// The token file is the agent's (root, 0600); only the module's
	// environment carries the token to it.
	tokens := filepath.Join(m.runDir, e.Name+".tokens")
	if err := os.WriteFile(tokens, []byte(e.Name+" "+token+"\n"), 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	m.mu.Lock()
	s := m.sinks
	m.mu.Unlock()
	rcv := &otlp.Receiver{Listener: ln, TokensFile: tokens, Log: m.log.With("module", e.Name),
		Metrics: func(batch []model.Sample) {
			m.mu.Lock()
			emit := m.sinks.samples
			m.mu.Unlock()
			if emit != nil {
				emit(batch)
			}
		},
		Logs:   func([]model.LogEntry) error { return nil }, // modules here send traces only
		Redact: s.redact, Traces: s.traces}
	if slices.Contains(e.Signals, "traces") && s.spans != nil {
		rcv.Spans = func(payload []byte) error {
			m.mu.Lock()
			spans := m.sinks.spans
			m.mu.Unlock()
			if spans == nil {
				return nil
			}
			return spans(payload)
		}
	}
	rctx, stopRcv := context.WithCancel(ctx)
	rcvDone := make(chan struct{})
	var folded sync.WaitGroup
	if slices.Contains(e.Signals, "profiles") {
		// The profiler reports every few seconds; its stacks are added up
		// and written once a minute, a row per distinct stack.
		folder := &profiles.Folder{}
		rcv.Profiles = func(batch []profiles.Sample) error { folder.Add(batch); return nil }
		folded.Add(1)
		go func() {
			defer folded.Done()
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			flush := func(now time.Time) {
				rows, dropped := folder.Flush(now)
				if dropped > 0 {
					m.log.Warn("profile stacks past the limit left out", "module", e.Name, "samples", dropped)
				}
				m.mu.Lock()
				queue := m.sinks.profiles
				m.mu.Unlock()
				if len(rows) > 0 && queue != nil {
					if err := queue(rows); err != nil {
						m.log.Error("profile rows lost", "module", e.Name, "rows", len(rows), "err", err)
					}
				}
			}
			for {
				select {
				case now := <-t.C:
					flush(now)
				case <-rctx.Done():
					flush(time.Now()) // what the window has so far
					return
				}
			}
		}()
	}
	go func() {
		defer close(rcvDone)
		if err := rcv.Run(rctx); err != nil {
			m.log.Error("module OTLP endpoint stopped", "module", e.Name, "err", err)
		}
	}()
	endpoint := "http://" + ln.Addr().String()
	if err := otlpModuleSetup(e, r.want.Settings, cmd, dir, endpoint, token); err != nil {
		stopRcv()
		<-rcvDone
		folded.Wait()
		return nil, err
	}
	// Before the start: the module's own output may say otherwise at once.
	m.setState(e.Name, modRunning, "")
	wait, err := m.startProcess(ctx, e, cmd)
	if err != nil {
		stopRcv()
		<-rcvDone
		folded.Wait()
		return nil, err
	}
	return func() error {
		err := wait()
		stopRcv()
		<-rcvDone
		folded.Wait()
		os.Remove(tokens)
		return err
	}, nil
}

// otlpModuleSetup writes what an OTLP module needs to start: its config
// file, environment and arguments.
func otlpModuleSetup(e module.Entry, settings map[string]string, cmd *exec.Cmd, dir, endpoint, token string) error {
	switch e.Name {
	case "obi":
		cfg, err := obiConfig(settings, endpoint)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, "obi.yaml")
		if err := os.WriteFile(path, cfg, 0o644); err != nil {
			return err
		}
		cmd.Args = append(cmd.Args, "--config="+path)
		cmd.Env = append(cmd.Env,
			"OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer "+token,
			"OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
			"XDG_CACHE_HOME="+filepath.Join(dir, "cache"))
		return nil
	case "profiler":
		cfg, err := profilerConfig(settings, endpoint)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, "profiler.yaml")
		if err := os.WriteFile(path, cfg, 0o644); err != nil {
			return err
		}
		cmd.Args = append(cmd.Args, "--feature-gates=+service.profilesSupport", "--config="+path)
		// The token reaches the config through the environment, so the
		// file holds none.
		cmd.Env = append(cmd.Env, "VIGIL_MODULE_TOKEN="+token)
		return nil
	}
	return fmt.Errorf("no setup for OTLP module %q", e.Name)
}

var (
	errNoModuleUser = errors.New("no user to run modules as: create a vigil-module user (or the host's nobody)")
	errNotRoot      = errors.New("this module needs Linux capabilities, which only an agent running as root can give")
)
