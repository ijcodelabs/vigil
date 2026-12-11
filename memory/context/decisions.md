# Decisions

**Storage is VictoriaMetrics and VictoriaLogs**, behind the server's own
ingest and query API. Writing a time-series or log database was ruled out
at the start. Agents never talk to the stores; the server stamps every
series and log entry with `agent=<id>`, so an agent cannot write as another.

**Static binaries, no cgo.** They must run on Debian, RHEL and Ubuntu
without packaging. Since 2026-10-25 there is one per part (`vigil-agent`,
`vigil-server`, `vigil-relay`) instead of one for all, so the agent on
every host does not carry the server's code and libraries; a test keeps it
that way. That is why journald is read by running `journalctl`,
SQLite is the pure-Go `modernc.org/sqlite`, and Docker is spoken to over its
socket directly.

**Generated artefacts are committed.** The eBPF objects
(`internal/events/events_*_bpfel.o`) and the two vendored UI libraries, so
that `go build` needs nothing else. Alertmanager's `app` package taught the
lesson: it cannot be imported because its web assets are not in the module.

**Alertmanager is wired from its internal packages**, following its own
`app/app.go`, without clustering or UI. Pinned to v0.34.1; re-check the
wiring in `internal/alerting` on upgrade.

**The UI has no build step.** Plain ES modules embedded with `go:embed`,
plus uPlot and Preact+htm vendored as single files.

**Rule files and the alerting config are whole documents**, replaced on
save and validated first (every expression is run once against its store).

**Security rules run on the agent**, not the server, because a capture must
trigger in milliseconds and work while the server is unreachable. They are
CEL expressions.

**System-call probes are raw tracepoints** (`tp_btf/sys_enter`,
`sys_exit`). The per-call `syscalls:sys_enter_*` tracepoints, attached
through perf, were silently not called for many processes on kernel 7.1
arm64. See [testing.md](testing.md).

**Opens and user changes from fentry, with the system-call probes as the
fallback** (2026-11-12). `fentry/security_file_open` with `bpf_d_path`
gives the path the kernel opened, so a relative name, `..`, a symlink or a
name rewritten in memory after the call began cannot hide an open of a
watched file; the system-call probe read the program's own string and saw
none of those. `fentry/commit_creds` sees every change of the effective
uid, setuid programs and kernel exploits included, where the probe saw only
set*uid calls. fentry needs BPF trampolines (x86-64 5.5, arm64 6.0) but
not the BPF LSM, which most distributions leave off; the LSM hooks
(`lsm/file_open`) were not used for that reason. The loader tries fentry
and loads the old pair only if that fails: never both, so nothing is
reported twice. Measured: about 65 ns more per open (arm64, 6.8), less
than the system-call probe, which also ran on every other call.
The open probe runs on the way out of `security_file_open` (fexit) and
reports only opens it let through; opens refused for lack of permission
come from `fexit/do_filp_open` with -EACCES or -EPERM, as `refused`. The
permission check comes before `security_file_open`, so the fentry probe
alone missed exactly the attempt worth knowing about (a user reading
`/etc/shadow`), which the system-call probe had seen; found on the trial
host. `do_filp_open` is where every open by name ends and is not static,
so it is in BTF on every kernel; the name there is the kernel's copy, not
the program's memory. Not-found errors are left out: every lookup of a
missing config file would be one.

**No reduced mode below 5.8.** Runtime events need 5.8 and BTF;
elsewhere the agent says so and carries on. A fallback was not written
because there was no old kernel to test it on.

**One config format everywhere.** A profile's config fragment uses the same
schema as an agent's local file; lists of jobs, log sources and security
rules merge by their name, and `enabled: false` switches an inherited item
off. Two schemas (maps on the server, lists on the agent) were considered
and rejected as more to learn.

**Config can be edited on the server or come from files in git.** Each
profile records where it was last written from.

**Some rules are built in, and the rule file overrides them by alert name.**
A new server has an empty rule file, and "is it down" should not depend on
someone uploading an example. The rule file is what people keep in git, so
it has the last word: it then holds only what differs from the defaults,
which change with the version. Overriding by group name alone was rejected
because changing one threshold would mean copying the whole group.

**A saved query is personal unless an admin shares it.** Viewers save
too, since a personal query changes nothing for anyone else; the shared
list stays short because only admins add to it. The time range is not
saved: picking a query should not move what one is looking at. Queries
that come with vigil or an integration are computed, not stored, so they
follow the version and need none of the "was it changed" bookkeeping the
dashboards have; the price is that they cannot be edited, only copied.

**Grafana goes through the server, with a token that only reads.** The
stores stay unexposed, as for everything else, and the server keeps the
last word on who reads. The token is a viewer that cannot write at all,
rather than a viewer account: a tool should not be able to do what a
person signed in as a viewer can (save queries, change a password). The
query APIs take POST, so "read-only" is decided per route, not by method.

**SLOs count minutes, once each, a little late.** Each SLO records good
and total events per minute, and every figure (ratio, budget, burn rate,
report) is a sum over those minutes. Sums stay right when the series
under them churn and add up across agents and regions, where averaged
ratios do not. Each minute is evaluated once at its own timestamp, 90 s
after it ends (`rules.Group.Delay`): recording "the last minute" at `now`
counted minutes twice whenever the rules restarted, and missed the
store's hidden last 30 s. Which groups get this is decided by what they
record, not by a flag: interval 1m and only `*_per_minute` metrics (SLO
counts, AI costs, the user's own cost rules), so a new integration cannot
forget it. SLOs are their own documents with versions, not
part of the rule file, because one SLO is several rules that must change
together.

**A stopped container alerts only with a non-zero exit code.** Exit 0 is a
job that finished; a removed container is gone on purpose. A container
stopped by hand usually ends with 137 or 143 and does alert, which was
accepted: it is down, and a silence covers planned work.

**An older agent skips unknown settings from the server, except guarded
ones (2026-11-02).** Refusing a whole managed config over one setting a
newer server added left the agent on its old config, taking no change at
all, until it was upgraded (seen on the trial: `otlp.logs.drop_attributes`
from the boop integration). Now the unknown settings are skipped, the rest
applied and the skipped paths reported (`config_skipped`, kept in memory
on the server, shown on Fleet). Not for keys matching tls, token, auth,
identity, cert, key, redact, drop, secret or password, at the setting or
anywhere inside a skipped block: a new setting there can replace an old
one (`tls.from_server` for `cert_file`), and skipping it could run the
agent with less protection than the config it has now; those refuse as
before. The agent's own file stays strict, so typos there are still caught.

**Build inputs are pinned to content, updated by a bot, checked by CI
(2026-11-02).** Go modules were already locked (`go.mod` versions,
`go.sum` checksums, the toolchain line). What was not: GitHub Actions by
tag (`@v5`) and container images by tag; a tag can be moved to other code,
and the release workflow signs releases and pushes images with what those
actions run. Now actions are pinned to a commit with the version as a
comment, images to a digest with the tag in front
(`name:tag@sha256:…`); `scripts/check-pins.sh` in CI refuses anything
else. Pins without updates become the old, vulnerable versions, so
Dependabot opens weekly grouped PRs (gomod, actions, Dockerfile, the
compose example); images inside `run:` commands, the Makefile and the docs
(gitleaks, golang for `make bpf`, the install guide) are not seen by it and
are updated by hand, still pinned. `govulncheck` at a fixed version (`go run …@vX`, moved by hand with each Go
minor: v1.1.4 crashed on Go 1.27) runs on
every PR and fails only on a vulnerability in code vigil calls (a module
vulnerability in code never called is not a reason to block a PR, and
often has no fix). The vendored UI files are the unchanged npm files,
listed with checksums in `internal/ui/VENDOR.md` and held there by a test.
Since 2026-12-01 Dependabot waits until a version has been out for 14
days (30 for a major) before proposing it (`cooldown`): the recent
supply-chain attacks were packages taken over and published, then found and
pulled within days, so the fresh release is the risky one. Security updates
are not held back.

**Long retention for metrics is a second VictoriaMetrics of hourly
rollups, not the Parquet archive (2026-11-04).** A VictoriaMetrics instance
has one retention for everything in it (per-series retention and
downsampling are enterprise features), so keeping a year of AI spend meant
a year of every sample. Rollups made by vigil's own recording rules into a
second instance keep what matters for years at tens of MB, and dashboards,
Home and rules read them with the same PromQL; no second query engine, no
CGO. The archive (direction.md, Storage) stays for logs, audit, events and
captures, where object storage, WORM and per-tenant keys matter. Measured
on the trial before: ~37 MB of metrics and ~15 MB of logs a day, so 90
days of metrics and 30 of logs take ~5 GB and no extra memory.

**Every listener has read, write and idle timeouts, and no Multipath TCP
(2026-11-04).** `ReadHeaderTimeout` alone left connections open for ever
to a client that sent its body slowly or stayed idle after a request.
Server and relay: 5 min to read a request (a 64 MB capture on a slow
link), 10 min to answer, 2 min idle; OTLP 1/1/2 min. No handler streams,
so a write timeout breaks nothing. A per-address connection cap is not
built: the timeouts bound how long each connection lasts, and a reverse
proxy in front can cap counts. `godebug multipathtcp=0` in go.mod turns
off the MPTCP default Go has had since 1.24: vigil gains nothing from it,
and the known root exploit of the kernel TCP flaw CVE-2026-98432 went
through an MPTCP listener. Checked live: with Go's default `ss -Mlnp`
lists the relay, with this setting it does not.

**Programs that are not vigil-agent use the agent protocol as it is, and
say what they are in a fact (2026-11-24).** A Windows gaming-PC monitor
wanted to be a host of its own. Enrolment, remote-write and the log format
already took any client; what broke was profiles: one selecting every host
would be sent to a program that ignores it, and the Fleet page and rollouts
would wait for ever. A fact `kind` (absent for vigil-agent) turns profiles
off for that agent in one place, `Profile.Matches`, rather than a new
agent type in the store. Shared metric names (`host_*`, `gpu_*`, and the
new `host_cpu_temperature_celsius`) are used across systems so one
dashboard and one rule serve Linux hosts and Windows PCs alike. A
dashboard for that program comes as an integration, not a starter, so
servers without such PCs do not get it.

**A contact's secret is named next to its field and put into an
in-memory copy, never into a file (2026-12-11).** Alertmanager's `*_file`
fields would have needed the value on disk (a tmpfs file is still a file
other processes and backups can see) and a file per secret to keep in
step. The embedded Alertmanager takes the configuration as text, so the
server puts the values into a copy before `Apply`; the saved text, its
history and the status API (which masks secret fields) hold only
`<field>_secret: path#field`. The reference sits in the YAML rather than
in a table of named uses so the text alone says where each value comes
from, and it is kept in git and in the history like the rest. Which fields
may be referenced comes from Alertmanager's own types by reflection, not a
list, so new receivers work and non-secret fields of the same name (a
Telegram `api_url`) are not mistaken for secrets. After a restart with the
store down, an integration without a value is left out rather than
holding the whole configuration back: the other contacts, and the
SecretStoreDown alert, still go out. A value that moves out of the text is
also scrubbed from the config's history, since a move that left it there
would only look safe.
