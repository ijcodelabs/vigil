package module

import (
	"runtime"
	"sort"
)

// Kinds of module.
const (
	// Native modules are vigil programs speaking this package's protocol.
	Native = "native"
	// OTLP modules are OpenTelemetry programs: the agent gives each a
	// private OTLP endpoint of its own, and what they send passes the
	// agent's receiver like any other telemetry.
	OTLP = "otlp"
)

// Entry is a module the agent knows. The catalog is compiled into the
// agent: a module is only what its signed release names, with the
// privileges and, for a program from elsewhere, the exact files it names.
type Entry struct {
	Name  string
	Title string
	Kind  string
	// Binary is the executable's file name in the module's directory.
	Binary string
	// Caps are the Linux capabilities the module runs with (ambient, as
	// an unprivileged user); nothing more.
	Caps []string
	// PerfAdmin: where the kernel refuses perf events without
	// CAP_SYS_ADMIN (Debian's perf_event_paranoid level 3), the module
	// cannot work until the host's own file grants it that too.
	PerfAdmin bool
	// Signals the module may send: metrics, traces.
	Signals []string
	// Version, Source and Downloads describe a program from elsewhere:
	// where `vigil-agent module install` fetches it and the SHA-256 the
	// archive and the binary in it must have, per GOARCH. Empty for vigil's
	// own modules, which ship with the agent.
	Version   string
	Source    string
	Downloads map[string]Download
	// Linux is true for modules that run only on Linux.
	Linux bool
}

type Download struct {
	URL           string
	ArchiveSHA256 string
	// Member is the binary's path in the archive, BinarySHA256 its hash,
	// checked again before every start.
	Member       string
	BinarySHA256 string
}

// ForArch returns the download for this machine, if the module has one.
func (e Entry) ForArch() (Download, bool) {
	d, ok := e.Downloads[runtime.GOARCH]
	return d, ok
}

var catalog = map[string]Entry{
	"gpu": {
		Name: "gpu", Title: "GPU collector", Kind: Native, Binary: "vigil-module-gpu",
		Signals: []string{"metrics"},
	},
	// OpenTelemetry eBPF Instrumentation: requests captured in the kernel
	// (HTTP/S, HTTP/2, gRPC, SQL, Redis, Kafka and more) as spans, with no
	// change to the applications. Apache-2.0. Context propagation is off
	// for now, so it needs neither CAP_NET_ADMIN nor (but see PerfAdmin)
	// CAP_SYS_ADMIN.
	// The hashes are the release's SHA256SUMS (v1.0.0, 2026-10-30) and of
	// the `obi` binary inside each archive.
	"obi": {
		Name: "obi", Title: "Traces without code changes (OpenTelemetry eBPF Instrumentation)", Kind: OTLP, Binary: "obi",
		Caps: []string{"CAP_BPF", "CAP_PERFMON", "CAP_DAC_READ_SEARCH", "CAP_SYS_PTRACE",
			"CAP_CHECKPOINT_RESTORE", "CAP_NET_RAW", "CAP_SYS_RESOURCE"},
		PerfAdmin: true, // its probes attach through perf events; without them it runs and sees nothing
		Signals:   []string{"traces"},
		Version:   "v1.0.0", Source: "https://github.com/open-telemetry/opentelemetry-ebpf-instrumentation",
		Linux: true,
		Downloads: map[string]Download{
			"amd64": {
				URL:           "https://github.com/open-telemetry/opentelemetry-ebpf-instrumentation/releases/download/v1.0.0/obi-v1.0.0-linux-amd64.tar.gz",
				ArchiveSHA256: "962a7f05245ccfec0c1c54c4d3671fa22cd497d807e78fc23eddffbe5593a10f",
				Member:        "obi", BinarySHA256: obiAMD64,
			},
			"arm64": {
				URL:           "https://github.com/open-telemetry/opentelemetry-ebpf-instrumentation/releases/download/v1.0.0/obi-v1.0.0-linux-arm64.tar.gz",
				ArchiveSHA256: "1d1de239301bd257e93ca2c89e5876888d1327dfa181ea6f77bf429992f4bed0",
				Member:        "obi", BinarySHA256: obiARM64,
			},
		},
	},
	// The OpenTelemetry eBPF profiler, as the collector distribution
	// otelcol-ebpf-profiler (Apache-2.0): every process on the host
	// sampled from the kernel, with stacks through native code, the kernel
	// and interpreters (Python, Java, Node.js, Ruby, PHP, .NET, Go). The
	// hashes are the release's .sha256 files (v0.166.0, 2026-11-24) and of
	// the binary inside each archive.
	"profiler": {
		Name: "profiler", Title: "Continuous profiling (OpenTelemetry eBPF profiler)", Kind: OTLP, Binary: "otelcol-ebpf-profiler",
		// CAP_SYSLOG: kernel symbol addresses in /proc/kallsyms, for the
		// kernel part of the stacks (found on the first real run).
		Caps: []string{"CAP_BPF", "CAP_PERFMON", "CAP_SYS_PTRACE", "CAP_DAC_READ_SEARCH", "CAP_SYS_RESOURCE",
			"CAP_CHECKPOINT_RESTORE", "CAP_SYSLOG"},
		PerfAdmin: true, // without perf events it exits
		Signals:   []string{"profiles"},
		Version:   "v0.166.0", Source: "https://github.com/open-telemetry/opentelemetry-collector-releases",
		Linux: true,
		Downloads: map[string]Download{
			"amd64": {
				URL:           "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v0.166.0/otelcol-ebpf-profiler_0.166.0_linux_amd64.tar.gz",
				ArchiveSHA256: "d0f999c721d8a3bc8a6f20f822c510fca8cfc40231f497dd09d7d65b7c470bd6",
				Member:        "otelcol-ebpf-profiler", BinarySHA256: "203080693e81819ab1ba50d5c74be36c24e425e223c1165f4b4f424f632926f6",
			},
			"arm64": {
				URL:           "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v0.166.0/otelcol-ebpf-profiler_0.166.0_linux_arm64.tar.gz",
				ArchiveSHA256: "824e0d1c37bde12915a0b4b37666aaae7e7764fc33fef63341fde28097a3a900",
				Member:        "otelcol-ebpf-profiler", BinarySHA256: "af16e62da24b2e9951bcd83a95748b7a592cb91de3ce8e6fd04874b4b2228a3c",
			},
		},
	},
}

// Lookup returns a module of the catalog.
func Lookup(name string) (Entry, bool) {
	e, ok := catalog[name]
	return e, ok
}

// Names lists the catalog.
func Names() []string {
	out := make([]string, 0, len(catalog))
	for n := range catalog {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// SHA-256 of the `obi` binary in each v1.0.0 archive.
const (
	obiAMD64 = "b239d223f41c5bd4577bb0a040dbc2621cdd7911b1936e3f2a36971de1704462"
	obiARM64 = "4f9af86ce4e0380dfdf843ee90a19e343136f179f5c500c503873d92a4444742"
)
