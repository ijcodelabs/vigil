# Changelog

What changed in each release of vigil, for the people who run it. A change
that users notice adds a line under **Unreleased** in the same pull
request; a release renames that heading to its version and date. Sections,
when there is something for them: Added, Changed, Fixed, Security, and
Upgrade notes (what to do, in which order, what goes away).

Versions are `vX.Y.Z`. Before 1.0, a minor release (`0.2.0`) brings new
features and may need the steps in its upgrade notes; a patch release
(`0.2.1`) only fixes. A server accepts agents of its own minor version and
of the one before, so the server can be upgraded first and the agents
after. How a release is made: [releasing.md](memory/context/releasing.md).

## Unreleased

### Added

- **Modules**: add-on programs the agent starts and supervises, from a
  catalog compiled into the agent. A profile asks for one (`modules:`), the
  host's own file allows it (`modules_allow:`); the agent checks the
  program's owner, permissions and, for a program from elsewhere, its
  SHA-256 before every start, runs it as an unprivileged user with only the
  capabilities its catalog entry names, restarts it with backoff, and shows
  its state on the Fleet page. `vigil-agent module list | install NAME`.
  [Modules](docs/modules.md)
- `modules_sys_admin:` in the host's own file lets `obi` and `profiler` work
  on Debian, whose kernel refuses perf events without `CAP_SYS_ADMIN`; the
  Fleet page says so when a module is stopped or blind for that reason.
- **Traces without code changes**: the `obi` module runs OpenTelemetry eBPF
  Instrumentation v1.0.0, whose spans of HTTP, gRPC, SQL and other requests
  go through the agent like an application's own.
- `vigil-module-gpu`: the GPU collector as a module.
- **Continuous profiling**: the `profiler` module runs the OpenTelemetry eBPF
  profiler v0.166.0; the agent folds its samples into one row per service
  and stack per minute in the log store (`source=profile`), and each
  service's page shows a flame graph with zoom and highlighting. Services
  seen only by the profiler are listed on Services.
- **Investigations**: when an alert fires, vigil looks by itself, with no
  language model, at what degraded (services, checks, hosts, containers)
  and what changed (versions, images, fleet profiles, new errors, earlier
  incidents) before it started, and at the likely causes; it keeps the
  findings and the evidence with the incident (Investigation, Run again)
  and adds one line to the alert as the annotation `investigation`, for
  message templates. Explanations get the findings as evidence.
- **Single sign-on** through an OpenID Connect provider (Users → Single
  sign-on): "Sign in with …" on the sign-in page, the authorization code
  flow with PKCE, the role set from the provider's groups at every sign-in,
  sessions ended by the provider's back-channel logout. The client secret
  is kept in the secret store. An admin account with a password of its own
  must exist and cannot be removed, so the provider is never the only way
  in. People are greeted by the full name the provider sends; `profile` and
  `email` are always asked for. [Single sign-on](docs/sso.md)
- **Rule calibration** (Alerts → Calibration): how every alert rule
  behaved over the last day, 7 or 30 days, from the `ALERTS` series:
  firings a day, short firings, what `for` kept quiet, share of time
  firing, last firing. Rules that are failing, always firing, noisy or
  flapping come first; those that never fired are listed. A Backtest
  button replays one with another threshold. `GET /api/v1/rules/calibration`.
- **More alert conditions in Explore's alert form**: against the same time
  last week (rises, falls or changes by more than a percentage), no data at
  all, a series that stops arriving, and for logs "fewer than N lines",
  which also catches a log that goes quiet.

- **Apdex and endpoint impact on the Services pages.** Every service gets
  an Apdex score with its band (in the list and on its page), and each
  operation in its table an Apdex and an **Impact**: its share of the
  service's request time, which the table is sorted by. Failed requests
  count as frustrated. T is 500 ms or set per service with its owner
  fields; from the agents' duration histogram, interpolated inside a
  bucket when T or 4T is not a bound. `GET /api/v1/apdex`.
- **Unusual Claude Code sessions.** The Sessions page marks sessions far
  above the usual of the last 30 days (above the 95th percentile and at
  least twice the median) in cost, tokens, API calls, tool calls, prompts
  or length, with how many times the usual they are: an "Unusual sessions"
  panel, a badge in the list and an "Only unusual" filter;
  `GET /api/v1/sessions/outliers`. `ClaudeCodeSessionCostOutlier`
  (`ai_module_claude`, parameter `outlier_factor`, 2) warns when a session
  that is still going has cost that many times the 95th percentile.
- **Status page email updates.** A public status page has a form to
  subscribe by email, for all components or some. The address is
  confirmed by a link first; then a mail when a component goes down,
  degraded or back, and when a notice is posted or updated, changes close
  together in one mail. Every mail has a link to stop them (and one-click
  unsubscribe). Admins see and remove subscribers under Alerts → Status
  page. Needs the Email settings.
- **Alert contacts' secrets from the secret store.** Any secret field of a
  contact (a Telegram `bot_token`, a webhook `url`, an SMTP
  `auth_password`, …) can name a secret in your OpenBao or Vault:
  `bot_token_secret: alerts/telegram#bot_token`. Only the name is saved;
  the value is read into memory, read again every minute (a rotated token
  is in use within a minute) and kept when the store goes down. Alerts →
  Contacts & routing → **Secrets in contacts** lists every secret field and
  moves one into the store (also out of the config's history), types a new
  value or chooses an existing secret, each with your password. New
  built-in alerts `ContactSecretUnreadable` and `ContactLeftOut`;
  `GET`/`PUT /api/v1/alerting/secrets`. Contacts written in keep working
  unchanged.
- **Error tracking.** A new Errors page: lines with level error, fatal or
  critical (and panics, tracebacks and stack traces without a level), and
  failed spans with an exception when there is a trace store, grouped into
  issues by the error's type and stack frames (or its message as a
  template), per service. First and last seen, count, the release, an
  hourly history and the last example, secrets masked. Resolve, Ignore and
  Reopen; a resolved issue seen again opens as a regression and raises
  `ErrorIssueBack`; `error_tracking.alert_new` alerts on new ones.
  `GET /api/v1/errors`.
- **OTLP JSON in and out.** Explore downloads a log line (or the lines
  shown), a metric query's result over the range and, on a trace's page,
  a whole trace as an OTLP JSON file; **Explore → Open a file** shows such
  a file (logs, metrics, traces, up to 10 MB) without storing it.
  `/api/v1/otlp/export/…`, `POST /api/v1/otlp/import`.
- **Which fields exist.** **Fields** under Explore → Logs, **Labels** under
  Metrics and **Attributes** on a service's page: every field of what the
  query matches, how many records carry it, its type and its most common
  values; a click filters on a value. `POST /api/v1/attributes/logs`,
  `/attributes/spans`.
- **Reports by email and share links.** A dashboard's Email… sends it
  daily, weekly or monthly at an hour in a time zone, as HTML mail with the
  numbers of each panel (no charts: a text sparkline per series); the SLA
  report page has the same for the SLA report. Missed times are sent once.
  Share… makes a read-only link to one dashboard for someone without an
  account: drawn on the server without script, the dashboard's own queries
  only, variables and range fixed, ending after 1 to 90 days, removable,
  listed with when it was last opened. Both are listed on the Email page.
- **Release comparison.** A service's page has a Releases section: the
  versions (`service.version`) seen in the time range, ordered by when
  each was first seen, and the newest against the one before (or any two)
  per endpoint: requests per second, failures, median and 95th
  percentile, marked when worse or better beyond noise. Each version's
  numbers come from its own spans, so side-by-side rollouts compare
  fairly; no deploy time is assumed. The agent's span metrics carry the
  new label `service_version`; `GET /api/v1/services/{name}/releases`.
- **Anomaly rules.** `anomaly:` in place of `expr:` fires when a value is
  unusual for this hour and weekday: more than `sensitivity` spreads from
  the median of the same time over the last weeks, with a floor so flat
  series stay quiet. It runs as an ordinary MetricsQL rule, so it
  backtests like one. Also in Explore's alert form;
  `POST /api/v1/rules/anomaly`.
- **Composite rules.** A `type: composite` group combines other alerts'
  firing states with `and`, `and not` and `or`, matching on shared labels
  or `on(...)` / `ignoring(...)`, with its own `for` and
  `keep_firing_for`. Unknown names and circles are refused on save.
- **Entities on security incidents.** A rule names what its alerts are
  about with the annotation `entities` (`ip=ssh_from, host=agent`); the
  SSH rules, Portun's not-through-Jump rule and runtime detections come
  with it. Incidents about the same address, user or host within 7 days
  are linked ("Related by entity"), and each entity has a page
  (`#/entity/ip/…`, linked from incidents and from Explore's fields) with
  its incidents, SSH attempts, proxy lines and detections.
  `GET /api/v1/entities/{type}`.
- **Verdicts on security incidents.** A closed security incident (a
  detection, or a rule labelled `category: security`) asks whether it
  was real, a false alarm or benign; each rule's false-alarm rate over
  30 or 90 days is on the Captures page and in Alerts → Rules.
  `POST /api/v1/incidents/{id}/verdict`, `GET /api/v1/rules/verdicts`.
- **Rule backtest.** How often a metric alert rule would have fired over
  the last 1, 3 or 7 days, replayed with the same `for` and
  `keep_firing_for` as live: firings, how long, the highest value, and how
  many times `for` kept it quiet. On every metric alert in Alerts → Rules
  and in Explore's alert form; `POST /api/v1/rules/backtest`.
- **Email from vigil.** A new Email page (admins) names the SMTP relay
  vigil sends its own mail through, with a test message. The relay's
  password is kept in your OpenBao or Vault: typed on the page, vigil
  writes it there, or it points at a secret already there.
- **On-call schedules.** Alerts → On-call: rotations of the server's users
  (daily, weekly or every N hours at a local handoff time, layers, days),
  overrides (anyone can take a shift over for themselves), who is on call
  now and for the next 14 days. Alerts a schedule covers carry the
  annotation `oncall` with that person's name.
- **On-call paging.** A schedule can page the person on call (critical,
  or warning and up) by email and Telegram when a covered alert starts,
  once per alert; each person sets how they are reached and sends
  themselves a test page; Recent pages shows how each page went. The
  Telegram bot token comes from the secret store; `telegram_api` in the
  server config names a Bot API server of your own.
- **On-call escalation.** When a page is not acknowledged within N
  minutes, vigil pages the people a schedule names and whoever is on
  call on a backup schedule, repeating up to five times; the acknowledge
  page has an Escalate button that pages them at once.
- **Status page groups and `match_any`.** Components can be listed under a
  `group` heading, and `match_any` names several matcher sets, so one
  component follows its proxy backend, its containers and its probe at
  once. `internal: true` shows a component only to signed-in users, so a
  public page keeps the parts behind the services out of view; the page
  is no longer listed by search engines.
- **Working an incident.** Declare one by hand (Home), name who leads it,
  change its severity, add updates, resolve a declared one; a timeline that
  merges its history with vigil's configuration changes. Every alert gets
  an `ack_url` annotation: a signed link (7 days) to an "I'm on it" page
  that needs no sign-in. Add `{{ .Annotations.ack_url }}` to your message
  templates to use it.
- **Ignore alerts.** Alerts → Ignore keeps alerts that are wrong on purpose
  quiet until you stop ignoring them: a silence vigil renews by itself,
  listed under Silences.
- **Response numbers.** Home shows the last 30 days: incidents by
  severity and service, time until acknowledged and until ended (median and
  90th percentile), and how many came back;
  `GET /api/v1/incidents/stats`.
- **Service owners.** A service's page holds its owner, runbook link and
  chat channel; every alert with that `service` label carries them as
  `service_owner`, `runbook_url` and `chat_channel`.
- **Postmortem drafts.** An incident's dialog drafts a postmortem from what
  vigil recorded (facts and timeline) in a template you keep, or has the AI
  provider write it from those facts only; edit, save, download as `.md`.
- **Status page.** `/status`, signed-in users only unless set public:
  components whose state comes from the alerts that match them (outage,
  degraded, maintenance), notices written by hand with updates, the
  maintenance windows, and 90 days of daily history. Alerts → Status page
  edits the components (YAML) and the notices.
- **Maintenance windows.** Alerts → Maintenance: planned work, once or
  weekly (days, time of day, length, time zone), with matchers like a
  silence. While a window runs vigil keeps a silence for it: notifications
  held back, incidents marked silenced, contacts told once when it starts.
- **Check-ins: jobs that report when they finish.** Alerts → Check-ins: a
  backup or cron job calls `/api/v1/checkins/<name>/ping` with its own
  token when it finishes (optionally also when it starts). Built-in alerts
  `CheckinMissed` (no run finished on time) and `CheckinFailed` (it
  reported a failure), each run's duration and the last 100 calls, and
  `vigil_checkin_state` for rules of your own.
- **Programs other than vigil-agent can be hosts of their own.** The
  protocol agents speak (enrol, metrics, logs, facts, TLS pinning) is
  documented for other programs: [Sending from your own software](docs/agent-protocol.md).
  Such a program reports a fact `kind` (e.g. `gamemon`); Fleet shows the
  kind next to its id and its configuration as "not managed", and profiles
  never apply to it.
- **CPU temperature** on Linux: `host_cpu_temperature_celsius{cpu, sensor}`
  from the kernel's sensors, the whole CPU (`sensor="package"`) and AMD's
  core dies (`ccd1`, …). Absent in virtual machines.
- **Gaming PCs integration**: a dashboard (frame rate, frame time, CPU and
  GPU temperatures, throttling, clocks, disks, game sessions) and alert
  rules (CpuHot, GpuHotSpotHot, GpuThermalThrottling, DiskHot,
  DiskWearingOut) for Windows PCs that report through GameMon.
- **Runtime events: how each container was started.** A `container` event
  when the agent first sees a container, from Docker or the pod list:
  privileged, host namespaces, added capabilities, host paths and the
  runtime's socket mounted, root user, read-only filesystem. Security rules
  run on it like on the kernel events, and also on hosts where the kernel
  probes cannot.
- **Runtime events: a built-in rule pack.** Seventeen rules, on whenever
  runtime events are: risky container setups, changes to sudoers, SSH keys,
  cron, systemd units and `/etc/shadow`, account changes, reads of
  `/etc/shadow`, unexpected root, programs from temporary folders, low
  listening ports, and shells, download tools and package managers in
  containers. Their files are added to `watch_paths`. A configured rule of
  the same name replaces a built-in one; `disable_rules` and
  `builtin_rules: false` turn them off. No captures by default.
- **Runtime events: a container reaching for its host.** New kernel probes
  report namespace changes (with which are now the host's), mounts, ptrace
  attaches, kernel modules and BPF programs loaded, and connections to a
  container runtime's socket. Eight built-in rules flag them from inside a
  container (and ptrace of system processes, and modules, on the host).
  Each probe loads on its own; `vigil_events_probe_up` says which run.
- **SSH logins: three more alerts** in the `sshd` integration:
  `SshLoginAfterFailures` (an address that failed at least five times in
  an hour and then got in), `SshRootLogin` and `SshPasswordLogin`.

### Fixed

- **SLOs count right after a gap.** When an agent was away for more than a
  few minutes, an SLO on counters or traces could count old errors again
  and miss the requests made meanwhile. Probe SLOs were not affected.
  Minutes recorded before this version keep their values.
- **AI costs are no longer counted twice after a gap.** When a machine
  stopped reporting for a while (a laptop that slept), the AI costs
  dashboard, the briefing on Home and the yearly history could charge a
  cost that had not changed again at every wake-up. New costs are right
  from this version on; what was recorded before keeps its values.
- **The vigil agents dashboard** no longer shows a "duplicate time series"
  error in its version table for a few minutes after an agent's
  configuration or version changes.
- A security rule that leaves a container out by name no longer reports it
  after an agent restart, or when it starts right after another container:
  the agent could know it only by its id for a moment.
- **Live tail on a quiet log** no longer hangs or drops. The log store sent
  nothing, not even its headers, until a line matched (a browser asks for
  compressed answers, and the store then waits), and the server's write
  timeout ended every tail after ten minutes. The tail now answers at once,
  sends an empty line every 15 seconds while quiet, and lasts up to an
  hour; the page reconnects by itself, picks up where it stopped, and fills
  in lines that agents delivered late.

- **Runtime events: processes of a new container counted as the host's.**
  A container whose first process ran within two seconds of the agent's
  last look at the cgroups was taken for a host process for as long as it
  ran: container rules missed it, and host rules could fire on it. The
  agent now looks again for a cgroup it does not know, at most twice a
  second.
- **UI: the sidebar stays in place when the page scrolls.** With the
  tempest theme or the collapsed sidebar, the menu scrolled away with the
  page.
- **UI: pages fit a phone's screen.** At phone width the menu is a bar
  whose page links scroll sideways, and page tabs wrap, so the page is no
  longer wider than the screen.

### Security

- Built with **Go 1.27.5**, which fixes GO-2026-7037, -7038, -7039, -7049
  and -7052 in `net/http`, `encoding/json` and `mime/multipart`, code the
  server, agent and relay use; `golang.org/x/net` 0.64.0 fixes GO-2026-7051.
- **A cap on the different series one agent writes** (`limits.series_per_hour`,
  per agent under `limits.agents`). Off for vigil-agents unless set; 10 000
  an hour for programs that report another kind
  (`other_kinds_series_per_hour`). An agent over it gets `429` and shows as
  "over limit: series" on the Fleet page.
- A log line sent with `source="security"` (as a stream label or a
  field) is stored as `exported_source`. Only runtime detections, which
  come through their own endpoint, carry `source=security` now, so an
  application log or another program cannot make lines that pass for
  detections on the security pages or on Home.

### Upgrade notes

- The SSH and Portun security rules gain the label `category: security`:
  their alerts that are firing during the upgrade become new incidents
  once, and a route matching their labels exactly should allow it.
- **Runtime events: the built-in rules start reporting** on hosts with
  `security.enabled: true`. Rules in your config named like a built-in one
  (the old example's `shell_in_container`, `became_root`, …) replace it.
  To keep only your own rules, set `security.builtin_rules: false`.
- `kind` is now a fact: a label of that name in an agent's file is dropped,
  as labels named like other facts already are.

## v0.3.0 (2026-11-12)

### Fixed

- **Runtime events: file opens are seen as the kernel resolved them.** An
  open by relative path (`cd /etc && cat shadow`), through `..` or through
  a symlink was not reported; now the real path is, on kernels that can
  attach BPF programs to kernel functions (x86-64 from Linux 5.5, arm64
  from 6.0). Older kernels keep the previous probes, with a line in the
  agent's log.
- **Runtime events: running a setuid program** (`sudo`, `su`, …) and other
  changes of the effective user made outside the set*uid calls are now
  `setuid` events.
- **Runtime events: a multi-threaded process** is reported as ended when
  its last thread ends, with the process's exit code, not when its main
  thread does, and once even when two of its threads end at the same moment.
- **Runtime events: an open the kernel refuses** (a user without the rights
  running `cat /etc/shadow`) is reported again, as an `open` with `refused`
  true, so a rule can tell an attempt from a read. The example rules say
  `refused` in their summary, and `system_config_changed` leaves refused
  writes out.

### Added

- **Captures: Detected and Errors.** A capture marks every event a rule
  fired on, not only the first, and can be narrowed to those, or to the
  errors: refused opens and processes that failed or were killed.

- **Likely causes** on an incident: up to five candidates, strongest
  first, found without a language model (out-of-memory events, restarts,
  exit codes, pressure, certificates, check answers, recent changes, and
  timeouts, refused credentials, full disks, crashes in the log lines),
  each with the one check that settles it. The AI explanation gets the
  list and may disagree.

- **Context cost per tool** on the Claude Code dashboard: what each kind
  of tool call adds to the context (median, 90th percentile, total, in
  tokens estimated from bytes), with failed and empty results counted
  apart, and the files read more than once in a session.

- **Claude Code sessions live:** the Sessions page starts with Live now,
  every session of the last 12 hours on every machine as working, waiting
  on you (a permission prompt or a question), idle, quiet or ended, from
  the hook's lines. A session waiting longer than `waiting_minutes`
  (default 10) raises `ClaudeCodeWaitingOnYou`, so it reaches you on
  Telegram or wherever your contacts are. Register the hook's new
  `Notification` and `Stop` events (docs: Claude Code).

- **Delivery checks:** every contact is checked on a schedule. Every 15
  minutes without posting anything (Telegram: is the token valid and does
  the bot see the chat; webhooks and chats: DNS, connection, TLS; email:
  the mail server answers), and once a week a real message, silent on
  Telegram, only when nothing else got through that week. New Check and
  Proved columns under Alerts → Contacts & routing → Delivery, the metric
  `vigil_notification_check` and the built-in alert
  `NotificationCheckFailing`. Server setting `delivery_checks`.

- **History of the rule file and of contacts & routing:** every save is
  kept with who made it and when; the editors list the versions, compare
  one with the text being edited and put it back to be saved again. API
  `…/config/versions`.

- **Portun dashboard** for the whole installation, one row per part: Core
  (also removals waiting or stuck, approved but not granted, shards,
  broken recordings), Jump (from the gateways when there is no tenant
  export), Chat, versions, and the `portun-*` containers with their errors.
- **`portun_chat` integration:** Portun Chat's `/metrics`, alerts when it or
  its database is down, its backup is over 26 hours old, Web Push fails or
  webhook posts are refused, and its own dashboard.
- **Portun Jump gateway:** Portun Jump's newer rules (connections limited,
  recording quota, gateway CA expiring or its rotation left open, one agent
  identity in two places) and panels for them.
- **Home** shows the AI spend of the last 30 days and the last year under
  the last 24 hours, with the date the total starts from when the metric
  store keeps less than that.
- **Long-term history:** with `storage.history_url`, a second
  VictoriaMetrics, the server keeps hourly rollups for years: AI cost, SLO
  counts, host CPU, memory and filesystems, and site checks. On its first
  start it fills them in from what the main store keeps. Rule groups can
  write there with `store: history`, dashboard panels read it ("PromQL
  (history, hourly)"), and the AI costs dashboard has two History panels.
- Time ranges of 30 days, 90 days and a year.
- The **Logs and security** dashboard counts failed SSH logins: a total,
  a chart per agent, and the addresses and user names tried most. It reads
  sshd's lines in the journal and needs no integration.
- **Send test** on each integration under Alerts → Contacts & routing →
  Delivery: a `VigilTest` message through that integration only, with the
  answer shown at once. Delivery now lists every integration in use, also
  before it sent anything.
- **Who would be told:** the labels of an alert in, the contacts the
  routing sends it to out (route, grouping, waits, silenced now), each with
  a test. In the editor it works on the text before it is saved. API:
  `POST /api/v1/alerting/test` and `/api/v1/alerting/route`.

### Changed

- **A third look, "tempest"** (teal on deep navy) besides light and dark,
  and a sidebar that collapses to icons; both are remembered per browser.
- **Boop is Portun now:** the integrations `boop`, `boop_jump_gateway` and
  `boop_jump_agent` are `portun`, `portun_jump_gateway` and
  `portun_jump_agent`, and read Portun's names: metrics `portun_*`, audit
  events `portun.*` (logger `portun.audit`), Jump Key IDs `portun-jump:v1:…`.
  Their jobs are `portun` and `portun-export`, their alerts `Portun…` (the
  names in Portun's own rule files), their default token files
  `/etc/vigil/portun-metrics-token` and `/etc/vigil/portun-export-token`.
  The `sshd` integration masks Portun Jump's Key IDs. A profile that still
  names an old integration is refused with the new name to use.

### Upgrade notes

1. **If a profile uses `boop`, `boop_jump_gateway` or `boop_jump_agent`,**
   upgrade the server, then rename them in the profile (their parameters
   stay the same; check the token files, which had `boop` in their default
   names). Until then, the Fleet page shows the error with the new name and
   the agents that profile matches keep the configuration they have. Portun
   sends only its new names, so the old integrations see nothing from it
   anyway.
2. Dashboards installed from the old integrations stay as they were;
   delete them once the Portun ones are installed. Saved queries and rule
   files that name `boop_*` metrics or `boop.audit` need the new names too.
3. **Delivery checks start on their own** after the server upgrade: every
   contact in use is checked every 15 minutes without posting, and gets one
   silent real message a week when nothing else reached it. Set
   `delivery_checks.send_interval: 0s` in the server config if a contact
   must never get a message that is not an alert, or `interval: 0s` to turn
   the checks off.
4. **Claude Code live state** needs the hook's `Notification` and `Stop`
   events in Claude Code's settings (Claude Code docs, "Switch it on"); without
   them sessions show as working or idle, never as waiting on you.
5. **Runtime events:** upgrade the server before using the new `refused`
   field in a profile's rules; an older server refuses the profile. The
   agent chooses its probes by itself; a kernel without BPF trampolines
   gets the old ones and says so in the log.

### Security

- The server, the relay and the agent's OTLP endpoint close connections
  that stay idle for 2 minutes or take too long to send a request (5
  minutes; 1 for OTLP). Before, a client could hold a connection open for
  ever, and enough of them shut everyone out.
- The binaries listen and connect with plain TCP instead of Multipath TCP,
  which Go turns on by default and which the known exploit of the Linux
  TCP flaw CVE-2026-98432 goes through. This does not replace a fixed
  kernel on the host.
- Built with **Go 1.27.4**, which fixes GO-2026-6859 in `net/http`, code
  vigil's server, agent and relay use.
- `github.com/klauspost/compress` 1.20.2 fixes GO-2026-6865, a crash on
  some zstd input, reached through the log and alerting libraries.

## v0.2.0 (2026-11-02)

### Added

- **Fleet → Identities** and `vigil identity list|approve|revoke|delete`:
  manage the names that may hold a certificate from the server's authority
  without calling the API by hand. An endpoint's certificate is renewed as
  soon as its approved names change.
- **Client certificates for the OTLP endpoint:** the server's authority
  signs short-lived (7-day) certificates for names an admin approves;
  agents renew them for programs on their host (`identity.clients` in the
  agent's own file) and for their OTLP endpoint (`otlp.tls.from_server`),
  which can require them (`otlp.tls.client_certs`). Revoking a name refuses
  every certificate issued for it at the next request. See APM, "Client
  certificates from the server".
- **Evidence grants:** a short-lived token that lets one run of an AI agent
  (a Boop Chat workroom, for instance) read one incident's masked evidence
  bundle and nothing else, at most 20 times; issued by an admin or by a new
  kind of token that may only issue grants. Listed and ended on the Users
  page. See the API docs, "Evidence grants".
- **The server traces itself:** with the standard `OTEL_EXPORTER_OTLP_*`
  variables set, `vigil-server` sends a span per API request (method,
  route and status only) and continues a caller's W3C trace context.
- **Service map:** Services → Map draws services by how deep in the calls
  they sit, with databases and outside hosts last; lines and boxes turn
  yellow or red with their share of failures.
- **Did a change help?** A service's page, and `GET /api/v1/verify`,
  compare the same time before and after a moment on requests, failures
  and the 95th percentile (or an SLO's bad events), with a verdict and its
  limits.
- **Markers of Boop's work on charts:** Boop Chat's item, investigation and
  workroom-run events (observability contract v1) are drawn on a service's
  charts and its SLO's charts; click one to check whether the change helped.
  An incident an investigation read shows its Boop item's events.
  `GET /api/v1/markers`.
- **`otlp.logs.drop_attributes`:** leave attributes out of incoming log
  records; the `boop` integration drops Boop's person pseudonyms with it.
- **SSH logins:** the person pseudonym inside a Boop Jump certificate's Key
  ID is masked before it is sent (`boop-jump:v1:masked:…`).
- **AI cost per service, trace and work item:** the Services list and a
  service's page show what its model calls cost; a trace page shows its
  model calls and their cost; spans carrying `work_item.key` add up per
  work item (`GET /api/v1/costs/spans`). Estimates at `costs.tokens`.
- **Agents keep every model call that reports tokens**, whatever the
  sample share, so cost per trace and per work item is not lost to
  sampling.
- **Notification delivery:** Alerts → Contacts & routing → Delivery shows,
  per contact and integration, messages sent and failed since start, the
  last success and the last error (addresses cut to their host); metric
  `vigil_notifications_total` and built-in alert `NotificationsFailing`.
- **Guides for Python and Go services:** OpenTelemetry set-up with log
  lines linked to their traces (`docs/apm-python.md`, `docs/apm-go.md`).

### Changed

- **Agents older than the server** skip settings of a managed configuration
  they do not know, apply the rest and say so on the Fleet page
  ("skipped: …"), instead of refusing all of it and taking no change until
  upgraded. Settings about TLS, tokens, certificates, keys, identities,
  redaction or dropping data still refuse the whole configuration. See
  Fleet, "Agents older than the server".
- **Boop integration:** follows Boop Core's renamed metrics (`aps_*` →
  `boop_core_*`, same labels); alerts and dashboards keep their names.
  Upgrade Boop Core with it: older Cores still send `aps_*`.

### Security

- **Pinned build inputs:** every GitHub Action is pinned to a commit and
  every container image (the build image, `deploy/docker-compose.yml`, the
  examples in the docs) to a digest, so a moved tag cannot change what
  vigil is built from; CI refuses an unpinned one, runs `govulncheck`, and
  Dependabot proposes updates weekly. The vendored UI libraries are recorded
  with their checksums (`internal/ui/VENDOR.md`).
- `golang.org/x/net` 0.62.0 (fixes GO-2026-6860 and GO-2026-6866, in code
  vigil does not call), with `x/crypto`, `x/sys`, `x/sync`, `x/text` and
  `x/tools` moving up one minor version each.
- Built with **Go 1.27.3** (the build image and the toolchain; building
  from source still needs Go 1.26 or newer); OpenTelemetry 1.47,
  Prometheus client 1.25, Alertmanager 0.34.2, SQLite 1.61 and other
  dependencies updated. The compose example runs VictoriaMetrics v1.155.0
  and VictoriaTraces v0.12.1.

### Upgrade notes

1. **If you use the `boop` integration, upgrade the agents first, then
   the server.** Its configuration now carries `otlp.logs.drop_attributes`,
   which v0.1.0 agents do not know: they refuse the whole managed
   configuration and keep their old one until upgraded. This once goes
   against the usual order (server first). From v0.2.0 on, agents skip a
   setting they do not know and say so on the Fleet page, so it does not
   happen again.
2. **Boop Core and the `boop` integration go together:** the integration
   reads Boop Core's metrics as `boop_core_*`. With a Boop Core from before
   that rename (it still sends `aps_*`), Boop's alerts and dashboards see
   nothing until Boop Core is upgraded too.
3. **Client certificates are off until you set them up.** They need the
   server's own authority (`tls: {self_signed: true}`); nothing changes for
   an existing installation that does not approve any names. The server
   adds its new tables itself at start.
4. Built with Go 1.27.3; building from source still needs Go 1.26 or newer.

## v0.1.0 (2026-10-31)

The first release. vigil was used from source until now; this is what it
holds.

### Added

- **Binaries:** `vigil-agent` on every host or Kubernetes node,
  `vigil-server`, `vigil-relay` for sites that cannot reach the server, and
  `vigil` for the operator tools (`vigil apply`). Static, for linux/amd64
  and linux/arm64 (`vigil` also for macOS), with checksums and a keyless
  signature; container images on ghcr.io.
- **Home:** incidents with a history (acknowledge, resolve, reopen), what
  changed since you last looked, what is coming up (disks filling,
  certificates expiring), AI spend, and optional AI explanations of an
  incident, previewed and with a monthly budget; admins can ask for a view
  in words, which the model writes as a dashboard and vigil checks before
  drawing it.
- **Collecting:** host and container metrics, Prometheus scraping
  (including Kubernetes pods by annotation), process groups, systemd units,
  GPUs, OpenTelemetry (metrics, logs, traces); logs from files, journald,
  Docker and Kubernetes with parsing templates, a log volume page and drop
  rules; site checks (HTTP, TCP, TLS, ping); runtime security events from
  eBPF with rules evaluated on the host and captures; SSH logins and the
  Boop integration. Secrets are masked on the host before they leave it.
- **Alerting:** Prometheus-format rules on metrics and logs, the essential
  ones built in, Alertmanager inside for routing, contacts and silences.
- **Service level objectives:** over site checks, spans or any counters,
  counted once a minute into `slo_good_per_minute` and
  `slo_total_per_minute`; saved through the API or `vigil apply` (a
  `slos` directory) or on the SLOs page. Multi-window burn-rate alerts
  (`SLOBurnFast`, `SLOBurnSlow`) and `SLOBudgetExhausted`, shown as SLO
  incidents on Home. The SLOs page shows each one's budget left, burn
  rates, coverage, incidents and history; Home lists nearly spent budgets
  under "Coming up"; a starter dashboard "SLOs". SLA reports per month
  or quarter (achieved, met, budget used, worst day, coverage, incidents)
  as a page to print or save as PDF, as CSV and through the API; a
  finished period's report is stored and does not change. SLO templates
  offer an SLO for each check, traced service and HAProxy backend;
  integrations can ship their own (`slos:`).
- `vigil tracegen -token` and `-token-file`, for an agent that requires
  OTLP tokens.
- **AI and costs:** Claude Code telemetry, sessions and an audit hook;
  language-model calls counted and priced from OpenTelemetry spans; GPU
  costs; one cost metric for all of it.
- **Fleet:** profiles selected by labels and kept in git, integrations,
  staged rollouts, enrolment with the server as its own certificate
  authority, relays, limits per agent.
- **Interface:** Home, Dashboards, Explore with saved queries, Services,
  Sessions, Alerts, Captures, Fleet, Users, Secrets (OpenBao or Vault);
  Grafana data sources through read-only tokens; an API for everything.

### Upgrade notes

- From a build of the source with the single `vigil` binary: switch to
  `vigil-agent`, `vigil-server` and `vigil-relay` as described in
  [Install](docs/install.md#from-vigil-to-the-separate-binaries). The old
  `vigil agent`, `vigil server`, `vigil relay`, `vigil enroll` and `vigil
  events` still work in this release, with a warning, and are removed in
  0.2.0.
- From `v0.1.0-rc.1`: replace the binaries or images. The server adds its
  new tables (SLOs, the record of AI calls, drafts of views) when it
  starts; explanations made before keep counting against the month's AI
  budget.
