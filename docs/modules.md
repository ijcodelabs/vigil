# Modules

A **module** is a separate program the agent starts and watches over: what
the agent should not carry in its own binary, because few hosts need it,
because it is large, or because it needs privileges the agent's other parts
do not. What a module sends goes through the agent like everything else:
the agent's labels, limits, redaction and queue on disk apply, and a module
never talks to the server itself.

The agent knows its modules from a **catalog compiled into it**: each one's
name, the Linux capabilities it may have, what it may send and, for a
program from elsewhere, the exact release and its SHA-256. A module is only
what the agent's own release says it is.

| Module | What it does | Kind |
|---|---|---|
| `obi` | traces of the services on a host **without changing them** (OpenTelemetry eBPF Instrumentation v1.0.0) | a program from elsewhere, installed with `vigil-agent module install obi` |
| `profiler` | **continuous profiling**: flame graphs of every process on the host (OpenTelemetry eBPF profiler v0.166.0) | a program from elsewhere, installed with `vigil-agent module install profiler` |
| `gpu` | the [GPU collector](gpu.md), as a program of its own | ships with vigil (`vigil-module-gpu`) |

`vigil-agent module list` shows them, and whether each is installed and
allowed on this host.

## Starting one: the profile asks, the host allows

Two things are needed, on purpose in two places:

1. **A profile asks for it**, with its settings:

   ```yaml
   config:
     modules:
       obi:
         settings:
           open_ports: "80,443,8000-8999"
   ```

2. **The host allows it**, in the agent's own file (`/etc/vigil/agent.yaml`),
   which the server cannot change:

   ```yaml
   modules_allow: [obi]
   # module_dir: /usr/lib/vigil/modules
   ```

A module runs with privileges on the host, so a server (or whoever takes
it over) can never start one by itself: it can only start what the host's
owner allowed. A module a profile asks for and the host does not allow is
reported, not started.

`enabled: false` under a module switches it off for the agents of a more
specific profile.

### Debian: one more line for `obi` and `profiler`

Both need the kernel's perf events. Debian sets
`kernel.perf_event_paranoid` to 3, a level the standard kernel does not
have, and there refuses perf events to a program without `CAP_SYS_ADMIN`.
The profiler then stops at once, and OBI runs but sees nothing; Fleet shows
`failed` or `degraded` with this reason. (Ubuntu's level 4 accepts
`CAP_PERFMON`, which the modules have: nothing to do there.)

To let a module have that capability, name it in the host's own file and
restart the agent:

```yaml
modules_allow: [profiler]
modules_sys_admin: [profiler]
```

`CAP_SYS_ADMIN` is close to root, so it is never given by default, and the
server cannot ask for it. The agent adds it only while the level is above 2
and only to `obi` and `profiler`. The line does not by itself allow a
module to start. The alternative, `sysctl kernel.perf_event_paranoid=2`,
loosens the setting for every program on the host instead.

## What the Fleet page shows

Every module a profile asks for appears on the agent's row on **Fleet**,
with its state (hover for the reason):

| State | Meaning |
|---|---|
| `running` / `healthy` | started; a native module also says it is well |
| `degraded` | running, but something is wrong (no GPU found, perf events refused) |
| `starting` | being started |
| `not allowed` | add it to `modules_allow` on that host |
| `missing` | allowed, but not installed: the hover says how to install it |
| `failed` | it stopped or could not start; the hover has its last words. It is started again, waiting longer each time (up to 5 minutes) |
| `unknown` | this agent's version has no module of that name |
| `unsupported` | not on this operating system |

The agent also reports `vigil_module_up{module}` (1 while running) and
`vigil_module_restarts_total{module}`.

## How a module runs

- Its program is `module_dir/NAME/BINARY`. Before **every** start the agent
  checks that the file, its directory and the module directory belong to
  root and cannot be changed by anyone else; a program from elsewhere must
  also have exactly the catalog's SHA-256. Otherwise it is not started.
- It runs as the user `vigil-module` if the host has one, else `nobody`,
  with **only** the capabilities its catalog entry names (as ambient
  capabilities), in its own working directory under `/run/vigil/modules/`.
- It stops with the agent, and when no profile asks for it any more. New
  settings restart an `obi` module; a native module takes them while it
  runs.

## `obi`: traces without code changes

[OpenTelemetry eBPF Instrumentation](https://github.com/open-telemetry/opentelemetry-ebpf-instrumentation)
(OBI, Apache-2.0) watches programs from the kernel and makes a span of each
request they serve or make: HTTP and HTTPS, HTTP/2, gRPC, SQL, Redis, Kafka
and more, in any language. The services then appear on **Services** like
instrumented ones ([Services and traces](apm.md)).

It needs Linux 5.8 or later with BTF (`/sys/kernel/btf/vmlinux`), amd64 or
arm64. Install it on the host:

```bash
sudo vigil-agent module install obi
```

This fetches the release archive from GitHub, checks it and the `obi`
program in it against the SHA-256 compiled into the agent, and only then
writes `/usr/lib/vigil/modules/obi/obi`. A host without access to GitHub
gets the same file copied there (the agent checks the hash anyway).

Settings, all optional:

| Setting | Meaning |
|---|---|
| `open_ports` | programs listening on these ports, `80,443,8000-8999`. Default: every program that listens on a port |
| `exe_path` | programs whose path matches this pattern, `*/shop-api*`; with `open_ports`, both must match |
| `exclude_exe_path` | programs left alone, a pattern |

vigil's own programs are always left alone. The agent gives OBI an OTLP
endpoint of its own on `127.0.0.1` with a token only it has; its spans take
the settings under `otlp.traces` (sampling, `slower_than`), whether or not
the agent's own OTLP endpoint is on. Storing traces needs the server's trace
store; without it, the request counts and latencies still reach **Services**.

What to know:

- A service is named after its program (`python3.12`, `java`) unless the
  program has `OTEL_SERVICE_NAME` in its environment.
- OBI sends spans in batches: they appear 20 to 30 seconds after the
  requests.
- Context propagation between services is off in this version, so a trace
  shows one service's requests, not the whole path through several.
- Capabilities given: `CAP_BPF`, `CAP_PERFMON`, `CAP_DAC_READ_SEARCH`,
  `CAP_SYS_PTRACE`, `CAP_CHECKPOINT_RESTORE`, `CAP_NET_RAW`,
  `CAP_SYS_RESOURCE`. Not `CAP_SYS_ADMIN`, unless the host grants it
  ([Debian](#debian-one-more-line-for-obi-and-profiler)).

## `profiler`: continuous profiling

The [OpenTelemetry eBPF profiler](https://github.com/open-telemetry/opentelemetry-ebpf-profiler)
(Apache-2.0, as the collector distribution `otelcol-ebpf-profiler`)
samples what every CPU of the host is running, about 19 times a second,
and unwinds the stack through native code, the kernel and interpreters:
Python, Java, Node.js, Ruby, PHP, .NET, Go. Nothing to change in the
programs.

It needs Linux 5.10 or later, amd64 or arm64:

```bash
sudo vigil-agent module install profiler
```

```yaml
# a profile
config:
  modules:
    profiler: {}          # settings: samples_per_second (1 to 100, default 19)
```

plus `modules_allow: [profiler]` in the host's `agent.yaml` (on Debian also
[`modules_sys_admin`](#debian-one-more-line-for-obi-and-profiler)).

**Where profiles go.** The agent adds the samples up per service and stack
and, once a minute, writes one row per distinct stack to the log store
(VictoriaLogs): the stack in the message, root first, frames joined by
`;`, and the count in `samples`, with `service`, `process`, `kind` and the
container's id. No other store is needed. Rows are marked `source=profile`,
which only the profile endpoint can set; error tracking leaves them out.
They count against the agent's log limits and are kept as long as logs.

**Where to see them.** A service's page under **Services** gets a
**Profile** section: a flame graph of the chosen time range, widest frames
taking the most CPU. Click a frame to look only at what runs under it;
type in **Highlight frames** to see what share of the time passes through
a function. Programs that send no traces are listed on **Services** too,
marked "profile only". The rows can also be read in **Explore → Logs**:

```
source:=profile service:="shop-api" | stats by (_msg) sum(samples) as n | sort by (n desc)
```

What to know:

- A service is named after the executable (`python3.12`, `java`): all
  processes of one executable on a host are one service. A trace's
  service and a profile's meet on one page only when the names match.
- Native code is not symbolised on the host: it shows as its file
  (`libc.so.6`, `python3.12`), several such frames in a row as one.
  Interpreted frames (Python, Java, …) and kernel frames (marked `[k]`)
  carry their names.
- The profiler sends no process details, so the program is read from the
  stack: the outermost frame that is not a shared library (the
  executable), else the thread's name.
- Capabilities given: `CAP_BPF`, `CAP_PERFMON`, `CAP_SYS_PTRACE`,
  `CAP_DAC_READ_SEARCH`, `CAP_SYS_RESOURCE`, `CAP_CHECKPOINT_RESTORE`,
  `CAP_SYSLOG` (kernel symbol addresses). Not `CAP_SYS_ADMIN`, unless the
  host grants it ([Debian](#debian-one-more-line-for-obi-and-profiler)).
- A window keeps at most 20,000 distinct stacks per host; what is past it
  is counted in the agent's log, not stored.

## `gpu`: the GPU collector as a module

The agent reads GPUs itself ([GPUs and AI machines](gpu.md)). Asked for as
a module and allowed, the same reading runs in `vigil-module-gpu` instead,
and the agent's own GPU reading is off. Copy `vigil-module-gpu` from the
release into `/usr/lib/vigil/modules/gpu/`. Settings: `interval` (seconds,
at least 15) and `processes` (`false` leaves out which processes hold GPU
memory). The module does not know container names, so
`gpu_process_memory_bytes` has an empty `container` label.
