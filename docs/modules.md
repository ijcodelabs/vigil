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

## What the Fleet page shows

Every module a profile asks for appears on the agent's row on **Fleet**,
with its state (hover for the reason):

| State | Meaning |
|---|---|
| `running` / `healthy` | started; a native module also says it is well |
| `degraded` | running, but it says something is wrong (no GPU found) |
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
  `CAP_SYS_RESOURCE`. Not `CAP_SYS_ADMIN`.

## `gpu`: the GPU collector as a module

The agent reads GPUs itself ([GPUs and AI machines](gpu.md)). Asked for as
a module and allowed, the same reading runs in `vigil-module-gpu` instead,
and the agent's own GPU reading is off. Copy `vigil-module-gpu` from the
release into `/usr/lib/vigil/modules/gpu/`. Settings: `interval` (seconds,
at least 15) and `processes` (`false` leaves out which processes hold GPU
memory). The module does not know container names, so
`gpu_process_memory_bytes` has an empty `container` label.
