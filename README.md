# vigil

Monitoring for servers and clusters in a few static Go binaries: metrics,
logs, alerts, site checks, traces and runtime security events, the
dashboards to look at them, and a Home page that says what needs attention.

It is for people who would otherwise wire an agent, a log shipper,
Alertmanager, a dashboard tool and a runtime-security tool together. The
agent runs on every host or Kubernetes node (`vigil-agent`), the central
server is `vigil-server`, and each is a static binary of its own.
VictoriaMetrics and VictoriaLogs store the data; VictoriaTraces, if you
add it, keeps traces.

Its own interface is optional. If you prefer Grafana, or already run one,
it connects to the vigil server with a read-only token: vigil then
collects, stores, manages the agents and alerts, and Grafana draws.
[How to connect it](docs/grafana.md).

A new server is useful before you configure anything: it alerts when a host
goes silent, a container stops, a site stops answering or a certificate is
about to expire, and it comes with dashboards for hosts, containers, site
checks, logs and AI costs.

**Status: early.** It runs on its author's servers and a home lab, not on
large fleets. Expect rough edges, and please say what you find.

![The Site checks dashboard: every check with whether it answers, its HTTP status, how fast, how often, and the time left on its certificate](docs/img/checks.png)

| | |
|---|---|
| [![A service page: request rate, duration, operations and dependencies](docs/img/service.png)](docs/img/service.png) **Services** from OpenTelemetry traces | [![A failed request as a trace, span by span](docs/img/trace.png)](docs/img/trace.png) **Traces**, span by span |
| [![Log search with a histogram of matching lines](docs/img/logs.png)](docs/img/logs.png) **Logs** from files, journald and containers | [![The agent list with labels, profiles and what runs unmonitored](docs/img/fleet.png)](docs/img/fleet.png) **Fleet**: agents configured from the server |
| [![Log volume: lines and size per source, what is switched off and which lines are dropped](docs/img/log-volume.png)](docs/img/log-volume.png) **Log volume**: who writes the logs, and a switch for each | [![A dialog proposing a pattern from a log line, with how many lines it would have dropped and kept](docs/img/drop-rule.png)](docs/img/drop-rule.png) **Drop rules**, previewed before they are saved |
| [![The Containers dashboard: running containers, memory and CPU in use, and charts per container](docs/img/containers.png)](docs/img/containers.png) **Containers**: CPU, memory and network of each | |

## What it does

### Home: what needs attention

- **Incidents**: every firing alert, from a rule or a security detection,
  is one incident with a history: open, acknowledged with a note ("I'm on
  it"), resolved, reopened. Everything on a host that is down is listed
  under the host, a HAProxy server under its backend.
- **Since you last looked**: what opened and resolved since you last
  marked the page as seen, and whether the picture is complete (agents
  reporting, rules that cannot run, silences in effect).
- **Coming up**: disks that will be full within 30 days (as a range, only
  when the data is clean enough to say), certificates running out, agents
  held back by their limits.
- **AI spend** of the last day against a usual one, with the totals of the
  last 30 days and the last year, and alerts that keep coming back.
- **Long-term history** (optional): hourly rollups of AI cost, SLOs,
  hosts and site checks kept for years in a second metric store, next to
  the main store's short retention.
- **An investigation of every alert**, at once and without any AI: what
  degraded and what changed in the hour before (services, checks, hosts,
  containers, versions, images, profiles, new errors, earlier incidents)
  and the likely causes (out of memory, restarts, pressure, certificates,
  timeouts, refused credentials, full disks, crashes), each with the one
  check that settles it. Kept with the incident, and one line of it in the
  alert's message.
- **AI explanations, if you want them**: an admin previews exactly what
  would be sent about an incident, then asks a language model why it
  happened. vigil picks and masks the evidence, every claim in the answer
  cites it, a monthly budget is required, and nothing is sent until you set
  it up. [Home](docs/home.md)
- **Views from a prompt**: ask on the Home page for what you want to see;
  the model writes a dashboard, vigil runs its queries before drawing it,
  you change it in words, and Save keeps it as an ordinary dashboard.
  [Home](docs/home.md#views-from-a-prompt)
- **Reports by email and share links**: a dashboard or the SLA report
  mailed daily, weekly or monthly to people without an account, and a
  read-only link to one dashboard that ends by itself.
  [Dashboards](docs/dashboards.md#email-this-regularly-admins)

### Collecting

- **Metrics**: host and container figures, Prometheus scraping (static
  lists, Kubernetes pods by annotation, tokens kept in a file on the host),
  process groups, systemd units, GPUs, CPU temperatures, OpenTelemetry (OTLP).
- **Traces without changing the application**: the `obi` module (OpenTelemetry
  eBPF Instrumentation) makes spans of a host's HTTP, gRPC, SQL and other
  requests from the kernel. Modules are add-on programs the agent starts,
  checks and watches; a profile asks for one, the host's own file allows it.
  [Modules](docs/modules.md)
- **Continuous profiling**: the `profiler` module (OpenTelemetry eBPF profiler)
  samples every process from the kernel; each service's page shows a flame
  graph. Profiles are kept as rows of the log store, no extra service.
- **Logs**: files, journald, Docker containers, Kubernetes pods and events,
  with parsing templates. A log volume page shows who writes the most, and
  lines not worth keeping are dropped by a rule you preview first.
- **Site checks**: HTTP, TCP, TLS and ping from any agent, with the time
  left on certificates and where the time of a request goes.
- **Traces**: OpenTelemetry traces with request rate, errors, duration and
  Apdex per service, a page per service with its operations ranked by
  their share of its time, and a view of each trace.
- **Traces**: OpenTelemetry traces with request rate, errors and duration
  per service, a page per service, and a view of each trace. Releases
  compares a service's versions endpoint by endpoint.
- **Runtime events**: eBPF probes, security rules evaluated on the host
  (also on how each container was started: privileged, host namespaces,
  host paths or the runtime's socket mounted), probes for a container
  reaching for its host (joining the host's namespaces, mounts, ptrace,
  kernel modules, BPF programs, the runtime's socket), a built-in rule pack
  for all of it and for changed system files, new root processes and shells
  in containers, and
  captures of what happened around a detection.
- **Entities and verdicts on security incidents**: a rule names what its
  alerts are about (an address, a user, a host, a file); incidents about
  the same one are linked, and each has a page with its incidents, SSH
  attempts, proxy refusals and runtime detections. A closed security
  incident asks whether it was real, and each rule shows its false-alarm
  rate.
- **Working incidents**: declare one by hand, name who leads it, change its
  severity, post updates, a timeline with the changes made around it, and
  an "I'm on it" link in every alert message; a postmortem draft from the
  timeline (or written by AI from it) to edit and download as Markdown.
- **Service owners**: owner, runbook and chat channel per service, carried in
  every alert about it.
- **Response numbers** on Home: incidents by severity and service, time to
  take one on and to end it (median and 90%), over 30 days.
- **Status page** at `/status`, internal or public: components whose state
  comes from your alerts (several kinds of alert per component, grouped
  under headings), notices you write, maintenance, 90 days of history;
  internal components only for signed-in users, so a public page shows
  the services and not what is behind them; email updates for anyone who
  subscribes (double opt-in, one mail per burst of changes, one-click
  unsubscribe). [Status page](docs/alerts.md#status-page)
- **Maintenance windows**: planned work, once or weekly, silences the alerts
  it covers and tells their contacts once. **Ignore** keeps alerts that are
  wrong on purpose quiet until you stop it.
- **On-call schedules**: rotations of your users (daily, weekly or every N
  hours, with layers and overrides), who is on call now and next, the name
  on every alert a schedule covers, a page by email or Telegram when one
  starts, and escalation when nobody acknowledges. [On-call](docs/alerts.md#on-call-schedules)
- **Errors grouped into issues**: error lines, panics, tracebacks and stack
  traces (and failed spans with an exception) grouped by a fingerprint of
  their type and stack, with first and last seen, counts and the release;
  resolve one, and it alerts if it comes back. [Errors](docs/errors.md)
- **Check-ins**: backups and cron jobs call vigil when they finish; an alert
  when one is late or reports a failure, with each run's duration and
  history.
- **Access**: SSH logins from the journal, and with Portun (access requests
  and recorded server access) its health, its audit events and an alert for
  every SSH login that did not come through it; one dashboard for the whole
  installation (Core, Jump, Chat, containers, versions). [Portun](docs/portun.md)
- **Secrets stay home**: the agent masks keys, tokens and passwords in logs
  and spans before anything leaves the host.

### Alerting

- Prometheus-format rules on metrics and on logs, with the essential ones
  built in (host down, container down, check failing, certificate
  expiring) and more with each integration.
- **Backtest a rule** before you save it: how often it would have fired
  over the last 1 to 7 days, how long, and what its `for` kept quiet.
  [Alerts](docs/alerts.md#backtest-how-often-would-it-have-fired)
- **Calibration**: which rules are noisy, flapping, always firing, failing
  or never fired, from what really happened over the last 1 to 30 days.
  [Alerts](docs/alerts.md#calibration-which-rules-need-a-look)
- Alerts made from a query can compare with **the same time last week**,
  or fire when **data stops arriving**, for one series or all of it.
- **Anomaly rules** without a threshold: fire when a value is unusual for
  this hour and weekday, against the weeks before. **Composite rules**:
  alerts made of other alerts (`DiskAlmostFull and not MaintenanceRunning`).
  [Alerts](docs/alerts.md#anomaly-rules-unusual-for-this-hour-and-weekday)
- Alertmanager inside for routing, contacts and silences, and a message to
  the contacts when someone silences an alert.
- **Contacts you can check**: whether each one's messages get through and
  its last error, a **Send test** button per contact, and **Who would be
  told** for any alert's labels, also for routing not saved yet. Every
  contact is also checked on a schedule: every 15 minutes without posting
  (is the Telegram bot still in the chat, does the webhook answer) and
  once a week with a silent real message when nothing else got through.
  The rule file and the routing keep every saved version, to compare and go back to.
- **Service level objectives** over site checks, spans or any counters:
  good and total events counted once a minute, error budgets,
  multi-window burn-rate alerts, a page with each SLO's budget, burn
  rates and history, monthly or quarterly SLA reports (page, PDF, CSV),
  and templates for checks, traced services and HAProxy backends.
  [SLOs](docs/slo.md)

### AI and what it costs

- **Claude Code**: its own telemetry shows cost and tokens by person, model
  and subagent; a **Sessions** page shows each session's prompts and cost;
  `vigil-agent claude-hook` keeps an audit trail of what it ran and what was
  refused, and shows which sessions on which machines are working, idle or
  waiting on you, with an alert when one has waited too long. Sessions far
  above the usual in cost or length are marked, with an alert when a
  session that is still going runs far past it.
  [Claude Code](docs/claude-code.md)
- **Applications that call language models**: their OpenTelemetry spans are
  counted by model and priced with the prices you give.
- **GPUs**: utilisation, memory, temperature, and what idle GPU time costs.
- **One cost metric for all of it**, with what is billed kept apart from
  subscription use at API prices. [AI costs](docs/finops.md)

### Many hosts

- **Fleet**: what agents collect is managed on the server, in profiles
  selected by labels, which can be kept in git (`vigil apply`).
  Integrations bundle what one technology needs, and the server shows what
  runs unmonitored.
- **Staged rollouts** of a profile change, pausing by themselves when an
  agent cannot apply it.
- **Enrolment and encryption**: the server can be its own certificate
  authority, agents trust it by fingerprint and enrol with a short-lived
  token.
- **Relays** for sites that cannot reach the server, and **limits** on what
  one agent may send, kept by the agent and by the server.
- **Your own software as an agent**: the protocol agents speak is
  documented, so a program can enrol and send on its own, e.g. GameMon
  on a Windows gaming PC, with a Gaming PCs dashboard and alert rules.

### Looking at it

- **Web interface**: Home, Dashboards, Explore (with saved queries),
  Services, Errors, Sessions, Alerts, Captures, Fleet, Users, Secrets, Email; admin and
  viewer accounts. Three looks (dark, light and "tempest", teal on deep
  navy) and a sidebar that folds to icons, both remembered per browser;
  on a phone the pages are a row that scrolls sideways.
  [Home](docs/home.md#the-interface)
- **Secrets from your OpenBao or Vault**: vigil logs in with an AppRole of
  its own and reads the AI key and the alert contacts' tokens, webhook URLs
  and passwords from a KV mount, set up in the interface; a contact's
  secret moves there with one click and is read again every minute.
  [Secrets](docs/secrets.md), [contacts](docs/alerts.md#secrets-from-the-secret-store)
- **Email from vigil** through your SMTP relay, its password kept in
  OpenBao or Vault (typed on the page, vigil writes it there).
  [Email](docs/email.md)
- **Single sign-on** through your identity provider (OpenID Connect):
  "Sign in with …" on the sign-in page, admins chosen by the provider's
  groups, sign-out from the provider by back-channel logout. vigil's own
  admin account stays, so the provider is never the only way in.
  [Single sign-on](docs/sso.md)
- **Context and Explain on a log line** in Explore: how often lines like
  it come, the lines around it, what happened on the host then, and, with
  a language model set up, what it means. [Explore](docs/explore.md#a-lines-context)
- **OTLP JSON in and out** in Explore: download a log line, a metric
  query's result or a trace as an OpenTelemetry file, open such a file to
  look at it, and see which fields the lines or spans of a query carry,
  with their most common values. [Explore](docs/explore.md#otlp-json-in-and-out)
- **Grafana, if you want it**: the server answers Grafana's data sources
  for metrics, logs, traces and alerts, through read-only tokens.
- **An API** for everything the interface does.

## Documentation

The guides are in [`docs/`](docs/README.md), and the server shows the same
pages under `/docs/` (the **Docs** link in the interface).

| | |
|---|---|
| [Install](docs/install.md) | server, agents, tokens, encryption, limits |
| [Install with an AI assistant](docs/install-by-ai.md) | a guide written for an assistant to follow |
| [Agent configuration](docs/configs.md) | every source, with recipes; masking secrets |
| [Fleet](docs/fleet.md) | labels, profiles, integrations, rollouts, `vigil apply` |
| [Kubernetes](docs/kubernetes.md) | node agents and the cluster agent |
| [Relays](docs/relay.md) | for agents that cannot reach the server |
| [Sending from your own software](docs/agent-protocol.md) | enrol, metrics, logs, TLS for programs other than vigil-agent |
| [Home](docs/home.md) | incidents, forecasts, AI explanations |
| [Secrets](docs/secrets.md) | the AI key and the contacts' secrets from your OpenBao or Vault |
| [Email](docs/email.md) | the SMTP relay vigil sends its own mail through |
| [Single sign-on](docs/sso.md) | sign-in through your identity provider (OpenID Connect) |
| [Explore](docs/explore.md) | PromQL and LogsQL with examples, saved queries |
| [Dashboards](docs/dashboards.md) | panels, variables, editing |
| [Services and traces](docs/apm.md) | OpenTelemetry as the APM |
| [Modules](docs/modules.md) | add-on programs the agent runs: traces and profiles without code changes (eBPF), GPUs |
| [GPUs and AI machines](docs/gpu.md) | NVIDIA and AMD GPUs: use, memory, health |
| [AI costs](docs/finops.md) | tokens, GPU hours, one cost metric |
| [Claude Code](docs/claude-code.md) | cost, sessions, audit trail |
| [Portun and Portun Jump](docs/portun.md) | access requests and recorded access; SSH logins that bypass them |
| [Alerts](docs/alerts.md) | rules, incidents, contacts, silences |
| [Runtime events](docs/security.md) | events, rules, captures |
| [Grafana](docs/grafana.md) | read-only tokens, data sources, what stays in vigil |
| [Metric reference](docs/metrics.md) | what every metric means |
| [API](docs/api.md) | endpoints |
| [Troubleshooting](docs/troubleshooting.md) | when something does not work |

## Build

    make build     # bin/vigil-agent, vigil-server, vigil-relay and vigil for this machine
    make linux     # static bin/<name>-linux-{amd64,arm64}
    make size      # the agent's and relay's size budgets
    make test
    make bpf       # only after changing internal/events/bpf/events.c (needs podman or docker)
    make release VERSION=v0.3.0   # the release archives and SHA256SUMS in dist/

Building needs only Go: the compiled kernel probes and the interface's two
small JavaScript libraries are committed. Released binaries and images, and
how to verify them, are described in
[Install](docs/install.md#download-a-release); what changed in each
release is in [CHANGELOG.md](CHANGELOG.md).

## Quick start

    # central node: server + VictoriaMetrics + VictoriaLogs
    printf 'VIGIL_INGEST_TOKEN=%s\nVIGIL_ADMIN_TOKEN=%s\n' "$(openssl rand -hex 24)" "$(openssl rand -hex 24)" > deploy/.env
    docker compose -f deploy/docker-compose.yml up -d

Open `http://localhost:8080`, sign in as `admin` with the admin token, and
use **Fleet → Add agent** to get the file for a first host. The rest is in
[Install](docs/install.md).

## For contributors

`memory/context/` records what is built, why it is built that way, where the
project is going and how to test it against real stores, a real kernel and a
real cluster. Read it before changing things. A change that adds or changes
what users can do also updates this README and the page in `docs/` that
says how to use it.

## License

GNU Affero General Public License v3.0; see [LICENSE](LICENSE). The kernel
probes in `internal/events/bpf/events.c` are dual BSD/GPL so the kernel
accepts them.
