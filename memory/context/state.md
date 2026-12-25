# State

Last updated: 2026-11-01.

## Built (steps 1–6 of the original plan)

1. **Agent and server.** One static Go binary, `vigil agent` / `vigil server`.
   Host metrics, Prometheus scraping (static lists, Kubernetes pod
   annotations), push to the server through a disk spool, heartbeats,
   Prometheus query API.
2. **Logs.** Files, journald, Docker, Kubernetes pod logs; parsing templates;
   positions survive restarts. Docker container metrics.
3. **Rules and alerting.** Prometheus-format rule file, with `type: logs`
   groups for LogsQL. Alertmanager v0.34.1 embedded for routing, silences and
   notifications.
4. **Web UI and fleet.** Explore, Alerts, Fleet, Users. Sign-in with admin and
   viewer roles. Per-agent tokens. Server-managed agent config.
5. **Runtime events.** eBPF probes (exec, exit, connect, listen, open, setuid),
   CEL rules evaluated on the agent, flight-recorder captures, Captures page.
6. **Dashboards.** Time-series, stat, table and log panels; variables; editor;
   three starter dashboards.

## Config at scale, step 1 of 4: profiles (built)

- Agents report labels (from their file) and facts (os, kernel, arch, ...).
- Profiles: selector, priority and a config fragment, merged on the server
  into each agent's config (`internal/fleet`). Scrape jobs, log sources and
  security rules merge by name; `enabled: false` switches one off.
- A save is refused if any known agent would get an invalid config.
- Effective-config view with the origin of every setting; versions with
  compare and restore; `vigil apply -f DIR` for profiles kept in git.
- Per-job scrape settings: interval, timeout, auth, keep/drop.
- Old managed configs (one default, whole-document overrides per agent) are
  migrated to profiles `default` and `agent-<id>` on first start.

## Config at scale, step 2 of 4: integrations (built)

- An integration bundles detection, a config fragment with parameters, rule
  groups and a dashboard (`internal/fleet/integration.go`, built-ins in
  `internal/fleet/integrations/`). Profiles switch them on.
- Agents report an inventory (process names, listening ports, container
  images); the server derives `detected_<name>` attributes from it, usable in
  selectors, and shows what runs unmonitored.
- Rules of integrations in use run next to the rule file; dashboards are
  installed once.
- Only the VictoriaMetrics and Docker integrations have run against the real
  thing. nginx, PostgreSQL and Redis are written from their exporters'
  documented metric names; their log templates are tested on sample lines.

## Config at scale, step 3 of 4: new sources and limits (built)

- Probes (HTTP, TCP, certificate expiry), process groups, systemd unit
  states, more host metrics (pressure, file descriptors, retransmits, OOM
  kills, read-only filesystems), agent self-metrics.
- An OTLP endpoint in the agent (HTTP, protobuf) for metrics and logs:
  step 1 of the OpenTelemetry plan in direction.md. Traces are accepted and
  dropped. No gRPC, no JSON encoding.
- Per-agent limits on series and log bytes, enforced on the agent.
- All of it ran on a real Linux host with systemd and journald (the Podman
  VM itself), with OpenTelemetry's telemetrygen as the OTLP sender.
- Not built: per-container metrics from the kubelet. Nothing Kubernetes has
  run against a real cluster yet; that needs its own pass with one.

## Kubernetes pass (built, on a real cluster)

- Ran against k3s v1.34 (containerd) inside the Podman VM; see testing.md.
- Verified for real: the DaemonSet manifest, pod discovery by annotation,
  node host metrics, pod logs, facts, detection, and eBPF events inside pods.
- Added: per-container metrics from the kubelet and pod state from the API
  (`internal/kube`), log templates and opt-out by pod annotation, the `app`
  label on pod logs, pod names on runtime events, a `kubernetes` integration
  with rules and a dashboard.
- Found and fixed: the DaemonSet did not start (mountPropagation on the host
  root mount needs a shared mount, which nested clusters do not have).
- Cluster-level state is a second agent per cluster
  (`deploy/k8s-cluster-agent.yaml`, `cluster.enabled`, `internal/kube/cluster.go`):
  nodes, workloads, jobs, volume claims, unschedulable pods, and events as
  logs. Agents report `kubernetes_role` node or cluster; integration
  `kubernetes_cluster`. It lists objects on an interval (no watches).

## Config at scale, step 4 of 4, first part: enrolment and encryption (built)

- `tls.self_signed`: the server has its own certificate authority
  (`internal/pki`, files in `data_dir/pki`), serves with a leaf it renews
  itself, and adds whatever name or address a client used to that leaf.
  Agents trust it by fingerprint (`server.ca_pin`): they fetch `/api/v1/ca`
  once, check the fingerprint, cache it in the spool. `tls.cert_file` /
  `key_file` for a supplied certificate; `server.ca_file` on agents.
- Enrolment tokens (`vge_…`, Fleet > Enrolment, table `enroll_tokens`, hash
  only, expiry and use limit). `POST /api/v1/enroll` gives a per-agent
  token; an agent id that already has a token is refused. Agents either run
  `vigil enroll` (writes agent.yaml) or carry `server.enroll_token` and
  enrol on first start (`internal/agent/connect.go`, token kept in
  `spool_dir/agent-token`). Nothing is sent before that step finishes.
- Verified live: test server on TLS, laptop agent and the k3s DaemonSet
  enrolled by token + pin, cluster agent with a hand-made token.
- Not built: client certificates (agents authenticate by token only),
  rotation of agent tokens, reloading a supplied certificate without a
  restart. The cluster agent cannot self-enrol (no persistent disk).
- The built-in browser pane refuses the test server's certificate; for UI
  checks a plain-HTTP proxy runs on 127.0.0.1:18081 (see testing.md).

## Config at scale, step 4 of 4, second part: staged rollout (built)

- A profile with `rollout: {steps: [1, 25%], wait: 10m}` spreads each change
  in steps (`internal/fleet/rollout.go`, `internal/server/rollout.go`, table
  `rollouts`). While it runs the server keeps both versions: admitted agents
  resolve with the new one, the rest with the one from before
  (`fleetState.profilesFor`). Steps count only agents whose merged config
  really differs.
- Pauses by itself when an admitted agent reports it cannot apply the change
  or goes silent. Promote / complete / pause / resume / abort from the
  Profiles tab or the API. Abort saves the earlier text as a new version.
- Health is only "applied and still reporting". Not built: looking at
  alerts or metrics of the canaries, staged deletes, staged changes to
  integrations (their documents apply at once).

## Trial on a real server (running since 2026-10-10)

- vigil runs on a production Docker host (x86-64, Debian 13, kernel 6.12)
  next to the monitoring that host already had. What is deployed there, and
  how, is in the private `vigil-deployments` repository with its own state
  notes; nothing that names that deployment belongs in this repository.
- First numbers: 7 of 7 scrape targets up, about 5,500 series, agent 3% of
  one core and 126 MiB, nothing dropped.
- `security` (eBPF) ran there for 45 minutes on 2026-10-10 and is off again:
  about 28 events/s, none lost, agent CPU 5% -> 8% of one core (peak 13%),
  host CPU unchanged, no restarts. 261 of 268 detections were the postgres
  health check reading the container's own /etc/shadow: a path in an event
  is as the process sees it, so rules about host files need
  `container == ""`. Captures were rate-limited as designed (12 for 268
  detections).
- Reached by people through an HAProxy edge since 2026-10-11, with
  `trusted_proxies` set. The laptop's rsync is openrsync (no `--chmod`), so
  deploy scripts set permissions on the server.
- Seen there and missing in vigil: Postgres and Redis integrations need
  exporters that host does not run.

## Config at scale, step 4 of 4, third part: relay mode (built)

- `vigil relay -config relay.yaml` (`internal/relay`): a stateless reverse
  proxy for the six agent endpoints only (write, logs, events, captures,
  agent/config, enroll). The server still checks every token; the relay adds
  `X-Vigil-Relay`, which the server stores as the agent's `via` (display
  only). Relays can be chained. Own listening certificate via
  `tls.self_signed` (own CA, agents pin the relay's fingerprint) or files.
- No buffering in the relay by design: on failure agents get 503 and keep
  their spools. `max_in_flight` bounds concurrency. `/metrics` on the relay.
- Not built: the relay authenticating itself to the server, per-agent
  addresses behind a relay (the server sees the relay's address, also for
  the enrolment rate limit), spooling in the relay.

## Config at scale, step 4 of 4, last part: server-side limits (built)

- `limits` in the server config (`internal/server/limits.go`): per-agent
  samples/s and log bytes/s as token buckets over a minute (429, agent
  retries and eventually drops its own oldest data), `max_in_flight` for all
  ingest (503), per-agent overrides. Defaults apply only to a config loaded
  from a file; zero in code means no limit.
- Seen in the Fleet list (`limited`), and as
  `vigil_agent_limited_batches_total`, written with the heartbeats only for
  agents it happened to.
- On the same path: agent tokens are cached in memory (dropped on any token
  change), the agents table is written at most every 5 s per agent, and the
  server waits up to 30 s for the metric store at start.
- Not limited: detections and captures per agent (captures have a size cap
  and a disk budget), number of agents, query load from the UI.

## From the trial (built)

- `docker.container_templates`: a log template by container or image name
  (globs), after the container's own label and before the default.
- Log templates can `add` fixed stream labels.
- The HAProxy integration parses `option httplog` lines (template
  `haproxy_http`, lines get `app="haproxy"`), with a log rule and three log
  panels. Integration parameters may now be used in map keys.
- The agent reports its own cost: `vigil_agent_cpu_seconds_total`,
  `vigil_agent_memory_bytes`, open files, goroutines, start time. A fourth
  starter dashboard, "vigil agents", shows them. Starter dashboards are now
  seeded one by one (setting `dashboards_seeded` lists the ids), so a new
  one reaches servers that already exist; a deleted one does not come back.
- Dashboards that come with vigil (starters, integration dashboards) are
  tracked by a fingerprint of what was installed (`internal/server/provided.go`,
  settings `dashboard_provided:<id>`): untouched ones follow new versions,
  changed ones get the new version offered (notice with update / update and
  keep a copy / keep mine), deleted ones stay deleted (`restore` via API).
  Installs from before this count as changed unless identical.
- journald: lines get `unit` from the system unit, else the user unit, else
  `kernel`/`audit` by transport; `transport` is a field; byte-array messages
  are decoded. `logs.journald.unit_templates` picks a template per unit, and
  multi-line joining is per unit (its own pump in `journald.go`; a late
  joined entry carries the newest cursor so the position never goes back).
- Version skew to keep in mind: a server newer than an agent can send it
  config fields it does not know; the agent refuses that config, keeps the
  old one and reports the error. Update agents before the server when an
  integration starts using a new field.

## OpenTelemetry as APM (built 2026-10-11)

- Agent (`internal/otlp/traces.go`): every span is counted into
  `traces_spans_total`, `traces_span_duration_seconds_*` (entry and exit
  spans, by service/operation/kind/status, at most 200 operation names per
  service) and `traces_service_calls_total` (who calls what, from client
  span attributes), sent every 15 s. Sampling by
  trace id (`otlp.traces.sample`), failed and slow spans always kept.
- Trace store: VictoriaTraces (user's choice, 2026-10-11; v0.12.0 tried),
  `storage.traces_url`, optional. Agents ship kept spans as gzip OTLP to
  `POST /api/v1/traces` (own spool, shares the log byte allowance); the
  server forwards to `/insert/opentelemetry/v1/traces` with
  `VT-Extra-Fields: agent=<id>` and proxies the store's Jaeger API and
  LogsQL under `/api/v1/traces/…` (`internal/server/traces.go`). The first
  version kept spans in VictoriaLogs; that path is gone.
- UI (`services.js`): Services list, service page (charts, operations,
  dependencies, stored traces with filters, from LogsQL over spans), trace
  waterfall (from the Jaeger API); log lines link to their trace.
- `vigil tracegen` sends demo traces of a small shop (`internal/otlp/demo.go`).
- Not built: gRPC OTLP, a drawn service map, tail-based sampling, exemplars,
  eBPF auto-instrumentation.

## GPUs and AI costs (built 2026-10-11)

- `internal/gpu`: NVIDIA through `nvidia-smi` CSV queries (per GPU and per
  process, with user and container), AMD through sysfs. On by itself where
  a GPU can be read; fact `gpu`; integration `gpu` (rules, dashboard).
  NEVER RUN ON REAL HARDWARE: tested against output in nvidia-smi's format
  and a made-up sysfs tree only.
- Tokens: spans following OpenTelemetry's GenAI conventions are counted by
  the agent into `genai_requests_total` and `genai_tokens_total`
  (`internal/otlp/traces.go`, several attribute spellings accepted).
- Prices: `costs` in the server config (tokens per million by model-name
  prefix, GPU hours by card model). `internal/server/costs.go` writes
  `genai_token_price` and `gpu_hour_price` for the models actually in use,
  so cost is a plain join. No built-in prices, on purpose.
- Starter dashboard "AI costs"; dashboards understand `$__range` and
  `$__range_s`.
- Not built: reading the providers' usage and billing APIs (OpenAI,
  Anthropic, Google) to reconcile with the invoice; per-pod GPU allocation
  on Kubernetes; Slurm.
- Telegram is the receiver on the trial (token in a file on the server).
  Since 2026-10-30 the same receiver also posts to a channel in Boop Chat
  through `slack_configs`: Boop Chat takes Slack's incoming-webhook format,
  so no vigil code was needed, only `docs/alerts.md` ("Boop Chat,
  Mattermost and other Slack-compatible chats"). Payloads from the bundled
  Alertmanager (v0.34) were replayed into Boop Chat's webhook handler and
  accepted; it refuses unknown attachment fields, so recheck after an
  Alertmanager upgrade.

## Trial, traces (2026-10-11)

- VictoriaTraces runs next to the server. A second agent runs as a
  container on the applications' Docker network as an OTLP gateway for the
  other containers. One replica of a real web API is traced through it: the
  first real application in the Services pages; server spans, Redis calls
  and SQL arrive.
- Dashboards ran into the edge's shared limit of 50 requests / 10 s per
  address; vigil got its own (600).
- On hold by the user's decision: GPU monitoring on real hardware, and a
  local model for step 7, until a GPU machine exists.

## Agents outside the server's network (2026-10-11)

- A NixOS host (unit from `deploy/vigil-agent.nix`) and an Arch host
  (ordinary unit, capped at half a core and 256 MB) report through the
  public name, so the edge has to let the agent paths through. Installed by
  following `docs/install-by-ai.md`, which gained a NixOS section and a
  proxy check from it.
- Upgrading those agents: copy the new binary and restart the unit by hand;
  nothing redeploys them.

## Down alerts and built-in rules (built 2026-10-12)

- A rule group `builtin` runs on every server (`internal/server/builtin_rules.yaml`,
  `GET /api/v1/rules/builtin`): HostDown, AgentDroppingData, ProbeFailing,
  CertificateExpiresSoon. An alert of the same name in the rule file
  replaces the built-in one; a group named `builtin` there replaces all.
- The Docker collector reports every container, not only running ones:
  `container_running`, `container_exit_code` (while stopped),
  `container_restarts_total`. One more API call per container and interval.
  The Docker integration gained ContainerDown (stopped with a non-zero exit
  code for two minutes) and ContainerRestarting.
- Verified live against Podman's Docker API and against Docker 29.9 on
  Ubuntu 24.04 (agent and server as systemd units; HostDown fired there): exit 3 and a kill (137) alert,
  exit 0 does not, a restarted container clears within about two minutes, a
  restart loop is caught, HostDown goes pending for a stopped agent.
- Known: `container_exit_code` stays visible for a few minutes after a
  container starts again (the store's lookback), which is why the rule also
  asks for `container_running == 0`. Container alerts of a host that went
  down linger for that long too.
- Not built: opting a container out by label; `vigil apply` for the rule
  file (it is uploaded with curl); pod and node rules were already there.

## Site checks (built 2026-10-12)

- Probes gained `tls:` (handshake and certificate of anything that starts
  with TLS), `ping:` (three ICMP echo requests; an unprivileged ping socket
  first, a raw socket second) and `expect_body` for HTTP
  (`internal/probe`). Every probe metric now carries `type` and `target`
  (a URL without user, password and query).
- The certificate is verified by the probe itself, not by the handshake, so
  the time left is reported also for a refused certificate; an expired one
  is negative. Built-in rule `CertificateExpired` next to
  `CertificateExpiresSoon`.
- Starter dashboard "Site checks" (`checks`): one table with a row per
  check (answers, HTTP status, time in this state, time to answer, share
  answered and failures in the range, certificate left), where the time
  goes, slowest checks, filters by agent, type and check.
- HTTP probes report where the time went (`probe_dns_seconds`,
  `probe_connect_seconds`, `probe_tls_handshake_seconds`,
  `probe_first_byte_seconds`), and the certificate of the address they
  name, not of where it redirects to.
- Table panels take several queries as columns, matched by labels, each
  with its own unit and yellow/red thresholds (red below yellow: low is
  bad); `columns` picks the label columns. Unit `yesno`.
- The Containers dashboard lists containers that are not running, with exit
  code, time stopped and restarts.
- ContainerRestarting (Docker and Kubernetes) compares with the value 15 or
  30 minutes ago: the store's increase() counts a counter it first sees as
  risen from zero, which fired for every container on the trial host.
- "In this state for" lists only checks that report now; before
  2026-10-12 a check that had been removed stayed as a row for 30 days.
- "In this state for" and "Failures in range" use MetricsQL
  (`tlast_change_over_time`, `decreases_over_time`), so those dashboards
  need VictoriaMetrics, not any Prometheus-compatible store.
- Verified live on Ubuntu 24.04 as root: all four types, a wrong body, a
  closed port, an expired public certificate (negative days,
  CertificateExpired fired), ping to an address nobody has.
- Known: changing a probe's target makes a new series, and the old one
  lingers for the store's lookback (a few minutes) with its last value.
  Lima's network answers echo requests for every address beyond the
  machine, so "nobody answers" needs an unused address on a local bridge.
- Not built: checks run by the server itself (no agent), STARTTLS, DNS
  checks, timing per phase (DNS, connect, TLS), ping as a non-root user on
  a host that does not allow ping sockets (it fails, as documented), IPv6
  ping against a real host.

## Silences are announced (built 2026-10-12)

- `internal/alerting/silences.go`: a new silence is reported to the
  receivers of the alerts it covers (or, covering none, of its own labels)
  as an alert `AlertsSilenced`; an alert that ends while silenced is
  reported as resolved to the receivers that had been told it fires. Both
  go straight to the receivers' integrations, past grouping and silences.
- "Had been told" is recorded by wrapping every integration; in memory
  only, so it is lost with a restart.
- Silences go through `POST /alertmanager/api/v2/silences` in the server
  (`postSilence`), which signs them with the signed-in account.
  `notify_silences: false` switches the messages off.
- Sent through a real Telegram receiver on 2026-10-12: delivered, with an
  error line in the server log about a missing "notification reason",
  which the messages now carry. Slack and mail receivers: never tried.
- A message template can tell the silence message apart by
  `.GroupLabels.alertname` being `AlertsSilenced`.
- Explore > Logs: "exclude" next to "filter" on a line's fields.

## Choosing what an agent sends: container logs (built 2026-10-12)

- `docker.container_logs`: a map of container or image name (with * and ?)
  to true or false; the most specific key wins, the container's
  `vigil.logs` label overrules it. A map, so profiles add entries.
- Explore > Log volume: lines and bytes per source from the log store
  (`stats by (...) count(), sum_len(_msg)`), with "stop collecting" for a
  container. That calls `POST /api/v1/agents/{id}/container-logs`
  (`internal/server/containerlogs.go`), which edits the profile
  `agent-<id>` as YAML nodes, keeping the rest of the document, and saves it
  through the normal profile save.
- Verified live on Docker: a noisy container stopped arriving 12 s after
  the click and came back 18 s after "collect again".
- `logs.drop`: named rules (source by container, unit, pod or app; a
  regular expression on the message, none meaning every line), applied in
  the agent's central log loop to the entry as it would be stored, so the
  log store can preview a rule exactly. Keyed by name across profiles.
- Explore > Logs: "Stop sending lines like this" proposes a pattern from a
  line (`suggestPattern`), previews it against the last hour of that
  source, and saves it through `POST /api/v1/agents/{id}/log-drops`.
  Log volume stops units, pods and apps with a rule without a pattern and
  lists and removes the rules.
- Verified live: a rule made from a health-check line dropped those lines
  and kept the container's error lines; a unit was switched off and a rule
  removed from the page.
- Not built: a count of what each rule drops; log files as a source of a
  rule; a minimum level per source; a rate limit per container.

## Saved queries in Explore (built 2026-10-13)

- `internal/server/queries.go`, table `saved_queries`: a query is personal
  (its owner only, viewers may have them) or shared (everyone sees it,
  admins change it). `GET/POST /api/v1/queries`, `PUT/DELETE
  /api/v1/queries/{id}`. Deleting an account deletes its personal ones.
- Queries that come with vigil are not stored: `starter_queries.yaml` in
  the server, and `queries:` in an integration (all nine built-in ones
  have some), listed while the integration is in use. Read-only.
- Shared ones can come from files: `vigil apply` reads `DIR/queries/*.yaml`
  (`fleet.ParseQueries`), origin `files`, `-prune` as for profiles.
- UI in `saved.js`: the Saved menu (search, yours / shared / comes with
  vigil / recent), Save (new, or update the one it came from), and for
  admins "Add to": a dashboard panel through the dashboard's own
  `PanelEditor`, or an alert rule.
- Recent queries are in the browser's localStorage per account, 20 each
  for metrics and logs; the server knows nothing of them.
- `POST /api/v1/rules/config/alerts` (`rulealert.go`) writes one alert into
  the rule file as YAML nodes, keeping comments, then saves through the
  same check as the whole file. It refuses the names of built-in alerts
  and the group names `builtin` and anything with a slash.
  `GET /api/v1/rules/config/groups` lists the file's groups.
- Rule manager (`internal/rules/manager.go`, `Apply`): the firing alerts
  of a rule that was removed are sent to the notifier as resolved at once
  (before, they stayed there until their four-minute timeout); a rule
  whose expression was edited keeps its alerts (same group and name, one
  gone and one new). Found by removing an alert made from Explore.
- Dashboards, edit mode: a panel is moved by dragging its title (native
  drag and drop; it takes the place before or after the panel it is
  dropped on, the layout stays a flow of panels in order) and resized by
  dragging its corner, in whole columns and rows. The new order is applied
  when the drag ends, and tile contents ignore the pointer during a move:
  charts are redrawn on every render, and a drop target that is replaced
  under the pointer loses the drop. Not built: free placement with gaps,
  dragging on touch screens.
- Verified live on the Lima host: every shipped query is accepted by its
  store; save, update, share, pick, both "Add to" paths, a viewer's view,
  and `vigil apply` with save, unchanged, change and prune.
- Not built: folders or tags for saved queries, saving the time range,
  hiding a query that comes with vigil, removing an alert again from
  Explore (edit the rule file), `vigil apply` for the rule file itself.

## Grafana on top of the server (built 2026-10-13)

- Read-only tokens (`internal/server/tokens.go`, table `api_tokens`, hash
  only, `vgr_…`, optional expiry, last use noted at most once a minute):
  a viewer that may only GET, plus POST on the query APIs (`s.asks`).
  Made and revoked on the Users page.
- The log query operations also answer under `/select/logsql/…`, so
  Grafana's VictoriaLogs data source can be given the server's address.
  `/api/v1/metadata` and `/api/v1/status/buildinfo` go to the metric store.
- `deploy/grafana/datasources.yaml` provisions four data sources
  (Prometheus, VictoriaLogs plugin, Jaeger, Alertmanager), all through
  the server with one token. `docs/grafana.md`.
- Alertmanager's `/api/v2/status` carries its whole configuration and was
  readable by viewers; non-admins now get it without the configuration.
- Verified live with Grafana 13.2 in the Lima host: health checks of the
  metrics and logs data sources, range queries, label and metric lookups,
  log lines and `| stats` over time, alerts and silences read through the
  Alertmanager data source, a silence made from Grafana refused.
- Seen: Grafana's Explore says "No logs volume available" with the
  VictoriaLogs plugin on Grafana 13.2, also when the plugin talks to the
  log store directly; the hits query itself answers through the server.
- Not tried: the Jaeger data source against a real trace store (the test
  host has none), a server with its own certificate authority, the
  VictoriaMetrics data source plugin (only the Prometheus one).
- Not built: exporting vigil's dashboards as Grafana JSON, tokens limited
  to some agents or labels, a limit on query load per token.

## AI module for Claude Code, step 2 of the plan: agent side (built 2026-10-19)

- A real Claude Code session (2.1.303, every content flag on, one Explore
  subagent, `cat .env`) was recorded through a local capture and is kept,
  scrubbed, as `internal/otlp/testdata/claude_code/` (protojson).
- What it sends: the event name as the body (no change needed), `team`
  and every resource attribute copied onto points and events, about 17
  labels per metric point including `session_id` and four account ids,
  `prompt.id` and the interaction's trace id on every event, `agent_id`
  on subagent spans, and a tool's output as a `tool.output` span event.
  With `OTEL_LOG_TOOL_CONTENT` the output of `cat .env` arrived in clear.
- `otlp.metrics.drop_labels` (a map, merged across profiles): labels left
  out of every OTLP point; delta points that then coincide are added up.
- `redact` (`internal/redact`): built-in rules for keys, tokens, private
  keys, passwords in URLs and values named password/secret/token/api_key,
  on unless `builtin: false`; `rules` merge by name. Applied on the agent
  to every log line from every source (message and fields, not stream
  labels) and to the attributes and events of stored spans.
- Spans of `claude-code` / `claude-code-desktop` are not counted into
  `genai_*`: Claude Code reports its usage itself, and its spans carry
  model names without `gen_ai.usage.*` tokens.
- Verified live: the masked `.env` line in VictoriaTraces, no session or
  account labels on `claude_code_token_usage_total`, no new `genai_*`
  samples from Claude Code.
- Why desktop-app sessions did not export (found 2026-10-19, Claude Code
  2.1.299 and 2.1.303): telemetry `env` from a project's
  `.claude/settings.local.json` is obeyed only by interactive terminal
  sessions; `claude -p` and the desktop app (which runs Claude Code
  without a terminal, `--setting-sources=user,project,local`) ignore it,
  also in a trusted folder. The same env in `~/.claude/settings.json` or
  `--settings` exports from both. The desktop app sets
  `OTEL_SERVICE_NAME=claude-code-desktop` and its own
  `OTEL_RESOURCE_ATTRIBUTES`, which wins over one from settings, so
  `team` has to come from the agent's labels there. Confirmed with real
  desktop sessions after putting the env in `~/.claude/settings.json`
  and restarting the app: events and metrics arrive as
  `claude-code-desktop`. Seen there besides the known events:
  `hook_execution_start`/`_complete` and `retention_sweep`.

## AI module for Claude Code, step 3: the integration (built 2026-10-19)

- `ai_module_claude` (`internal/fleet/integrations/ai_module_claude.yaml`,
  example profile `configs/profiles/ai-module-claude.yaml`,
  `docs/claude-code.md`): detects the `claude` process, opens OTLP on
  the agent and drops the session and account labels; rules
  ClaudeCodeOverBudget (metrics), ClaudeCodeRunawaySession and
  ClaudeCodeApiErrors (logs); dashboard "Claude Code"; six saved queries.
- Found on the way and fixed:
  - Integration parameters never reached rules: `${...}` stayed in the
    expressions, so GpuHot and GpuIdle could never have worked. Rules are
    filled now, with the parameters of the highest-priority profile that
    switches the integration on (rules run once per server).
  - A sum sent as differences was written once per report, so the store
    had single samples and `rate()` was wrong (1.5 USD/h for 0.007 USD).
    The agent now writes a 0 when such a counter first appears and repeats
    its running total every 15 s for an hour after the last report.
  - Dashboard tables kept one result of a LogsQL query with several
    (`count() as calls, avg(ms) as avg_ms`); each now gets a column. This
    also fixes the HAProxy "slowest paths" table.
- Verified live on the Mac (agent and server native, stores in the
  vigil-test VM): detection, every dashboard and saved query accepted by
  its store, all three rules healthy, ClaudeCodeOverBudget fired with a
  profile's `daily_budget`, spend from metrics equal to the sum of the
  events' `cost_usd`, the dashboard checked in the browser.

## AI module for Claude Code, step 4: the Sessions page (built 2026-10-19)

- `internal/ui/static/js/sessions.js`, `#/sessions`: in the menu while an
  integration named `ai_module_*` is switched on. The list is LogsQL
  stats over `claude_code.api_request` (plus prompt and error counts) by
  session; a session's page reads its events (without the startup noise:
  plugin, MCP, settings, raw body and hook events) and groups them by
  `prompt_id`, with cost by part (main, each subagent, helper calls) and
  a line per event when a prompt is opened. A prompt links to its trace
  (the existing waterfall). No new server endpoint.
- Found and fixed: an OTLP log attribute with the name of a stream label
  was lost (Claude Code's `tool_decision` says who decided in `source`,
  which `source=otlp` overwrote). The agent keeps such an attribute as
  `attr_<name>`; the dashboard's "Refused tool calls" uses `attr_source`.
- Verified in the browser against the local capture (nine sessions,
  desktop and terminal): list, a session with an Explore subagent, its
  event lines, the trace link.
- Not built: colouring the trace by `agent_id`, searching sessions by
  prompt text, a session's tokens over time.

## AI module for Claude Code, step 5: audit trail from hooks (built 2026-10-19)

- `vigil claude-hook` (`cmd/vigil/claudehook.go`, `internal/claudehook`):
  a Claude Code command hook that sends one OTLP log line per call to the
  local agent (`service="claude-code-hook"`, `claude_code.hook.<Hook>`):
  session, prompt, cwd, OS account, subagent, tool and its command /
  file / pattern, sizes, errors, reasons. Tool output is never sent;
  prompt text and subagent instructions only with `-content` (telemetry
  cuts the instructions off, the hook has them whole). Prints nothing,
  always exits 0 (hook output reaches the model for some events, exit 2
  blocks a prompt), 500 ms timeout; about 80 ms a call.
- The fixture is every hook call of one real run, scrubbed
  (`internal/claudehook/testdata/hooks.jsonl`).
- The dashboard gained three audit panels and a saved query; the
  Sessions page shows hook lines in time order with Claude Code's events,
  takes a prompt's text from the hook when telemetry did not send it, and
  shows a length where Claude Code sent `<REDACTED>`.
- Verified live with `claude -p --settings` registering the hook on nine
  events: all 12 calls stored, the `.env` value absent, the session page
  showing who ran what where.
- Not built: a way to tell that hooks were removed from a machine (the
  absence of lines is the only sign); PreToolUse (it would sit in the
  path of every call).

## All AI costs in one metric (built 2026-10-24, uncommitted)

- `ai_cost_usd_per_minute{source, billing, owner, model, agent, tool}`:
  one sample a minute, each the money spent in that minute, so a range is
  `sum_over_time`. Written by recording rules: the server's `ai_costs`
  group (`internal/server/cost_rules.yaml`, applications from `genai_*`
  and `costs.tokens`, only while that list has entries), a `costs` group
  in `ai_module_claude` and in `gpu`. Anyone can add a source with a rule
  of their own (docs/finops.md).
- Counters go in as `increase(...[1m])`. A first version used
  `rate(...[5m]) * 60` and counted short-lived series up to twice on the
  trial (0.0164 against 0.0083 USD); `increase[1m]` summed minute by minute
  matched `increase` over the range exactly.
- Replaced 2026-12-25: `increase[1m]` charged a small total again after
  every gap in the samples (VictoriaMetrics finds no value before the
  window and takes the series for one that rose from zero), which about
  doubled Claude Code's cost for a laptop that sleeps. The rules now take
  the last value minus the last one before the minute, up to 7 days back;
  new or restarted counters count from zero. Minutes recorded before the
  fix keep their wrong values. SLOs had the same fault (tested: after 15
  minutes without samples 3 old errors counted again and the 900 requests
  of the gap were lost) and got their own form of the fix, `rose` in
  `internal/slo/slo.go`: one day back, and `increase[1m]` for a counter
  with nothing before it, because an exporter's counter can be in the
  millions when it is first collected and must not count as new.
- `ai_module_claude` has a `billing` parameter, `api` (default) or
  `subscription`; subscription use is shown apart, as API-equivalent.
- The AI costs dashboard has an "All AI" section on top (billed, per day,
  subscriptions at API prices, unpriced count, cost per hour by source,
  by who and by model); the application and GPU panels stay below.
- Also fixed: the profile dialog hung when a profile reached no agents
  (`/api/v1/fleet/match` sent `agents: null`).
- Verified on the trial with real Claude Code data. Not verified: the
  application and GPU rules against real priced data (the trial has no
  `costs` prices and no GPU).

## Incidents and the briefing index (built 2026-10-24, uncommitted)

Step 1 of the Home page plan in direction.md.

- `internal/incidents`: every firing alert in the embedded Alertmanager
  (rule alerts and security detections both end up there) is a signal;
  `alerting.Alertmanager.Active` lists them with whether a silence covers
  each, plus the number of silences in effect. Key: kind, resource and
  alertname plus a hash of all labels, so two alerts that differ in any
  label are two incidents. Kinds: `host_down` (alertname HostDown),
  `security` (label source=security), `alert`. Resource from labels:
  container, probe, pod, agent, service, in that order.
- Lifecycle in SQLite (`incidents`, `incident_events`, `briefing_seen`):
  resolved one minute after the signal is gone, reopened as the same
  incident within 30 minutes, acknowledged by an admin with a comment
  until resolved. A failed read of the alerts resolves nothing. A
  `host_down` incident is the parent of the same agent's other open
  incidents. Resolved incidents are pruned after 30 days. For 3 minutes
  after the server starts nothing is resolved: Alertmanager keeps no
  alerts across a restart and rules resend theirs only when they next run,
  so before this every deploy resolved and reopened all incidents (seen on
  the trial). A rule group with an interval above 3 minutes would still
  flap once per restart.
- `internal/server/briefing.go`: a pass every 15 s; `GET /api/v1/briefing`
  (open with children, resolved in 24 h, `since` from the caller's marker,
  coverage: agents reporting, rules failing, silences, the last pass),
  `POST /api/v1/briefing/seen`, `GET /api/v1/incidents[/{id}]`,
  `POST /api/v1/incidents/{id}/ack`.
- Also a parent resource: a HAProxy server (`backend:<agent>/<proxy>/<server>`)
  hangs under its backend's incident; nesting goes to any depth, a down
  host still comes first.

## Home page (built 2026-10-24, uncommitted)

Step 2 of the plan. `#/home` is the first page (`home.js`), docs/home.md.

- Greeting, "since you last looked" with Mark as seen, coverage badges,
  Needs attention (ranked, nested, "I'm on it" with a note for admins,
  links to logs / capture / site checks, silenced behind a toggle, an
  explicit "nothing needs attention"), Coming up, AI spend (24 h against a
  usual day, subscription apart, unpriced count; 30-day and 365-day totals), alerts that keep coming
  back (5+ firings in a week, median duration, no threshold suggested),
  resolved in 24 h, an incident history dialog. Refreshes every 30 s.
- Forecasts (`internal/forecast`, `internal/server/forecasts.go`, every
  10 min): disk time-to-full from 7 days of free space at 30-minute steps;
  Theil-Sen slope (median of pairwise slopes, thinned to 200 points);
  restart after a lasting rise (median of the next 6 samples above the
  previous 6 by 2% of the size or 256 MB; a spike that comes back down is
  not one); at least 72 h since then; the last 24 h and the whole must
  give times to full within a factor of 3; shown within 30 days, "soon"
  within 7; filesystems under 1 GB and pseudo file systems left out.
  Certificates expiring in 14-30 days; agents limited in the last hour.
- AI spend: a 1-minute loop over `ai_cost_usd_per_minute`; absent when
  nothing writes it. The 30- and 365-day totals are read every 15 min
  (a year of per-minute samples) with the first sample's date, so a
  store keeping 30 days (the default) shows "since <date>" for the year. Noisy alerts from `incident_events`.
- Verified in the browser against a local server with alerts posted into
  its Alertmanager (no stores there): ranking, nesting, acknowledge,
  history, silenced toggle, "some forecasts could not be made". The
  forecast math is tested on synthetic series only; not yet against a
  filesystem that really fills.
- Not built: AI budget burn (there is no budget setting), memory and other
  trends as watch items, grading of security findings, ownership.

## AI explanations of incidents (built 2026-10-24, uncommitted)

Step 3 of the Home page plan.

- `internal/ai`: a `Provider` interface (system prompt, one user message,
  a JSON Schema; returns JSON and token usage) and the Anthropic client on
  the official Go SDK (`anthropic-sdk-go`): structured outputs through
  `output_config.format` (current models reject forced tool use), effort
  from the config, the system prompt cached, the server-side refusal
  fallback (`fallbacks: "default"`) on the models that take it.
  `option.WithoutEnvironmentDefaults()`: an `ANTHROPIC_API_KEY`,
  `ANTHROPIC_BASE_URL` or credential profile in the server's environment
  is ignored (the SDK reads them by default; found by its own warning in a
  test). The key file is read on every call.
- Config `ai:` (provider, model default claude-opus-5-5, effort default
  low, api_key_file, base_url, data, monthly_budget). Refused at load
  without a budget, or when the model has no price in `costs.tokens`.
- `internal/server/evidence.go`: the bundle by incident kind (incident,
  history, other open incidents of the host, the alert rule, the agent,
  profile changes in the 6 h before, metric summaries of the hour before
  per kind, detections without command lines, log excerpts only with
  `data: [logs]`); every text masked again (the agent's built-in rules and
  e-mail addresses); 4 000 characters per item, 24 000 per bundle.
- `internal/server/explain.go`: table `explanations` (the evidence as
  sent, answer, model, tokens, cost, latency, verdict); preview, explain
  (admin), list, verdict (anyone), `GET /api/v1/ai`, `PUT
  /api/v1/ai/paused` (setting `ai_paused`). Claims citing ids that were
  not sent are marked unsupported, uncited ones interpretation. Budget per
  calendar month (UTC) from stored costs. Cost into the metric as
  `vigil_ai_cost_total{model}` (written with the price series) and the
  `ai_costs` rule `source="vigil"`.
- Home page: Explain per incident (admins), the preview of what would be
  sent, the answer with evidence that opens on a click, verdict with a
  note, AI status and Pause.
- Verified: unit and server tests against a fake Messages API, and in the
  browser against a local fake API (preview, send, the unsupported-claim
  mark, cost, verdict). Never run against the real API: no key on the
  trial yet.
- Not built: explanations made by themselves when an incident starts,
  the staged-incident evaluation set, other providers, an outbound preview
  for metadata-only installs that differs from the stored record.

## Scrape tokens from a file (built 2026-10-24, uncommitted)

- `bearer_token_file` on a static scrape job: the agent reads the token
  from a file on its own host at every scrape (`internal/scrape`), so the
  token never passes through the server or a profile and a new one needs
  no restart. One of `bearer_token`, `bearer_token_file`, `basic_auth`.
  First used on the trial for an application whose metrics need a token.

## Separate binaries (built 2026-10-25, merged)

Steps 2 and 3 of the Foundations build order in direction.md.

- `vigil-agent` (agent, `enroll`, `events`, `claude-hook`, `version`; with
  no subcommand it runs the agent), `vigil-server`, `vigil-relay`, each in
  `cmd/` with its commands in `internal/cli/{agentcli,servercli,relaycli}`.
  `vigil` keeps `apply` and `tracegen` (`internal/cli/opscli`) and, for one
  release, every old subcommand, logging a warning (`claude-hook` silently).
- One version for all: `internal/version.Version`, set with `-X`.
- The leak: `inventory` imported `fleet` for one struct, which pulled the
  rule engine and Alertmanager (with an AWS SDK and Kafka) into the agent.
  `Inventory` is now in `internal/model`. linux/amd64 stripped: agent 21.0
  MB (26.5 with the leak), relay 7.7, server 49.9, `vigil` 51.1.
- Guards: `internal/depcheck` and a test in `cmd/vigil-agent` and
  `cmd/vigil-relay` that fail on server packages and libraries
  (`go list -deps`); `make size` checks the agent (23 MB) and relay (9 MB)
  budgets, and CI runs it.
- Dockerfile targets `agent`, `server`, `relay`, and `all` (the default,
  the old image). `deploy/` and the docs use the new binaries; Install has
  "From `vigil` to the separate binaries".
- Verified in the vigil-test VM: all four image targets build; the compose
  stack runs the `server` target; on the Mac a `vigil-agent` direct, one
  through `vigil-relay` (shown with its `via`) and an old `vigil agent`
  (with the warning) all report and send host metrics; `vigil-agent enroll`
  enrols against it; the docs anchor resolves and the served `fleet.js`
  carries the new commands (the Fleet page itself was not opened signed in).
- On the trial since 2026-10-25 (server, host agent, OTLP gateway). Agent
  memory (`vigil_agent_memory_bytes`, average over an hour): host agent 45
  MB against 60–66 MB with `vigil agent` the day before, gateway 28 MB
  against 43–47 MB.
- The home agents moved the same day: two run `vigil-agent`; a NixOS host
  runs the new `vigil agent` (with the warning) until its own NixOS config
  points at `vigil-agent`, as `deploy/vigil-agent.nix` does.
- gRPC out of the agent (2026-10-25, uncommitted): the generated OTLP
  collector packages, which bring grpc and grpc-gateway only for their
  service stubs, are replaced by `internal/otlpwire` (the three export
  requests as field 1 lists, byte-identical to the generated types, tested
  both ways). Agent 21.0 → 15.6 MB, idle memory with OTLP on 27.3 → 25.1 MB
  (macOS); `cmd/vigil-agent`'s guard now also forbids grpc, grpc-gateway and
  the collector packages; the agent's size budget is 17 MB. What remains of
  genproto is two message packages cel-go needs.

## Context and Explain for a log line (built 2026-10-25, merged)

- Explore → Logs, an opened line: **Context** (everyone) and **Explain…**
  (admins, with `ai` set up). `internal/server/logcontext.go`: `POST
  /api/v1/loglines/context` with the line as the store returned it (needs
  `_time`, `agent`, `_stream_id`). Lines like it: same source (container,
  pod, unit or app, else the stream) matching `linePattern` (the Go twin of
  `suggestPattern` in explore.js, tested to agree), counted 1 h / 24 h /
  7 d by agent with first and last; 10 lines before and after in the
  stream; ±10 min on the host: agent starts (`vigil_agent_start_time_seconds`
  every 15 s), container stops and starts, restarts, OOM kills, profile
  changes; the agent's incidents open then (`Tracker.Around`); notes for
  "says error but level is info", "only one in 7 days", "the agent started
  N s before/after".
- `internal/server/logexplain.go`: the context becomes the bundle (the line
  and its neighbours as class logs, the rest metadata; the pattern is the
  line's text, so it is withheld too without `data: [logs]`); its own
  prompt and schema with `assessment` (harmless, needs_attention,
  unknown). Refused (409) without `data: [logs]`. Cached by agent, source,
  pattern and day (`explanations.subject = log:<hash>`, a column added
  then): a second ask returns the stored answer at no cost; `again` makes a
  new one. The shared steps of incident Explain moved into `explain()`,
  `aiReady()` and `explanations()`.
- Found while building: the trial's "error" in dockerd's `request cancelled
  by client … broken pipe` (status 499, level info) was the agent being
  restarted mid-request by a deploy; once in 7 days.
- Verified: server tests with fake stores and a fake model API (context,
  notes, cache, refusal, nothing sent without logs); in the browser against
  a local server with the test VM's stores, an agent tailing a file and a
  fake model API: the panel, the preview, the answer, the cache (one call
  for two asks), a verdict, Explain again. Not against the real API.

## Secrets from OpenBao or Vault (built 2026-10-25, merged)

- `internal/secrets`: an OpenBao/Vault client (AppRole or token login,
  renewal at a third of the token's life, a new AppRole login at its
  maximum, `lookup-self`; KV v1 or v2 told by `sys/internal/ui/mounts`;
  read, `LIST`, `sys/capabilities-self`; values cached 5 min in memory, the
  last good value given while the store fails) and `Sealer` (AES-256-GCM
  with `data_dir/secrets.key`, made 0600 on first save, bound to a label).
- `internal/server/secrets.go`: settings `secret_store` (address, CA,
  namespace, auth, role_id, auth mount, KV mount), `secret_store_cred`
  (the secret_id or token, sealed), `secret_refs` (use → path and field).
  Admin API under `/api/v1/secrets`; saving or removing the store asks for
  the password again (the admin token for a token sign-in), and the saved
  credential is reused only for the same address, login and CA. No API
  answers with a value: found, version, last four characters. `vaultLoop`
  every minute: `vigil_secret_store_up`,
  `vigil_secret_store_token_expiry_seconds{renewable}`; built-in alerts
  SecretStoreDown and SecretStoreLoginExpiring.
- The first use is the AI key: `ai.api_key_file` is optional now; without
  it the key comes from the use `ai_api_key`. `ai.Provider` gained
  `Verify` (lists models, no cost) and takes a `KeyFunc`.
- UI: Secrets (admins): the store card with Test (KV version, policies,
  token life, may list / write / read each chosen path), Test and save,
  Remove; the table of uses with Choose… (picks from the mount's list when
  allowed) and Test (found, version, …last4, provider accepted). Docs:
  docs/secrets.md (what to create in OpenBao), API, metrics.
- Verified: unit tests against a fake OpenBao (renew, re-login, last good,
  KV1, capabilities, list, sealer), a server test (nothing in clear in any
  data file, credential not reused for another address, Explain with the
  store's key, survives a restart, remove), and in the browser against a
  real OpenBao 2.4.1 dev server in the test VM: set up, test, choose,
  provider accepted; sealed: reported down with OpenBao's reason, the key
  still served from memory; after a restart while sealed the key is
  missing (documented); unsealed: recovered by itself.
- Not built: writing values from vigil (since built for the SMTP password
  and the contacts' secrets), the receivers' tokens from the store (built
  2026-12-11, see below), a server audit log entry for the changes (only the server log).
- On the trial since 2026-10-25: the key is read from an OpenBao that was
  already there, over a network shared with vigil's server only; Explain on
  a log line ran there against the real API (about 3,200 tokens, 2.5 cents,
  8 s; asked again, answered from the cache).

## Time range picker (2026-10-25, merged)

- `internal/ui/static/js/timerange.js` (`TimeRange`, `RANGES` moved there):
  one picker for Explore (Metrics, Logs, Log volume), dashboards, Services
  and Sessions. Quick ranges with a search; absolute From-To through the
  browser's `datetime-local` (local time zone, shown); the last five
  absolute ranges in localStorage (`vigil.recentRanges`); « and » shift by
  the range's length, − doubles it; a range reaching now becomes the
  matching quick range again. The URL keeps `from`/`to` or `last` as
  before. Opens leftwards near the right edge, as a fixed panel under
  700 px. Checked in the browser against a local server (no stores: another
  project's Podman machine was running, so vigil-test could not start), and
  by the user on the trial.

## Docker log streams that stall (2026-10-25, merged)

- Seen on the trial: after the host agent started during a deploy (Docker
  was rebuilding and recreating the server and gateway containers), all 53
  container log streams sat 16 minutes with nothing from Docker (a SIGQUIT
  goroutine dump: every stream in IO wait), while journald kept flowing; a
  restart resumed from the positions and lost nothing.
- `internal/logs/docker.go`: a watchdog per stream closes it after `Idle`
  (10 min) without a line; the next scan (`Rescan`, 10 s) reopens it from
  its position. A container first seen without a position now remembers
  the time it was opened, so reopening a quiet one never starts at its
  first line. Test `TestDockerStalledStreamIsReopened` (fails without the
  watchdog). On the trial host agent since 13:21 UTC.

## Hosts that sleep (2026-10-25)

- Docs (Alerts): a laptop agent pages on every lid close, so the rule file
  can carry an alert named HostDown (it replaces the built-in one) that
  leaves out agents whose `vigil_agent_info` had `role="workstation"` in the
  last week, plus WorkstationSilent after 72 h. `vigil_agent_up` carries
  only `agent`, hence the join on the agent's own info series. On the trial
  in its rule file since 2026-10-25 (the Mac had come and gone 19 times in
  a week).

## Toolchain and version in the interface (2026-10-26)

- `go.mod` pins the toolchain (go1.26.10 then; go1.27.3 since 2026-11-02), and `x/net` and the OpenTelemetry
  trace exporters moved to their current releases. `govulncheck ./...`
  reports nothing our code calls; run it before each release. CI takes the
  toolchain from `go.mod`. A local Go newer than the pin is used as it is
  (`GOTOOLCHAIN=auto`), so builds meant to match CI set
  `GOTOOLCHAIN=go1.26.10`.
- `/api/v1/me` carries the server's `version` (signed-in callers only), and
  the sidebar shows it under the user and role.

## Boop integration, first part (built 2026-10-29, uncommitted)

Against Boop's observability contract v1 (Boop Jump repository,
`docs/observability.md`); see direction.md "Boop integration".

- **`exported_agent`:** a scraped or OTLP series' own `agent` label is
  renamed by the agent before sending (`exportAgentLabel` in
  `internal/agent/agent.go`); the server's `extra_label` had overwritten
  it, folding every Boop Jump agent of a scrape into one series. A log
  line's `agent` field or stream label is kept as `exported_agent` by the
  server (`forwardLogs`) instead of being dropped.
- **OTLP tokens and TLS** (`internal/otlp/auth.go`): `otlp.tokens_file`
  ("name token" lines, re-read on change every 5 s at most, a broken file
  keeps the old tokens, none means nobody in), 401 without a token;
  `emitter=<name>` as a stream label on logs and a label on metrics, a
  sender's own `emitter` kept as `attr_emitter` / `exported_emitter`;
  `otlp.tls.cert_file`/`key_file`, re-read on change. Spans get no emitter.
- **Integrations** `boop` (Boop /metrics and tenant export, audit-event
  rules pinned by `event_agents` + `emitters` + `service_instance`,
  tenant_ref check, break-glass, the shadow-access rule),
  `boop_jump_gateway`, `boop_jump_agent` (Boop's alert names; counters as
  differences with `offset`, not `increase()`), and `sshd` (journald unit
  templates for ssh/sshd units, an anchored pattern giving `ssh_*` fields;
  not detected, since sshd is everywhere). Test data copied from Boop Jump
  into `internal/fleet/testdata/boop/`; `boop_test.go` checks every metric
  name against the contract and classifies the contract's real sshd lines
  with the rule's own conditions.
- **Shadow access:** `SshLoginNotThroughBoopJump` on `_msg:~"^Accepted "`
  under an sshd unit on `guarded_agents`, unless key type `-CERT`, the
  Key ID grammar and `ssh_ca_fp` (the line's last field) equal to
  `tenant_ca` all hold. Unparsed Accepted lines count as not Jump. No
  serial check (a log rule cannot compute it).
- Verified live in the Lima host (Ubuntu 24.04, OpenSSH 9.6): a test CA
  and a rogue CA trusted by sshd, a certificate with the contract's Key ID,
  a plain key, `logger -t sshd` spoofs; Boop's endpoints played by the
  contract's fixtures; the contract's OTLP requests and attack cases sent
  with and without tokens. Jump logins never alerted; plain-key, rogue-CA
  and Lima's own logins did; spoofs stayed under `session-N.scope`;
  forged instance id, other token and wrong tenant raised their alerts;
  three Boop agents stayed three series. All four dashboards checked in
  the browser. Not tried against a real Boop or Jump.
- Found on the way: `increase()` on a counter seen for the first time
  fired `BoopEventsDropped` from a static fixture; the Lima Ansible role
  still installed the old `vigil` binary for a unit that runs
  `vigil-agent` (fixed in the git-ignored tools).
- **Map panel** (`type: map`, `internal/ui/static/js/map.js`): queries
  are nodes (`node` + `tier`, optional `name`, `group`, warn/crit), links
  (`from` + `to`, `live` animates a value above zero) or details (`of`);
  a node is label name + value; colour = worst of node and details; up to
  20 queries, 300 nodes; SVG columns by tier, groups, hover card with
  `columns` labels. Shown to admins only (the interface hides it; the
  series stay queryable). The panel form keeps a map's queries untouched.
  `TestBuiltinIntegrationDashboards` now checks every integration's
  dashboard against `parseDashboard` (the map's 14 queries passed the
  integration tests while the server would have refused them). Checked in
  the browser: layout, colours, live links, hover card, a viewer's note,
  editing a map in the form.
- An alert in the rule file now replaces an integration's alert of the
  same name (it did only for built-in rules; integrations were replaced
  only by group name, so the trial's copy of Boop's rules would have
  doubled every Boop alert). `internal/server/integrations.go`, tested in
  `TestIntegrationsAndDetection`.
- Not built: session markers, the request-access link, `host_id`,
  seq-gap and duplicate detection, the 4 KiB record limit, roles (RBAC).

## SLOs, step 1 of slo.md (built 2026-10-30)

- `internal/slo`: the SLO document (strict YAML, name, objective, window
  default 30d, labels, indicator `probe`, `span` or `ratio`) and what it
  compiles into: a rule group `slo:<name>` recording
  `slo_good_per_minute`, `slo_total_per_minute` and `slo_objective`.
  `ratio` takes series selectors, not expressions; vigil wraps them in
  `sum(increase(...[1m]))`. A span `latency_below` must be a bucket bound.
  Not built: `latency_below` for probes (the spec had it as optional),
  the `slo_version` label on the series.
- Server (`internal/server/slos.go`): tables `slos` and `slo_versions`
  with a `tenant` column ("default"), `/api/v1/slos` (viewers read, admins
  save and delete), a save is checked by running its queries in the
  metric store and warns when there were no events in the last hour; an
  identical document is not a new version. The groups run next to the
  rule file (`applyRules`); a rule-file group of the same name wins.
- `vigil apply` reads `DIR/slos/*.yaml`. A directory without profile files
  no longer prunes profiles (it deleted all of the test host's when
  applying a directory of SLOs only; restored from their versions).
- **Aligned rule groups** (`rules.Group.Delay`, not in the file format):
  found live, recording "the last minute" at `now` counted a minute two
  or three times, because every save restarts the rules and a restarted
  rule evaluates at once; and VictoriaMetrics hides its last 30 s. Such a
  group now evaluates each whole interval once, at its end, `Delay` (90 s
  for SLOs) after it ended, catches up to 30 missed intervals, and keeps
  the last one in the alert-state table across restarts.
  The same double counting hit `ai_cost_usd_per_minute` (server,
  `gpu`, `ai_module_*`): fixed the same day by `alignPerMinute`
  (`internal/server/integrations.go`), which aligns every group, the rule
  file's included, whose interval is 1m and whose rules all record
  `*_per_minute`; `TestCostGroupsAligned` fails if a cost group stops
  qualifying. Verified on the Lima host with a rule-file group saved three
  times: one sample per whole minute, sum equal to the raw data, while an
  unaligned copy got two samples 15 s apart after each save. Not run
  against real cost data (the capture setup needs the `vigil-test` Podman
  machine). Spend recorded before this, on the trial too, can be too
  high.
- Verified on the Lima host against VictoriaMetrics v1.153: two probe
  SLOs and one ratio SLO over real counters; the recorded sums equal the
  raw data over the same minutes exactly (26/26 checks, 405,145 bytes),
  one sample per minute through saves and a profile outage. A span SLO's
  queries are accepted by the store, but no spans were sent: `vigil
  tracegen` has no way to pass an OTLP token, and the test agent requires
  one.
- Next: step 2 of slo.md (burn-rate alerts, `min_events`, incidents of
  kind `slo`): built 2026-10-31, below.

## SLOs, step 2 of slo.md: alerts (built 2026-10-31)

- `SLO.AlertGroup` (`internal/slo/slo.go`): a group `slo:<name>:alerts`
  next to the recording one, not aligned. `SLOBurnFast` (critical; 1h/5m
  and 6h/30m) and `SLOBurnSlow` (warning; 1d/2h and 3d/6h), rate =
  spend × window ÷ long window (14.4, 6, 3, 1 for 30 days), the pairs of
  one alert joined with `or`; `SLOBudgetExhausted` (warning) for rolling
  windows. `alerting: {page, ticket, min_events}` (default 10 events an
  hour over the long window, not for probe SLOs). A save warns when a
  pair can never fire (rate × budget ≥ 1) and for a calendar month.
- Found live and fixed before it shipped: an alert read the newest minute
  while only its total was visible (74.8 % for 7.7 %), so alerts read the
  minutes with `offset 2m`; and new SLOs paged off a few minutes of data
  (8 checks after a server restart), so a burn alert needs ¾ of its long
  window counted and `SLOBudgetExhausted` ¼ of the SLO's window
  (`tfirst_over_time`, MetricsQL). Alerts now lag events by about 4 min.
- Incidents: kind `slo` (alertname `SLO*` with an `slo` label), resource
  `slo:<name>`; Home links to the burn rate over three days.
- `vigil tracegen -token` / `-token-file` (a file with the token, or an
  agent's tokens_file); first live span SLOs with it.
- Verified on the Lima host (receiver `none`): four SLOs with demo traces
  and probes; `frontend-availability` (~8.7 % errors at 99.9 %) and
  `body-broken` paged at 09:08, 46 min after they were saved; `health-ok`
  and `catalog-fast` (burn 1.2) did not; the page's burn rate 86.95
  against 86.80 from the raw span counters.
- Not built: SLA reports (step 4), linking an SLO incident to the alert
  that causes it.

## SLOs, step 3 of slo.md: the page (built 2026-10-31)

- `#/slos` (`internal/ui/static/js/slos.js`), in the menu for admins and
  for everyone once an SLO exists: objective, achieved, budget left (bar),
  burn rate 1h, coverage, firing alerts; a filter above three SLOs. New
  SLO (YAML editor with a template; a name already taken is refused in
  the page, because a PUT replaces).
- An SLO's page: achieved, budget left (and bad events still allowed),
  burn rates 1h/6h/1d/3d (red above the alert's rate), coverage; budget
  left over the window against a line spent evenly, bad share and events
  per 1 h (3 h above ten days); for span SLOs the operations with bad
  events in the last day (`SLO.OperationsQueries`); incidents in the
  window (`Tracker.OfResource`), silences on `slo=<name>`, history with
  show and restore, the generated rules. Edit and delete for admins.
- Figures from the server: `GET /api/v1/slos?status=1` and the status in
  `GET /api/v1/slos/{name}` (`slo_status.go`): four queries per window
  length plus eight for the burn windows, by `slo`, whatever the number of
  SLOs, read `slo.ReadOffset` (2 min) back like the alerts. Coverage is
  minutes recorded ÷ minutes since the first one in the window.
- Range queries for the charts start on a multiple of the step: the store
  evaluates at start + k·step, and an unaligned start put every point in
  an empty bucket (seen on the Lima host: charts empty).
- Home: "Coming up" item `slo_budget` (budget left under 25 %, above 0;
  a calendar month only with more than a week to go; warning under 10 %),
  with a `link` to the SLO's page; SLO incidents link to it too.
- Starter dashboard `slos` (table over 30 days, bad share, burn rate,
  events); rows only for SLOs whose objective is still recorded.
- Checked in the browser on the Lima host: list, page, charts, edit with a
  warning, new (and the duplicate refused), delete, restore, Home item,
  viewer (no edit buttons), phone width.
- Not built: version changes marked on the charts, deploy markers (after
  DORA), filter by exact label.

## SLOs, step 4 of slo.md: SLA reports (built 2026-10-31)

- `GET /api/v1/slos/report?period=2026-10|2026-Q4[&format=csv]`
  (`internal/server/slo_reports.go`), last month without a period;
  `GET /api/v1/slos/reports` lists the stored ones. Viewers and `vgr_`
  tokens read them. SLO names `report` and `reports` are refused (they
  are API paths next to `/api/v1/slos/{name}`).
- Per SLO: objective (the SLO's now; `objective_changed` when the
  recorded `slo_objective` varied in the period), good, total, bad,
  achieved, met, budget used, coverage over the whole period, when it
  started counting, the worst UTC day (days that ended; a range query
  with step 1d from midnight), and its incidents (`OfResource`, clipped
  to the period). An SLO with no recorded minute in the period is left out.
- Stored once in `slo_reports` (tenant, period; `INSERT OR IGNORE`, the
  first stored wins) when the period ended at least 10 min ago and the
  report has an SLO in it: an empty one might come from a store that
  answered nothing for a while. `sloReportLoop` stores last month's and
  last quarter's within an hour after they end (only up to 7 days after,
  so a server started much later does not make a report from leftovers).
- Page `#/slos/~report/<period>` (Reports on the SLOs page and on an
  SLO's page): table, incidents per SLO, CSV, Print or PDF; `@media
  print` in app.css hides the menu and buttons and prints dark on white.
- Checked on the Lima host: October (not final) against the step 3
  figures, CSV, the period picker, September (empty, now not stored),
  the print rules applied on screen.
- Not built: a report per SLO, service credits (out of scope by design).

## SLOs, step 5 of slo.md: templates (built 2026-10-31)

- `fleet.SLOTemplate` (`internal/fleet/slotemplate.go`): `id`, `title`,
  `description`, `each: {match, label}`, `name` and `doc` with
  `${label}`. Integrations ship them under `slos:` (HAProxy:
  `backend-errors`, 5xx share per `proxy`); vigil's own are in
  `internal/server/slo_templates.yaml` (each check; each traced service,
  errors and 500 ms latency).
- `GET /api/v1/slos/templates` (admins; `slo_templates.go`): for each
  template, the label's values that reported in the last day
  (`group by (label) (last_over_time(match[1d]))`), at most 50, values
  limited to `[A-Za-z0-9_.:/@-]` so they cannot change the YAML or the
  queries; each filled document must parse, `exists` when the name is
  taken. `templates` is a reserved SLO name.
- SLOs page: **From a template** (admins) lists the offers; Use opens the
  New SLO editor with the document. Nothing is made by itself.
- nginx has no template: status codes only in its logs, SLOs read metrics
  (a logs indicator is step 6).
- Tests fill every shipped template with a plain and an awkward value
  (`TestSLOTemplatesParse`). Checked on the Lima host: offers for 10
  checks and 4 services, one saved, then shown as exists. HAProxy's
  template is checked only by the test (no HAProxy on the Lima host).

## One ledger of AI calls (built 2026-10-31)

Step 1 of "Views from a prompt" in direction.md; useful on its own.

- `internal/server/aicalls.go`: table `ai_calls` (created, user, tool,
  subject, provider, model, prompt version, usage, cost, latency, error),
  one row for every request to the model, failed ones included.
  `callAI` sends and records; Explain (incidents and log lines) goes
  through it and links its explanation by `explanations.call`. The
  explanation keeps its own copy of model, usage and cost for its page.
- The monthly budget (`aiState`), `aiReady` and `vigil_ai_cost_total` read
  `ai_calls`. Explanations made before the ledger get their calls at start
  (`backfillAICalls`, once), so the month's spend does not drop.
- `vigil_ai_cost_total{model}` stays as it was for Explain, so its counter
  continues as the same series; other tools will add `tool`. The `ai_costs`
  rule sums by `model, tool` and sets `tool="explain"` where it is empty.
- The pause message and the Home status say "AI", not "AI explanations".
- Not yet: a call is recorded after it returns, so two at once can both
  pass the budget check; a row before sending is for when drafts come.

## Views from a prompt, first release (built 2026-10-31)

Steps 2 to 6 of "Views from a prompt" in direction.md, on the ledger above.

- `internal/server/views.go`: drafts (`view_drafts`, per admin, kept a day
  after the last change) and the audit of each turn (`view_turns`: what
  was sent besides the catalog, the catalog's fingerprint, the answer, the
  refusal, `saved_as`; kept 30 days). Routes under `/api/v1/views`, all
  admin. One turn in flight per admin, two on the server.
- The model answers in a JSON Schema of the dashboard format: timeseries,
  stat, table, logs; source metrics or logs. `checkView`: at most 8
  panels, 3 queries each, 16 in all, no variables or maps, range
  selectors up to 1d, `| stats` only where it belongs, no `_time:` in
  LogsQL, then `parseDashboard`. Sizes and limits are clamped rather than
  refused. A refused answer leaves the draft and goes to the next turn as
  `<earlier_answer_refused>`.
- Hosts: words of the request that equal an agent id (any case) become
  `@h1`…; the model must write them as a whole quoted value of an exact
  matcher (`agent="@h1"`, `agent:="@h1"`), `fillHosts` writes the id in.
  No other lookup; no label values are listed.
- Query check (`checkViewQueries`): every query once at now over the last
  hour, 4 at a time, 5 s each, through the server's own helpers (not the
  public proxies): ok, no_data, invalid, slow, too_large (over 500
  series), unavailable. LogsQL stats get `_time:3600s` in front. Run again
  on Save, which refuses while one fails (no_data is fine).
- Catalog (`views_catalog.go`): docs/metrics.md, five sections of
  docs/explore.md, and the queries of the starter dashboards and of the
  built-in integrations in use; about 30 KB, in the system prompt so the
  provider caches it; shown by **What is sent**.
- UI: `internal/ui/static/js/views.js` on Home (admins, AI set up): ask,
  draft drawn with the dashboards' `PanelBody` over the last hour, check
  badges, the queries under each panel, what changed, drafts list, Cancel
  (AbortController), Save dialog that opens the new dashboard.
- Verified: `TestViews` (fake Messages API and stores: reference written
  in, widened reference refused, refusal told next turn, invalid query
  marked, stale revision 409, Save refused then saved, ledger spend) and
  `TestCheckView`; in the browser against a local server with a fake
  model and stores: ask, change, What is sent, Save. Not yet against the
  real model: the trial has the key, the owner tests there.
- Not built: the evaluation set against the real model (direction.md),
  variables, maps, picking among several matching hosts, a row in the
  ledger before the call (two admins at once can pass the budget check
  together).

## Agentic plan, first slice: vigil's part (built 2026-11-01, uncommitted)

The first slice of [agentic.md](agentic.md).

- **Evidence grants** (`internal/server/evidencegrants.go`, table
  `evidence_grants`): `POST /api/v1/evidence-grants` with an incident id or
  one alert's labels (the incident is found by the key `FromAlert` makes,
  `Tracker.ByKey`), a purpose and a TTL of 1–60 minutes (30 by default);
  returns a `vge_…` token once. `GET /api/v1/evidence` with that token
  returns the incident and the Explain bundle (masked, logs only if
  `ai.data` allows), at most 20 reads (429 after). Accepted nowhere else.
  Issued by an admin or by an **issuer token**: `api_tokens.scope`
  (`read` by default, `issue`), a principal that `require` refuses
  everywhere. Admins list and end grants on the Users page. Every issue,
  read and revocation is logged. Incidents resolved more than a day ago
  get no grant.
- **The server traces itself** (`internal/server/tracing.go`,
  `internal/cli/servercli/tracing.go`): off unless
  `OTEL_EXPORTER_OTLP_ENDPOINT` (or `…_TRACES_ENDPOINT`) is set; then a
  server span per request under `/api/`, `/alertmanager/`, `/select/`,
  child of an incoming `traceparent`, named after the mux pattern, with
  only method, route and status (no address, user agent, path or query;
  why: privacy, decisions in agentic.md). Agents' pushes make no spans.
  Written by hand rather than with otelhttp so exactly those attributes
  go out. The SDK was already in the server through Alertmanager.
- **Guides**: `docs/apm-python.md`, `docs/apm-go.md`.
- Verified: unit tests (grants: scopes, lookup by labels, masking, read
  cap, revocation; spans: route name, parent, attributes, no spans for
  pushes); a local server with a test alert: an issuer token found the
  incident from the alert's labels, the grant read the bundle (logs
  withheld); the Users page in the browser (scope column, grants list,
  the scope choice in the new-token dialog); the server's spans arrived at
  a local OTLP receiver with route names and nothing else.
- Not verified: the Python guide against a real service (Boop Core's
  instrumentation will be the first); a `traceparent` from a real caller
  end to end (covered by the unit test only); the trial server.
- Not built: spans for the server's outgoing calls (stores, AI provider),
  trace ids in the server's own log lines.

## Service map and notification delivery (built 2026-11-01, uncommitted to GitHub)

Items 1 and 2 of [gaps.md](gaps.md)'s order.

- **Service map** (`services.js` `mapModel`, `ServiceMap`; Services → Map):
  nodes from the Services list, edges from
  `traces_service_calls_total{service, peer}` (every call) plus the trace
  store's Jaeger dependencies for service pairs the counts lack (stored
  traces only). Columns by call depth (BFS from services nobody calls;
  every service called by another counts as a cycle and starts at 0),
  peers that are not services last. Drawn by the Map panel, which gained
  `as` (a link's ends are nodes under one label), `weight` (thickness),
  link colours from warn/crit, a `title` per link and `onPick`.
- Seen on the trial: VictoriaTraces' dependencies answer is empty, so
  service-to-service edges there need `peer.service` on client spans; the
  trial's one traced service calls PostgreSQL and Redis.
- **Delivery** (`alerting/deliveries.go`): the existing `recording`
  wrapper counts every send per receiver, integration and index, with the
  last error (URLs cut to their host, then the redact rules). API
  `GET /api/v1/alerting/deliveries` (admin), Alerts → Contacts & routing →
  Delivery, metric `vigil_notifications_total{…, result}` every 30 s,
  built-in rule `NotificationsFailing`. Alertmanager itself already
  writes `<redacted>` for receiver URLs in its errors.
- Verified: unit tests (a working and a 4xx webhook, error cleaning);
  both views in the browser against stand-in stores and a dead webhook;
  on the trial the two real contacts listed as working after the deploy.
- Not built: delivery counts survive a restart; per-message history.

## Did a change help? (built 2026-11-01, uncommitted to GitHub)

Item 3 of [agentic.md](agentic.md)'s "Then" ("Verification").

- `internal/server/verify.go`, `GET /api/v1/verify` (viewer):
  `service` or `slo`, `at` (Unix seconds), `window` 5m–2h (15m). Fixed
  queries at `at` and `at+window` over `[window]`: entry-span requests,
  failed share, 95th percentile; for an SLO the share of bad events from
  its recorded minutes (read `slo.ReadOffset` late). Worse/better: failures
  +1 point and doubled; latency +50 ms and ×1.5; requests that stop are
  worse; under 20 requests a side or under 5 minutes since: not enough
  data; a window not yet passed shrinks both sides. Names go in quoted
  (`strconv.Quote`).
- Service page: "Did a change help?" form.
- Verified: unit tests against a stand-in store (each verdict, shrinking,
  quoting); the form in the browser; on the trial a 1 h comparison of the
  real `webapi` (no change).
- Not built: reachable with an evidence grant (a workroom run would need
  it), markers of the changes themselves (they wait for Boop's work events
  or the change ledger), a check that load moved too.

## AI cost per service, trace and work item (built 2026-11-01, uncommitted to GitHub)

Item 4 of [agentic.md](agentic.md)'s "Then".

- **Service:** Services list column and a line on the service page from
  `ai_cost_usd_per_minute{source="application", owner=<service>}`.
- **Trace / work item:** `internal/server/spancost.go`,
  `GET /api/v1/costs/spans?trace=|work_item=` (viewer): one LogsQL
  `stats by (response model, request model)` over the trace store, summing
  the token fields (newest name first per kind), priced with `tokenPrice`.
  A work item is `work_item.key` on the span or the resource (the name is
  ours; Boop's contract v2 would use it). The trace page shows the trace's
  model calls and, when a span carries a key, the item's last week.
  `storeQuery` (evidence.go) now runs LogsQL against any store.
- **Agent:** spans that report tokens are always stored, whatever the
  sample share (`observeGenAI` returns whether it saw tokens). Needs the
  agents upgraded; the trial's agents are not.
- Verified: unit tests (pricing, unpriced model, old token names, query
  shape, the sampling test); against a real VictoriaTraces in the
  vigil-test machine with `vigil tracegen` and sample 0: the model span
  was kept, its cost right to the token, the work-item query accepted;
  the three views in the browser.
- Found on the way: port 4318 on the developer's own machine is a real
  agent; a first tracegen run there sent 33 demo traces to the trial
  (services frontend, catalog, orders, payments, assistant).
  Live tests must use another OTLP port. Their 384 metric series were deleted the same
  day (owner's go); the few demo spans stay in the trace store until it
  ages them out.

## First slice, end to end (2026-11-01)

- Evidence grants got `reads` (1–20, column `max_uses`); Boop Chat asks for
  one read and five minutes.
- Ran for real on the Mac: a local vigil with a firing ContainerDown, a
  local Boop Chat with the project connected to it (issuer token), a dev
  runner with real Codex on a scratch repository. The alert webhook opened
  the incident, 🔎 Investigate got a grant (1 of 1 reads used, purpose
  "SHOP-1 investigation"), the read-only run answered from the evidence and
  the repository, and the answer was accepted onto the incident's
  timeline. The Boop side is described in Boop's own notes.

## Work events from Boop on the charts (built 2026-11-02, uncommitted to GitHub)

Step 1 of agentic.md's "Then". Boop's side is in Boop's notes
(design-work-events-2026-11-02).

- `otlp.logs.drop_attributes` (config `OTLP.Logs`, `Receiver.DropAttributes`,
  checked in `convertLogs` by stored name). The `boop` integration drops
  `actor_ref` and `approver_ref`; the `sshd` integration's redaction rule
  `boop_jump_person` masks the Key ID's person part (`boop-jump:v1:masked:`),
  and the shadow-access rule accepts that form. Checked in
  `TestBoopShadowAccess` with the integration's own redaction.
- `GET /api/v1/markers` (`markers.go`): `service` (Boop's `item_service`),
  `work_item`, or `incident` (the item whose `boop.investigation.started`
  carries that `vigil_incident`). One LogsQL query of the marker events,
  newest 500, titles made from bounded fields, vigil's profile versions
  added for a service; cached 20 s per query and 20-second range bucket.
- UI: `Chart` takes `markers` and `onMarker` (lines and flags in uPlot's
  draw hook); the service page draws them on both charts, lists them, and a
  click runs "Did a change help?" at the marker's time; the SLO page draws
  those of its service; an incident shows "In Boop: KEY" with its events.
- Found live: a log's `service` stream label is the resource's
  `service.name`, so an attribute named `service` is stored as
  `attr_service`; the contract uses `item_service` / `item_source`.
- Verified: unit tests; live with real VictoriaLogs and `vigil tracegen`
  (Chat-shaped events from the contract's fixture through an agent with the
  drop setting): no actor_ref stored, markers by service and by incident,
  drawn on `orders`, a click ran the check.

## Client certificates for OTLP senders (first build, 2026-11-02)

Design and review in `identity.md`.
- `internal/pki/sign.go`: signs from a CSR (signature checked, P-256 only,
  everything else in it ignored); client certificates carry exactly one URI
  SAN `vigil://client/<name>?epoch=<n>`, ClientAuth only; serving
  certificates ServerAuth for the approved names; 7 days, NotBefore 5 min
  back.
- Server (`internal/server/identity.go`): tables `identities` and
  `identity_certs`; admin `GET/PUT/DELETE /api/v1/identities[/{name}]`,
  `POST …/revoke` (epoch + 1, revoked); agents with their own per-agent
  token: `POST /api/v1/identity/sign`, `GET /api/v1/identity/state`
  (current epochs of client names, the CA). The shared ingest token is
  refused there.
- Agent (`internal/agent/identity.go`): one keeper for `identity.clients`
  (agent's own file only, outside the inline Collection, absolute paths)
  for as long as the agent runs, one per collection config for the OTLP
  endpoint (`otlp.tls.from_server`, `client_certs`). Every minute: state,
  then renew what is missing, past half-life or at an old epoch. Atomic
  writes, no symlinks, directory must exist; the spool keeps the endpoint's
  certificate and the last state, so a restart without the server keeps
  working.
- OTLP endpoint (`internal/otlp`): `authenticate` replaces `requireToken`;
  certificate name = emitter, epoch checked per request (a revoked
  keep-alive connection stops at its next request), token and certificate
  must agree.
- Boop Chat's emitter: `--otlp-ca-file/--otlp-cert-file/--otlp-key-file`,
  rebuilt when a file's size or time changes, old client kept while new
  files do not load.
- An endpoint's certificate is also renewed when its approved names change:
  `/api/v1/identity/state` lists the names of the endpoints the asking agent
  may hold (only those), and the keeper compares them with the
  certificate's DNS names and addresses.
- Boop Jump's gateway and agent (same flags) and Core (`BOOP_OTLP_CA_FILE`,
  `_CERT_FILE`, `_KEY_FILE`) likewise. Python 3.13's strict verification
  wants an Authority Key Identifier in the leaf: vigil's certificates have
  one (Go sets it from the CA's Subject Key Identifier).
- `vigil identity list|approve|revoke|delete` (internal/cli/opscli) and
  Fleet → Identities (admins; approve, edit, approve again, revoke, delete).
- Not built: the trust bundle for CA rotation, agents' own certificates.
- Verified: unit tests (pki, server API, agent keeper against a fake
  server, receiver over real TLS with current/old/unknown epochs, token
  mismatch, revoke on an open connection; Chat emitter with a renewed
  certificate).

## Long-term history store (built 2026-11-04, uncommitted)

- `storage.history_url`: a second VictoriaMetrics with a long retention.
  Rule groups with `store: history` (rules.Group.Store) query the main
  store and write there (`Backend.Record(ctx, store, samples)`); they hold
  recording rules only. The server makes them aligned (5 min late) and
  gives them a Backfill: on the first run (no mark yet) an aligned group
  starts that long ago, 90 days or 2200 intervals, whichever is shorter.
- Built-in rollups (`internal/server/history_rules.yaml`, added only with
  a history store): `ai_cost_usd_per_hour`, `slo_{good,total}_per_hour`,
  `host_{cpu,memory}_used_percent_1h`, `host_filesystem_used_percent_1h`,
  `probe_success_ratio_1h`.
- `/api/v1/history/{query,query_range,series,labels}` proxies to it (404
  with a hint when not set); panels with `"source": "history"`; the AI
  costs dashboard has two History panels; ranges 30d, 90d, 1y.
- Home's 30-day and year totals use the history (hourly sums up to its
  last hour + the main store's minutes after) when it reaches further back.
- Verified locally: backfill of 20 days of test cost in seconds (480 hours,
  sums match the main store), Home and the AI costs dashboard over a year
  in the browser with older data only in the history.
- Not built: the history in Explore; rollups of logs (the archive's job).

## Boop is Portun: integrations renamed (2026-11-11)

Boop renamed itself Portun on 2026-11-07 with a clean break (only
`portun_*` metrics, `portun.*` events, `portun.audit`, `portun-jump:v1:`
Key IDs). The integrations, their tests and test data (still byte for byte
Portun Jump's `testdata/o11y/v1/`), the markers, the docs page
(`/docs/portun`) and the examples were renamed the same way; the sections
above keep the old names as they were then. A profile that names `boop`,
`boop_jump_gateway` or `boop_jump_agent` is refused with the new name
(`Catalog.Missing`), since the old ones would only see nothing. Not tried
against the trial's Portun yet: the trial wires Portun by hand (jobs
`portun`, `portun-chat`, `portun-jump-gateway`), so it can move to the
integrations once this is released. Portun Chat's metrics (`portun-chat`
job) have no integration.

## Contacts can be tested (built 2026-11-11)

Step 1 of a plan reviewed with Codex (receiver secrets from the secret
store, tests, routing history); the order is in direction.md.
- `internal/alerting`: `compile` (config → routing tree and receivers'
  integrations, nothing started) is shared by `Apply`, `SendTest` and
  `Route`. `SendTest` sends a `VigilTest` (severity info, says who) through
  one integration, past routing, grouping, inhibition and silences; with
  the saved config it goes through the wrapped integration, so it counts in
  Delivery; with an unsaved config nothing is recorded. Errors go through
  `cleanError` (host only). One test per integration every 10 s.
  `Route` runs `dispatch.Route.Match` on given labels (saved or unsaved
  config), with group_by, waits, time intervals, integrations, and whether a
  silence mutes the labels now; inhibition is not considered.
  `Deliveries` lists every integration in use, zeros before the first send.
- Server: `POST /api/v1/alerting/test`, `POST /api/v1/alerting/route`
  (`contacts.go`, admin), logged without values.
- UI: Send test per Delivery row; "Who would be told" panel; the same in
  the YAML editor on the unsaved text (`YamlEditor` got `tools`).
- Verified: unit and server tests; in the browser against a local server
  and a local webhook sink (delivered, a refused one shows its 403 without
  the token in the path, the unsaved config's test arrived and saved
  nothing). Not tried with Telegram, Slack or mail.
- At phone width the Test column needs a sideways scroll inside its table
  (the page itself fits since 2026-11-20).

## Portun: one dashboard for the installation, Chat, newer Jump rules (built 2026-11-11)

- The `portun` integration's dashboard has a row per part (components,
  Core, access that should have ended, Jump, Chat), a versions table, the
  `portun-*` containers (running, restarts, CPU, memory) and an error-log
  panel that leaves out TLS handshake errors. Jump tiles fall back to the
  gateways' `portun_jump_agents_connected` when there is no tenant export.
- New integration `portun_chat` (job `portun-chat`, default
  `127.0.0.1:9470`): five alerts, a small dashboard. Chat is not in
  contract v1; `testdata/portun/chat-metrics.txt` holds the names from
  Chat's deploy guide and the contract test allows them.
- `portun_jump_gateway` gained Portun Jump's rules from its rule file of
  2026-11-07 (ConnectionsLimited, RecordingQuotaReached, GatewayCAExpiring,
  GatewayCARotationOpen, AgentIdentityInTwoPlaces) and panels; four metric
  names added to the contract list (Jump commit d1004a1).
- Every query was run against a real Portun install (rc.16): all valid;
  empty only where there is no tenant export or no traffic yet. The
  container names come from Portun's kit (`portun-core`, `portun-gateway`,
  …) and differ on older installs, hence `portun-.+` rather than names.

## Runtime events: resolved paths, every user change, last-thread exit (built 2026-11-12)

- `bpf/events.c`: `on_file_open` (`fentry/security_file_open`, path from
  `bpf_d_path`, O_CREAT put back from `FMODE_CREATED`), `on_commit_creds`
  (`fentry/commit_creds`, effective uid before and after), and `on_exit`
  now fires when `signal->live` is 0 (the last thread) instead of for the
  main thread. The system-call pair stays as the fallback.
- `source_linux.go`: loads `fentryProbes` or `syscallProbes` (LoadAndAssign
  loads only what the struct names), logs the mode and, on fallback, the
  reason; `VIGIL_EVENTS_PROBES=syscalls` forces the fallback.
- Live on the Lima machine `vigil-docker` (arm64, Ubuntu, Linux 6.8, no
  BPF LSM): with fentry, `cd /etc && cat passwd`, `/etc/../etc/passwd` and
  a symlink each reported `/etc/passwd`; a file made by relative name in
  `/root/.ssh/` came with `write`; `sudo` gave 501→0; a program whose main
  thread ends first gave one exit with the real code 3. The fallback saw
  none of the three opens nor the sudo change, as expected. Cost: 700 ns per
  open without the agent, +65 ns fentry, +90 ns system-call probes.
- The same on x86-64: Lima machine `vigil-x86` (QEMU, emulated, Ubuntu,
  Linux 6.8, no BPF LSM), every case alike in both modes. Under emulation
  an open is about 18 µs; fentry adds about 10%, the system-call probes
  about 14%. The test scripts are not in the repository (the leader-exit
  program: a thread that ends the process after the main thread ended).
- An hour on the production Docker host (x86-64, Debian 13, Linux 6.12),
  2026-11-12 09:21–10:23 UTC: fentry mode loaded, about 43 events/s
  (14 connect, 9.4 exec, 14.5 exit, 0.6 watched opens, 4 setuid), nothing
  lost, no detections, agent memory flat at 54–57 MiB. The agent's CPU
  rose steadily from 7% to 10% of a core at a steady event rate, where the
  three days before stayed at 5–6% in the same hours with the host as busy;
  back to 5% minutes after switching off. Not reproduced in the arm64 VM
  (30 minutes, flat at 0.5–0.7%); a profiling run on the host itself is
  under way.
- The flight recorder walked the whole aged-out part of its buffer again
  on every event: half of the monitor's CPU in the VM profile. It keeps a
  head index now (`BenchmarkRecorderAdd`: 2.8 µs → 78 ns an event at
  50/s and a 70 s window). Too small to explain the climb on its own.
- Refused opens (2026-11-12): the fentry probe did not see a user's
  denied `cat /etc/shadow` on the trial host (root's read was detected),
  because the permission check comes before `security_file_open`. Now
  `on_file_open` is `fexit/security_file_open` (only opens let through)
  and `on_open_refused` (`fexit/do_filp_open`, -EACCES/-EPERM) reports the
  given absolute name with `refused` (open_event's pad is now `err`). Live
  on both Lima machines: a user's `cat /etc/shadow` and write to
  `/etc/sudoers` came as refused, root's `cat` as a plain open, a missing
  name not at all; the fallback reports all of them unmarked.
- The same run on x86-64 showed a process's end reported twice: two
  threads that end together can both read `signal->live` as 0. `on_exit`
  now claims the process in an LRU map (`exited`, keyed by pid and the
  leader's start time, BPF_NOEXIST) first; 5 of 5 runs gave one exit. The
  QEMU machine's shared folder kept serving the old agent binary after a
  rebuild: copy it in with `limactl copy`.
- Captures page: every detection linked to the capture is marked (the page
  asks the log store for `source:security capture_id:<id>` and matches by
  type, pid and time to the millisecond), and a list narrows the events to
  Detected or Errors (refused opens, exits with a code or signal). Checked
  in the browser against a local server with a stand-in log store.
- `sudo` alone makes about 30 `setuid` events (it switches between root
  and its own users while it works); it did with the old probe too.

## Contacts checked on a schedule (built 2026-11-12)

Item 4 of "Agent sessions, context cost and alert checks" (direction.md, proposed 2026-11-12).
- `internal/alerting/checks.go`: `RunChecks` walks every integration in
  use. The check that posts nothing: Telegram `getChat` (token and chat
  read from the config or its `_file`, through the integration's
  http_config), DNS + TCP + TLS handshake for slack, webhook, discord,
  msteams(v2), mattermost (through the proxy when one is set; a templated
  URL cannot be checked), TCP to an email smarthost. Every other kind is
  `cannot_check`; after a start every row is `not_checked` until the first
  round. Neither counts as working.
- The real message (`VigilDeliveryCheck`, info) goes out when the last
  proof is older than `send_interval`. Proof is any accepted send
  (Deliveries' LastOK: alerts, tests) or the check message itself, kept in
  `<data>/alertmanager/delivery-checks.json` with when each integration was
  first seen, so a restart or an upgrade sends nothing and a new contact's
  first message is due a week later. The integration is built afresh from
  the receiver (Telegram with `disable_notifications`), so the send is
  recorded once, by `RunChecks`, and counts in Delivery. A failed one is
  retried after an hour, not at every check.
- Server: `delivery_checks.{interval,send_interval}` (15m, 168h; `0s`
  off), `checkLoop` (first round a minute after the start),
  `vigil_notification_check{…, state}` written with the delivery counts,
  built-in `NotificationCheckFailing` (failing for 20m = two checks).
- UI: Check and Proved columns in Delivery.
- Verified: unit tests (a fake Bot API and webhooks: ok, chat not found,
  refused, no silent check, the token never in an error, no message from
  the silent check, the first message only after the interval and silent,
  proof across a restart, an alert counts as proof, one retry an hour);
  live against a local server with a fake Bot API and webhooks (`interval:
  1m`, `send_interval: 3m`) and in the browser. Not tried against the real
  Telegram or Portun Chat.
- Not built: anything that tells you when the server itself is down (an
  outside check on `/healthz`, documented).

## Claude Code sessions live (built 2026-11-12)

Item 1 of the same list.
- `internal/server/agentsessions.go`: every 30 s two LogsQL queries over
  the hook's lines of the last 12 h (the newest state-changing event per
  session, and each session's newest line), worked into working, waiting,
  idle, quiet (working but silent for 10 min) or ended (kept an hour). A
  waiting event (PermissionRequest; Notification permission_prompt or
  elicitation_dialog) counts as answered once any line follows it by more
  than 2 s. `GET /api/v1/sessions/live`; for waiting sessions the metric
  `vigil_ai_session_waiting_seconds{tool, agent, session_id, os_user,
  project, waiting_for}`, and `ClaudeCodeWaitingOnYou` (severity info,
  parameter `waiting_minutes`, 10) in `ai_module_claude`.
- The hook keeps `notification_type` (its message only with `-content`);
  docs register `Notification` and `Stop` too.
- Telemetry cannot do this: it reports a permission only once decided.
- Sessions page: Live now panel on top.
- Verified: unit tests of the state rules; the panel and the API in the
  browser against a local server without stores (error shown). On the
  trial both queries are accepted by its VictoriaLogs and the rule is
  healthy; the trial's Mac has no hooks registered, so the list is empty
  there until they are.

## Context cost per tool (built 2026-11-12)

Item 2. Dashboard panels and two saved queries in `ai_module_claude`, no
server code: per tool calls, failed, empty, median, p90 and total size of
results in tokens as bytes / 4, from telemetry's `tool_result_size_bytes`
(failed and empty kept out of the sizes); files read more than once in a
session and the share of tool output that was such a re-read, from the
hook's `tool_file_path` and `tool_response_bytes`. Not built: telling cut
results apart (Claude Code does not say), and the optional limit on the
re-read share. On the trial the per-tool table gives real rows (Read's
median result is about 37k tokens there, as Claude Code reports the
size); the re-read share had to drop empty input (`filter all:>0`), which
gave NaN without hook lines.

## Likely causes on an incident (built 2026-11-12)

Item 3. `internal/server/causes.go`: fixed patterns over the explanation's
evidence bundle, built with `local` so log lines are read whatever ai.data
allows: measured signs (OOM events, memory near the limit, exit codes,
restarts, pressure, certificate days, a check's HTTP status, DNS and
connect times, profile changes) score 2–4, log words (timeouts, refused,
DNS, auth, x509, OOM, disk, crash, limits) 1 or 2 (three lines or more).
Up to five, each with what was seen (evidence id) and one check. `GET
/api/v1/incidents/{id}/causes` (viewer); the incident dialog shows them;
the explanation bundle gets them as its last item. Verified: unit test;
the dialog in the browser (empty case, no stores); on a real trial
incident. That incident showed two traps, now handled: a proxy's "SSL
handshake failure" lines are scanners, not a certificate problem (not a
pattern any more), and the host-wide error lines gathered for incidents of
no particular kind score 1 at most.

## History of the rule file and the routing config (built 2026-11-12)

Step 2 of "Contacts: secrets from the store, tests, history" in
direction.md, with the rule file added because it has the same problem.
- Table `setting_versions (key, version, doc, origin, author, time)`;
  `Store.SaveDocument` writes the setting and a version in one
  transaction, keeps the text from before the history as version 1
  (`before-history`), adds nothing when the text equals the newest, keeps
  200. `putAlerting` and `saveRules` (so also "alert from this query") use
  it; other settings still use `SetSetting`.
- `GET …/alerting/config/versions[/{n}]` admin only (the text holds webhook
  URLs and passwords), `…/rules/config/versions[/{n}]` viewer.
- UI: `YamlEditor` got `history` (list, Compare with the editor's text,
  put back; saving goes through the normal checks); `diffLines` moved to
  lib.js from fleet.js.
- Verified: store test (before-history, no duplicate, pruning), viewers
  refused the routing history; in the browser on a local server: v1 from
  before, compare showed the one changed line, put back and saved as v3.
  The rule file editor was not tried in the browser (saving it needs the
  stores).

## Other programs as agents; CPU temperature; Gaming PCs (built 2026-11-24)

- The agent protocol is a documented contract for programs other than
  vigil-agent (`docs/agent-protocol.md`). The first is GameMon, a Windows
  hardware monitor and game overlay (separate project), which enrols,
  remote-writes, sends game sessions and alerts as log lines and reports
  facts with `kind: gamemon`. The metric list was agreed with that project:
  shared names where vigil has one, `gamemon_*` for the rest.
- Fact `kind`: anything but empty or `vigil-agent` makes `Profile.Matches`
  false, so no profile, rollout or effective config waits on such an
  agent; Fleet shows the kind and "not managed" and hides Config.
- `host_cpu_temperature_celsius{cpu, sensor}` from hwmon (k10temp,
  zenpower, coretemp, cpu_thermal); per-core sensors left out on purpose.
  Tested on a fake sysfs only; no real AMD/Intel host yet.
- Integration `gaming_pc`: dashboard and rules over the agreed names. It
  has no detection (GameMon reports no inventory); a profile that names it
  switches it on, typically with `select: ['kind="gamemon"']`, which
  matches no host and only serves to install it.
- Security review of both sides (2026-11-24): log lines can no longer carry
  `source=security` (renamed `exported_source` on `/api/v1/logs`); `kind`
  must be a short lower-case name; a per-agent cap on different series an
  hour (`series_per_hour`, default 10 000 only for other kinds, because a
  Kubernetes cluster agent can need far more). The kind default guards
  against bugs, not stolen tokens, which can omit `kind`.
- Not built: GameMon's side (in its own repository).

## Runtime security, step 1: container setup (built 2026-11-21)

Step 1 of "Runtime security" in direction.md.

- `events.TypeContainer`: one event per container the agent sees running
  (all running ones at agent start, then new ones; polled every 10 s;
  a container is reported again once the agent has seen it stopped; a
  restart quicker than the poll is not reported twice). Fields
  `image`, `privileged`, `host_pid`, `host_network`, `host_ipc`, `cap_add`
  (normalised, no `CAP_`), `host_mounts`, `host_mounts_rw`,
  `runtime_socket` (a runtime socket by name, or a directory holding one:
  /run, /var/run, …/containerd, …/crio, …/podman, …/docker), `runs_as_root`,
  `read_only_root`. Rules without a summary get "{container} started from
  {image}".
- Sources (`agent/containers.go`): Docker inspect (`dockerapi.Setup`:
  Config.User/Image, HostConfig, bind Mounts) and the pod list
  (`kube.Container` gains Privileged, CapAdd, RunsAsRoot, ReadOnlyRoot,
  HostMounts from hostPath volumes; `kube.Pod` HostPID/Network/IPC).
  Kubernetes `runs_as_root` is true unless runAsNonRoot or a non-zero
  runAsUser is set (the image user is not in the spec).
- Without kernel probes (ErrUnsupported) and with Docker or pods, the
  monitor runs on container events alone; the agent still reports the
  reason on the Fleet page.
- The server stores the container fields with the detection's log line.
- Two example rules in `configs/agent.example.yaml`; the built-in pack is
  step 2.
- Live on the Lima Docker VM (arm64, 6.8) on 2026-11-21: six containers
  (plain, privileged, `--pid host --cap-add CAP_SYS_ADMIN`, docker.sock,
  `/:/host:ro`, `--user 1000 --read-only`) each reported within 15 s with
  the right fields; the privileged, socket and host-root rules fired on
  exactly theirs. The no-probes path and Kubernetes are covered by unit
  tests only. (The VM's old `boop-live` profile was renamed to the Portun
  integrations: the server refused every profile while it was stale.)

## Runtime security, step 2: built-in rule pack (built 2026-11-21)

- `internal/events/builtin_rules.yaml` (embedded): 17 rules, list and
  reasons in docs/security.md. On with `security.enabled`; config
  `builtin_rules` (default true) and `disable_rules` (names must be
  built-in ones). A configured rule of the same name replaces a built-in
  one (profiles merge `security.rules` by name, so a profile can too).
- Built-in watch paths added after the configured ones, skipping those a
  configured prefix covers, up to 16; the rest logged. `/etc/passwd` left
  out (read by every user lookup); home folders' authorized_keys not
  watched (a `/home/` prefix reports every open there).
- Container rules skip images containing `vigil-agent`.
- `configs/agent.example.yaml` no longer carries the starter rules: one
  override (shell_in_container with capture) and one custom rule.
- Engine tests turn the pack off; `builtin_test.go` checks each rule on a
  firing case and a near miss.
- Live on the Lima Docker VM (arm64, 6.8), pack only (17 rules, 8 paths):
  quiet minute 0 detections; then privileged + `/` mounted container,
  cron.d and root authorized_keys writes (tee), useradd, `sudo cat
  /etc/shadow`, a program from /tmp, a setuid bash copy run by the normal
  user (`became_root` + `run_from_temp_dir`), and in a new container a
  shell started by a shell, wget and apk: each fired its rule, and
  `cat /etc/shadow` inside a container did not. Noise found and fixed:
  apt's `_apt` sandbox taking root back (now `uid != 0`), debconf reading
  /etc/shadow, systemd's "(name)" service children. After the fixes two
  minutes with unattended-upgrade, dpkg-reconfigure and a service start:
  0 detections.
- Bug found there and fixed (`enrich.go`): an unknown cgroup was cached as
  "not a container" for good, so a container whose first process ran
  within 2 s of the last scan counted as the host for its whole life. Now
  an unknown cgroup triggers a scan, at most every 500 ms.
- Not tried: Kubernetes, a busy host (event cost of the extra paths), a
  host without eBPF.

## Runtime security, step 3: escape probes (built 2026-11-21)

- `bpf/events.c`: `on_switch_ns` (fentry switch_task_namespaces; bit sets
  of changed namespaces and of those equal to the host's, inode numbers
  from /proc/1/ns put in map `host_ns` by the loader), `on_mount` (fentry
  path_mount: source, fstype, flags, mount point's last two dentry names),
  `on_ptrace` (fexit ptrace_attach, success only), `on_module_load`
  (tp_btf module_load), `on_bpf_load` (fentry bpf_prog_load, prog_type and
  name read from the raw bpf_attr), `on_unix_connect` (fentry
  unix_stream_connect, kept only for names ending in docker/containerd/
  crio/podman .sock, abstract sockets out). Records 7–11; 10 is module or
  bpf by a kind field, 11 decodes as `connect` with `unix`.
- Loader: each escape program loaded alone (`loadOne`, a reflect-built
  struct for LoadAndAssign) with `events`, `.bss` and `host_ns` replaced,
  so they share the ring buffer and `lost`; a failure leaves that probe
  off, logged, `vigil_events_probe_up{probe}` 0.
- 8 rules added to the pack (25 in all).
- Kernel functions checked on 6.8 (Lima arm64) and 6.12 (trial host):
  all there except `commit_nsset` (inlined), hence switch_task_namespaces.
- Raw events seen live on the Lima VM: nsenter -t 1 from a privileged
  container (to_host), mount in a container, modprobe, strace, Docker
  socket from host and container. Normal noise: runc's `runc:[1:CHILD]`
  and `runc:[2:INIT]` namespaces and mounts, dockerd switching net
  namespaces on the host, runc and systemd loading BPF programs.
- Live with the agent and the pack (25 rules) on the Lima Docker VM: quiet
  minute 0 detections; all six probes `vigil_events_probe_up` 1; nsenter
  -t 1 from a privileged `--pid=host` container, mount in it, modprobe on
  the host, strace on sshd, curl to docker.sock from a container: each
  fired its rule. On the x86-64 VM (6.8, emulated) the amd64 object loaded
  every probe and reported unshare, mount, modprobe, strace.
- Gap seen: a container that lives less than the 10 s poll (`docker run
  --rm`) gets no `container` event; its processes are still seen.
- Not tried: 6.12 with these probes (functions checked there only),
  Kubernetes, the syscall fallback with them (only `module` can attach
  there), cost on a busy host.

## Runtime security, step 4: SSH alerts (built 2026-11-21)

- `internal/fleet/integrations/sshd.yaml`: `SshLoginAfterFailures`
  (critical; `count() if (...)` for failures and logins by agent and
  address over 1 h, filter, then `fields` down to one number: VictoriaLogs'
  stats_query makes a series of every stats result, and a rule with two
  would fire twice), `SshRootLogin`, `SshPasswordLogin` (warning, 10 min).
- Live on the Lima VM with real logins (sshpass, a throwaway user, root
  with a password; all reverted): the three alerts fired with the right
  summaries, one series each.
- With this the runtime security plan (direction.md) is built; vulnerabilities
  are the next plan.
- On a busy Docker host (about 60 containers, x86-64, 6.12) with the pack
  on: a dry run first (`vigil-agent events -config` with a copy of the
  host's config) showed Docker health checks tripping two rules (curl/wget
  to localhost; `sh -c` whose runc parent is gone, so parent_comm is
  empty) and, once on, a cron daemon in a container running its jobs via
  sh: all three left out in the pack. Then 0 detections, 0 lost, about 55
  events/s (12/s namespace changes from health checks), agent about 8% of
  a core. Escape probes all loaded on 6.12.
- Its first day there (2026-11-22): 47 detections from two rules, all
  routine jobs inside containers, nothing lost. shell_in_container: shells
  of anacron, logrotate's postrotate scripts and pg_dumpall's `pg_dump -V`
  (now left out in the pack), plus fail2ban's `nft` calls and logwatch in
  a mail container (host-specific, left to that host's profile).
  package_manager_in_container: the daily apt job's read-only
  `dpkg --print-foreign-architectures` and `apt-get check` (left out in
  the pack). Agent flat at about 9% of a core for the day (about 5% with
  runtime events off), at 57 events/s; it rose to about 15% only while the
  host itself went from 1.8 to 3.3 busy cores. The agent has no profiling
  endpoint, so which part of its work grows with host load is not known.
- Open, to decide after a week of the pack on that host (about
  2026-11-29): unexpected_listener fired ten times for `dockerd` opening a
  container's published low ports when the container restarted. Leaving
  `dockerd` out like `docker-proxy` would quiet it on every Docker host;
  first see how often it comes up.

## Phone width and a sticky sidebar (2026-11-20)

- The sidebar stays in place on scroll in every theme and when collapsed
  (the tempest theme and the collapsed rail had set `position: relative`
  over its `sticky`).
- At 760 px and less the shell is a block, not a grid: a bar with the
  brand, Docs and icon-only buttons (no Collapse), and the page links on a
  second row that scrolls sideways. Page tabs wrap. Checked at 375 px on
  every page with no data: none is wider than the screen. With data, wide
  tables scroll inside their panel as before.
- Not done: the page links row does not scroll the current page's link
  into view.

## Incidents, step 1: check-ins (built 2026-11-29)

Item 1 of direction.md "Incidents: heartbeats to postmortems", named
**check-ins** because "heartbeat" already means an agent's liveness here
(`heartbeat_timeout`, `heartbeatLoop`).

- `internal/server/checkins.go`: tables `checkins` (settings, token hash,
  last ping/result/done/done_result/start/duration/exit code) and
  `checkin_pings` (last 100 per check-in). `POST|GET
  /api/v1/checkins/{name}/ping` with the check-in's own bearer token only
  (never in the URL); `exit_code` or `result=ok|fail|start`; duration from
  a start within 24 h. Admin API: PUT (create returns the token once;
  update keeps it), token rotation, DELETE.
- State (`withState`): failed while the last finished run failed; else
  late after interval + grace since the last finished run (or creation);
  running after a start; new; ok. `checkinLoop` writes every state every
  30 s (0 or 1, so recovery shows at once) as
  `vigil_checkin_state{checkin, state, severity}`; built-in
  `CheckinMissed` / `CheckinFailed` take their severity from that label.
- UI: Alerts → Check-ins (list, history per check-in, create/edit dialog,
  the token once with ready curl lines). Browser-checked locally.
- Not built: check-ins from the server config or `vigil apply` (API and
  interface only); maintenance windows (step 2) will hold their alerts.

## Incidents, step 2: maintenance windows (built 2026-11-29)

- `internal/server/maintenance.go`: table `maintenance` (doc JSON,
  silence_id, occurrence start). One-off (start/end, up to 31 days) or
  weekly (days, `at`, duration up to 168h, tz; runs across midnight).
  `maintenanceLoop` (30 s, and at once after a save) keeps one
  Alertmanager silence per running occurrence through the new
  `alerting.SetSilence` / `ExpireSilence` / `SilenceActive` (silences made
  by the server, created by `maintenance:<name>`, comment "Maintenance:
  <title>"); a new occurrence's silence triggers `NotifySilence`. Edits
  update the silence; moving or deleting a window expires it.
- UI: Alerts → Maintenance. Form fields use `defaultValue`, since `value=`
  reset typed text on every re-render (the radio switch, an error); the
  check-in form had the same weakness and is fixed too.
- Incidents during a window are opened and marked silenced (existing
  behaviour), not kept from opening; the plan said "not opened".
- Not built: leaving the time out of SLO budgets and recovery numbers.

## Incidents, step 3: status page (built 2026-11-29)

- `internal/server/statuspage.go` + `status.html` (html/template, no
  script, CSP `default-src 'none'`): `/status` and `/api/v1/status`,
  public only with `public: true` in the YAML config (setting
  `status_page`). Components by alert matchers (critical firing = outage,
  other firing = degraded, silenced by a running maintenance window =
  maintenance; silenced by hand and `info` ignored). Open notices raise the
  banner (minor degraded, major outage). `statusLoop` records each day's
  worst state per component (`status_days`, ~100 days kept).
- Notices: table `status_notices`, updates newest last, resolved ones on
  the page for 7 days; authors stored, never shown.
- The test checks nothing internal (labels, matchers, alert names) reaches
  the public page or JSON.
- Decided by default while the owner was away: internal unless switched
  public; email subscriptions came later (built 2026-12-11, below).
- UI: Alerts → Status page. A test quirk to remember: scripting input and
  Save in one tick saves the old text (the handler is from the previous
  render); not a user-facing bug.

## Incidents, step 4: people on incidents (built 2026-11-29)

- `incidents`: kind `manual` (Declare: key `manual|<ns>`, resource
  `manual:<id>`, owner = declarer; Sync never resolves it), column
  `owner`, `SetOwner`, `SetSeverity`, `Note`, `ResolveManual` (manual and
  open only); events declared/owner/severity/note.
- `internal/server/incidentwork.go`: POST /api/v1/incidents and
  /{id}/owner|severity|notes|resolve (admin), GET /{id}/timeline (events +
  `configMarkers` from an hour before to the end). Acknowledge links:
  `alerting.Alertmanager.Annotate` adds `ack_url` to every alert sent
  through `Send` (rules, detections; not alerts posted to the AM API);
  HMAC-SHA256 with a per-server key in setting `ack_link_key`, claim =
  incident key from `incidents.FromAlert` + expiry (7 days, moved once a
  day so the annotation is stable). GET /ack/{token} only shows; POST with
  a name acknowledges as "<name> (via link from <addr>)".
- UI: Home → Declare incident; the incident dialog has Led by, Severity,
  Add update, Resolve (declared ones) and the Timeline.
- Not built: "escalate" in the link (needs on-call); the link appears only
  if a message template uses `{{ .Annotations.ack_url }}`, which the
  trial's Telegram template does not yet.

## Incidents, step 5: postmortem drafts (built 2026-11-29)

- `internal/server/postmortem.go`: table `postmortems` (one per incident),
  template in setting `postmortem_template` (`{{title}}`, `{{timeline}}`
  required). `incidentFacts` = facts list + timeline table (events and
  `configMarkers`). POST without AI fills the template; with AI it goes
  through `callAI` (tool `postmortem`, prompt `postmortem-v1`, schema
  `{markdown}`) with the facts, timeline and the latest explanation not
  marked wrong; "Facts recorded by vigil" appended either way. PUT saves an
  edit; `?format=md` downloads.
- UI: Postmortem section in the incident dialog.

## Incidents, step 6: service owner fields (built 2026-11-29)

- `internal/server/serviceinfo.go`: table `service_info`, in memory as
  `Server.serviceInfo` (reloaded on save and at alerting start).
  `alertAnnotations` = service fields + `ack_url`, set as
  `alerting.Alertmanager.Annotate`; the alert's own annotations win.
  Runbook must be an http(s) link (no `javascript:`). All empty deletes.
- UI: owner line under the service's name on its page, edit for admins.

## Incidents, step 7: response numbers (built 2026-11-29)

- `incidents.Tracker.StatsSince`: counts by severity and by service label
  (else resource; declared ones grouped), acknowledge and resolve times
  (nearest-rank median and p90), open, silenced, declared, came back.
  `GET /api/v1/incidents/stats?days=1..30` (incidents are kept 30 days).
- UI: "Response, last 30 days" on Home, shown once there are incidents.
- Not built: as metrics in the store (the plan said "and as metrics"); the
  API is enough for now.
- With this, items 1-7 of the incident plan are built, on branch
  `incidents/heartbeats` (7 commits after the notes), none on the trial yet.

## Ignore alerts (built 2026-11-29, asked by the owner on the trial)

- `internal/server/ignores.go`: table `ignores` (matchers, reason, author,
  silence id and end). `syncIgnores` runs with the maintenance loop: makes
  the silence (30 days, created by `ignore:<author>`, comment "Ignored until
  removed: …"), renews it when under 25 days are left, makes it again if it
  was ended by hand; NotifySilence only the first time.
- UI: Ignore next to Silence on an alert (labels prefilled without
  severity); "Ignored alerts" at the top of Silences with Stop ignoring;
  silences vigil keeps (ignore, maintenance) are marked and have no End now.
- Asked for HAProxy backends on a home host that are off on purpose,
  which the owner silenced by hand every week.

## Email from vigil (built 2026-12-01)

- `internal/mail`: plain-text mail through an SMTP relay (STARTTLS, TLS or
  none; PLAIN login, which net/smtp only sends encrypted or to localhost),
  CRLF and header injection refused, a deadline on the whole conversation.
- Email page (admins): relay, from, login, EHLO name; settings in the
  `smtp` setting. The password is the secret use `smtp_password`: typed on
  the page, vigil writes it into the store (`OpenBao.Put`, its first
  caller; default `smtp` / `password`), or an existing secret is chosen.
  Every save asks for the person's password, since a changed host would
  otherwise receive the stored login. `Server.SendMail` is what status
  page subscriptions and on-call pages will call.
- Checked with a dev Vault and a fake relay: the value lands in Vault,
  only the reference in the database, the relay gets the login.
## On-call, step 1: schedules (built 2026-12-01)

- `internal/oncall`: schedules of layers (daily/weekly by calendar days in
  the schedule's zone, so handoffs keep their local time across DST;
  every N hours by the clock), `days` to limit a layer (weekend layers),
  top layer wins, overrides on top (the newest wins). Shifts are worked
  out on demand, never stored.
- Server: tables `oncall_schedules` (doc JSON) and `oncall_overrides`
  (ended over 90 days ago pruned on insert); a copy in memory for the
  alert path; annotation `oncall` from `alertAnnotations`. Admins edit
  schedules and override anyone; viewers take over for themselves.
- UI: Alerts → On-call (now, next, 14 days, overrides, layer editor).
- Next (step 2): contact methods per user (email through the Email
  settings, Telegram) and paging the person on call; step 3: escalation
  with the acknowledge link's "escalate".

## On-call, step 2: paging (built 2026-12-01)

- Schedule `page` (warning/critical) and `page_since` (set by the server
  when paging is switched on, so already firing alerts never page).
- `user_contacts` (email, Telegram chat id) per user; `oncall_pages` keyed
  by schedule + labels + start, so each firing pages once; nothing
  delivered is retried for ten minutes after the alert started, then
  recorded. `pagingLoop` every 30 s groups a person's new alerts into one
  message. Email via `SendMail`, Telegram via the bot token in the secret
  store (`telegram_bot_token`); errors drop the URL (it holds the token).
- Checked locally with a dev Vault, a fake relay and a fake Bot API: test
  page, a critical alert paged once, a warning not.
- Next (step 3): escalation (the next layer or person when nobody
  acknowledges within N minutes), "escalate" in the acknowledge link;
  later calls (an own PBX/WebRTC idea in gaps.md).

## On-call, step 3: escalation (built 2026-12-01)

- Schedule `escalation` {after minutes, users, schedule, repeat 0-5}; needs
  `page`. Each level is a row in `oncall_pages` under the first page's key
  plus `|esc<level>`; due `after` minutes after the previous one while the
  incident (incidents.FromAlert key) has no `AckBy`.
- The acknowledge page shows Escalate when a schedule escalates one of the
  incident's alerts; it records `oncall_escalate_now` and runs a look at
  once (`pageMu` keeps the loop and the click from sending twice); a
  request newer than the last level sends the next one even if
  acknowledged.
- Pages fill `ack_url`/`oncall` for alerts posted to the Alertmanager API,
  which the server never annotated.
- Checked locally: Escalate on the ack page paged the backup person on a
  fake Bot API at once; the timed levels in the test.
## Status page: groups and match_any (built 2026-12-01)

- Components get `group` (a heading on /status, in file order) and
  `match_any` (more matcher sets; an alert matching all of any one set
  counts). Asked when the trial's services were put on the page: each is
  seen through its HAProxy backend, its containers, its scrape job or
  probe and its own alerts, which share no label.
- `internal: true` components only for signed-in users (public page, its
  JSON and its banner leave them out); `noindex` on the page. Asked so a
  public page does not point attackers at the secret store, the edge or
  the server.
- The trial's page (16 components in four groups) lives with the
  deployment, not here.

## Rule backtest (built 2026-12-02)

- `POST /api/v1/rules/backtest` (viewer): one range query at the group's
  interval over 1 to 168 hours, then `rules.Backtest` replays the rule
  through `ruleState.update`, the code the manager runs, so `for`,
  `keep_firing_for` and label clashes behave as live. Chosen over a copy
  of the state machine so the two cannot drift apart.
- At most 10,080 steps (a week at one minute); a longer range raises the
  step and says `coarse`. At most 2,000 series; 200 firings listed.
- Reports firings (labels, pending, started, ended, lasted, peak),
  `blips` (met but not for `for`: what `for` kept quiet), totals.
- UI: Backtest on each metric alert in Alerts → Rules (dialog where the
  expression and `for` can be changed, nothing saved) and under the
  expression in Explore's alert form. `RuleStatus` carries
  `keepFiringFor` for it.
- Not built: log rules (a `_time:5m` window slides per evaluation; a
  stats range query over the log store gives fixed buckets instead),
  silences, maintenance windows and ignores in the replay.
- Checked against VictoriaMetrics in the Lima VM with three days of
  synthetic data: counts for no `for`, 5m and 30m matched the pattern.

## Single sign-on (built 2026-12-11)

- `internal/oidc`: a generic OpenID Connect client (discovery cached an
  hour, keys refetched for an unknown key id at most once a minute, code
  flow with PKCE S256, ID token and back-channel logout token checks) on
  `golang-jwt/jwt/v5`. `internal/oidc/oidctest` is a fake provider the
  tests sign in through.
- Server (`sso.go`): settings in the settings table (`sso`), the client
  secret in the secret store (use `oidc_client_secret`). Users get an
  `sso` column (issuer + subject) and sessions `sso_sid` and `created`.
  The role is set from the groups claim at every sign-in; SSO sessions last
  24 h. The callback answers with a page that moves on to `/`, because a
  SameSite=Strict cookie set on a cross-site redirect is not sent with it.
- Never the only way in: saving needs an admin with a password, sign-in
  stops without one, and `lastAdmin` counts only password admins.
  Changes asked of an SSO admin are confirmed by a sign-in in the last
  10 minutes instead of a password.
- Not built: RP-initiated logout, roles other than admin/viewer, provider
  tokens for the API/CLI, roles granted for a time.
- Tested against the fake provider only; no real provider registration
  yet (the trial's provider has no client and no groups for vigil).
## Alert batch: conditions and calibration (built 2026-12-11)

- Explore's alert form (`saved.js`, `metricExpr`) has a kind of
  condition: the value, against last week (`Q > k * (Q offset 1w)`,
  `<`, or `abs(...)` for either way), no data (`absent_over_time`, a
  subquery `[w:]` for anything but a bare selector) and a series that
  stops (`present_over_time(Q[6h]) unless present_over_time(Q[w])`).
  MetricsQL takes `offset` and subqueries after any expression. Log rules
  got "fewer than": `stats count()` returns a row with 0 when nothing
  matches, so "fewer than 1" fires on silence. All checked against
  VictoriaMetrics and VictoriaLogs in the Lima VM.
- Calibration (`calibration.go`, `calibration.js`, Alerts → Calibration):
  one range query of `ALERTS` (step 1m up to 7d, coarser for 30d, at
  most 20,000 series), per alert a timeline of pending/firing, then per
  rule firings, flaps (< 5m, only counted at a 1m step, verdict only for
  metric rules), blips, share, median, last firing, and verdicts. Rules
  come from the manager, so built-in ones are included.
- Not built: whether a firing was acknowledged or silenced (incidents
  have that), and suggestions with numbers (e.g. "a `for` of 10m would
  have kept 8 of 12 quiet"), which a backtest per rule could give.
## Live tail keeps going (built 2026-12-11)

- Cause: asked for gzip (browsers always ask, and the reverse proxy passed
  it on), VictoriaLogs' tail sends nothing, not even headers, until a line
  matches. And the server's 10-minute WriteTimeout ended every tail.
- `logtail.go`: `/api/v1/logs/tail` streams the store's tail itself, asks
  for `identity`, lifts the write deadline (ResponseController), sends
  `\n` after 15 s quiet, ends after an hour. `/select/logsql/tail` (for
  Grafana) gets the same without the empty lines.
- Page (`explore.js`): reconnects with backoff 1 s to 30 s, `start_offset`
  = time since the last line + 5 s (at most 5 min), skips lines it has by
  `_time`/`_stream_id`/`_msg`. The store's tail skips lines that arrive
  late with older times (agents' queues after a server restart), so 20 s
  after a reconnect it queries the gap and merges what was missed.
- Checked in the Lima VM: a quiet tail stays open with keep-alives; across
  a vigil-server restart, lines from before, during and after all showed,
  once each.
## Apdex and endpoint impact (built 2026-12-11)

- `GET /api/v1/apdex` (`internal/server/apdex.go`): Apdex per service over
  `start`..`end`, or with `?service=` that service and each of its request
  operations (server and consumer spans) with Apdex, rate, errors, average,
  time spent and impact (share of the service's duration sum), sorted by
  impact. Two queries for all services, four for one; none depends on T, so
  every service is scored with its own T from the same answers.
- Satisfied/tolerating come from `traces_span_duration_seconds_bucket`
  with `status="ok"` only, the total from `traces_spans_total` (all
  statuses): failed requests are frustrated. T or 4T between bucket bounds
  is interpolated linearly (as histogram_quantile does) and flagged
  `interpolated`; 25 ms, 250 ms and 2.5 s are exact. Default T 500 ms.
- T per service: `apdex_ms` in `service_info` (new column), set with the
  owner fields (PUT replaces all four; 1..7500 ms so 4T stays within 30 s).
- UI (`services.js`): Apdex column in the Services list, score + band +
  counts above the operations table, Impact (bar + %) and Apdex columns,
  sorted by impact (click Per second / Impact to switch), Apdex T in the
  owner form.
- Checked against VictoriaMetrics with synthetic `apdextest_` series (the
  same queries with the prefix put in): numbers as worked out by hand.
- Not built: T per operation, Apdex over time (a chart), Apdex in SLOs or
  alert rules.
## Unusual Claude Code sessions (built 2026-12-11)

- `internal/server/sessionoutliers.go`: per session over 30 days of
  Claude Code events (LogsQL stats over `api_request`, plus counts of
  `tool_result` and `user_prompt`): cost, tokens, API calls, tool calls,
  prompts, length. Unusual in a measure = above the p95 and at least 2x
  the median ("times the usual" = value / median). Fewer than 20 sessions:
  nothing is unusual. The read is cached 10 minutes.
  `GET /api/v1/sessions/outliers?from&to&days`.
- From the logs, not metrics, because `session_id` is dropped from Claude
  Code's metrics on purpose. So the window is as long as log retention
  (14 days in the test VM).
- Every minute while a session is going (an API call in the last 15 min),
  the server writes `vigil_ai_session_cost_usd{tool, agent, session_id,
  user_email}` and `vigil_ai_session_cost_p95_usd{tool}`; rule
  `ClaudeCodeSessionCostOutlier` in `ai_module_claude` (ratio >
  `outlier_factor`, default 2). Same pattern as ClaudeCodeWaitingOnYou.
  The 30-day read runs only while a session is going.
- Sessions page: "Unusual sessions" panel, an "unusual Nx" badge, an
  "Only unusual" filter; a session's page says in what it is unusual.
- Verified against the test VM with synthetic sessions
  (`service="claude-code-outliertest"`, session ids `outliertest*`): the
  API listed the costly, long and running ones; the server's writes (marked
  `outliertest="1"` through a proxy) were in VictoriaMetrics and the rule's
  expression gave the expected ratio there.
- Not built: comparing within a person or project only (all sessions are
  one population), a session's cost so far beyond 24 hours (the live read
  covers a day), anything for tools other than Claude Code.
## Status page email subscriptions (built 2026-12-11)

- `internal/server/statussubs.go`. Form at the bottom of `/status` (email,
  optional components), offered only when the page is public, the Email
  settings exist and `external_url` is set. Decided: an internal page
  offers no form and sends nothing (its readers are signed in; a mail
  would carry its state to an unchecked address); subscribers are kept.
- Double opt-in without storing the unconfirmed: the confirmation link
  carries address + components (signed, 48 h; key in setting
  `status_mail_key`, separate from the ack key so one token kind cannot
  pass for the other). `signLink`/`readLink` are now shared with the ack
  links. GET on a link shows a button, POST acts (scanners fetch links);
  unsubscribe links never expire and take RFC 8058 one-click POSTs.
- `statusMailLoop` (30 s) compares the public `statusView` (no copy of the
  state logic) with what subscribers last heard (setting
  `status_mail_seen`; the first look and every look while internal only
  record). Mailed: to outage/degraded, back to operational from those,
  notices new or with more updates. Hold 2 min (a blip that undoes itself
  is not mailed; changes in the window share one mail), at least 5 min
  between update mails. Internal components never mailed.
- Tables `status_subscribers` (confirmed only; cap 5,000) and
  `status_mail_outbox` (retries 1 m, 5 m, 15 m, 1 h, 3 h, then dropped and
  logged). A subscribe kicks the loop to send the confirmation at once.
- Limits: 10 subscribes/hour per client address (429), 3 confirmations a
  day per address and 300/hour in all (silently not sent: same answer),
  so nobody learns whether an address is subscribed. Logs mask addresses.
- `mail.Message.Headers` (validated; compose's own headers refused) for
  `List-Unsubscribe` and `List-Unsubscribe-Post`.
- UI: Alerts → Status page → Email subscribers (admins): count, queued,
  last error, Remove. Test `statussubs_test.go` with the fake relay;
  checked locally with a Python fake relay and a real alert end to end.
- Not built: a per-subscriber language or digest choice, changing one's
  components without subscribing again (subscribing again replaces them),
  bounce handling, mails for maintenance windows.
## Alert contacts' secrets from the secret store (built 2026-12-11)

Steps 3-5 of "Contacts: secrets from the store, tests, history" in
direction.md, in one change.
- Syntax: any field Alertmanager types as secret (`Secret`, `SecretURL`,
  `SecretTemplateURL`, found by reflection over `config.Config`, so per
  struct: a Slack `api_url` is secret, a Telegram one is not) can be
  written `<field>_secret: path#field`. `internal/alerting/secretrefs.go`:
  `SecretFields` (location such as `receivers/0/telegram_configs/0/bot_token`,
  receiver, integration, index, line, ref), `Resolve` (values into a
  yaml.v3 copy; an integration without a value is left out, a global field
  dropped; text without references returned untouched), `SetSecretRef`
  (edits only the one line, verified by reading the token back; block
  scalars, tags and anchors refused).
- Server (`contactsecrets.go`): values in memory only (`contactSecrets`);
  `applyAlerting` strict on save (fresh reads, refuses missing; 409 with no
  store), lenient at start and in the reload. `startContacts`: a config
  that does not build with what was read runs with all referencing
  integrations left out rather than stopping the server. `refreshContacts`
  from `vaultLoop` each minute: fresh `OpenBao.Read` (new, past the cache,
  fails with the store), re-apply only when a value changed; a value that
  breaks the config is not applied. Errors have the values replaced by
  `<secret>`. Gauges `vigil_contact_secrets_unreadable` (store answered,
  secret not given) and `vigil_contact_integrations_left_out`; built-in
  alerts ContactSecretUnreadable and ContactLeftOut. Test and Who would be
  told resolve unsaved text too. Store removal refused while referenced.
- `GET/PUT /api/v1/alerting/secrets` (admin; PUT asks the password, takes
  the config's digest): move / write / choose, default ref
  `alerts/<receiver>#<integration>_<field>`; `Store.SaveDocumentScrubbed`
  replaces a moved value in every kept version (`secure_delete` on, WAL
  truncated), unless the text still holds it elsewhere or it is under 8
  characters.
- UI: Alerts → Contacts & routing → Secrets in contacts (table, Move to
  the store… / Change… dialog like Email's), YAML editor help mentions the
  syntax.
- Verified: unit tests (fields by type, resolve, left out, one-line edits,
  refused forms), `OpenBao.Read`, a server test with a fake OpenBao and a
  webhook sink (move, history and every data file without the value,
  status shows `<secret>`, rotation, store down, restart while down,
  write, choose, dangling refused, removal refused). By hand against a
  local Vault dev server and the test VM's stores: move of a webhook URL
  and a Telegram token, test sends with the store's values, rotation
  picked up by the next tick, sealed + restart → both left out and the
  gauge at 2, unsealed → put back within a minute. Not looked at in a
  browser yet.
- Not built: a form for common contacts (step 6), keeping values across a
  restart while the store is down (by design), an audit log entry beyond
  the server log, backups made before a move keep the value.
## Error tracking (built 2026-12-11)

Item 4 of gaps.md's second comparison.

- `internal/errtrack`: pure parsing and fingerprints. `Parse` reads Go
  panics (first goroutine only), Python tracebacks (chained: all frames,
  the last exception's type), JVM stacks (`at x.y(Z.java:1)`, `Caused by`
  as a frame) and JavaScript stacks (`at fn (file:l:c)`). Frames are the
  function and the file's base name with all digits, addresses and bundle
  hashes taken out; recursion repeats collapse. The fingerprint is a hash
  of service + language + type + frames; without a stack, service + type +
  `Template(first line)` (uuids, hex, numbers, quoted values, paths, URLs,
  e-mails replaced). The message never counts when there is a stack.
- `internal/server/errors.go`: `errorLoop` every minute reads, per origin
  (logs; traces when `storage.traces_url` is set), the window from its
  saved position to now − 30 s (first pass 1 h back, after a stop at most
  24 h) with `| sort by (_time) | limit max_lines`; a full page means a
  burst: the rest of the window is counted (`stats count()`) as skipped
  and passed over, so the scan never falls behind. Error lines: `level`
  matching err/error/fatal/crit/critical/alert/emerg/panic/severe in any
  case, or no level and a panic/traceback/`\n  at` frame in `_msg`;
  `source=security` left out; `error_tracking.filter` appended. OTLP
  records' `exception_type/_message/_stacktrace` fields are used when
  present. Spans: `status_code:2` rows, any field ending in
  `exception.type/.message/.stacktrace` (not checked against a real
  VictoriaTraces: none reachable; field naming assumed from the suffix).
- Tables `error_issues` (one row per fingerprint, status open/resolved/
  ignored, status_at/by, regressions, regressed_at, first/last release
  from `service.version`/`version`/`release`/`app_version`, last example
  capped at 8 KiB, the Explore query), `error_counts` (issue × hour, 14
  days), `error_scan` (position per origin, written in the same
  transaction as the counts). At most 10,000 issues; past that counted
  as overflow.
- Service = first of service, app, container, pod, unit, identifier, else
  the agent; part of the fingerprint, so one error in two services is two
  issues.
- Secrets and e-mails are masked (`outboundMask`) before parsing, so title,
  example and query never hold one; the query's linePattern turns the
  masks back into `\S+` so it still matches the stored lines.
- Regression: a resolved issue with a line whose `_time` is after the
  resolution (not merely read after it) opens again, `regressions++`,
  and `ErrorIssueBack` goes to Alertmanager via `am.Send` like detections
  (labels alertname, severity, source=errors, service, issue, agent;
  ends by itself after 10 min, so once). `ErrorIssueNew` only with
  `error_tracking.alert_new`. Ignored issues count, never alert. A status
  change by hand clears the regression flag.
- API: `GET /api/v1/errors` (filters status/service/q, sort, 24 hourly
  counts per issue, scan state), `GET /api/v1/errors/{id}` (48 h, 14 d),
  `POST /api/v1/errors/{id}/status` (admin). UI: top-level Errors page
  (`errors.js`), list with bar sparklines and an issue view with Resolve /
  Ignore / Reopen and "Its lines in Explore".
- Checked against the test VM's VictoriaLogs with synthetic lines
  (`errtrack_test=1`, apps `errtrack-*`) and a local server with
  `filter: errtrack_test:=1`: 6 error lines of 7 found (the info one not),
  4 issues (Python ×2 and Go ×2 grouped across values and paths), each
  issue's query found its lines; resolve + a new line → reopened,
  regression, one `ErrorIssueBack` in Alertmanager; ignored issue counted,
  no alert. The VM's real lines have no error-level lines at all.
- Not built: source maps, merging issues by hand, comments, per-agent
  counts, reading errors from ingest instead of the store, issues on
  Home or in incidents, trace exceptions checked for real.
## OTLP JSON in and out, which fields exist (built 2026-12-11)

- `internal/otlpjson`: the OTLP/JSON encoding of the three export
  requests on top of protojson (`UseEnumNumbers`, then the ids rewritten
  base64 → hex through a generic JSON walk; reading does the reverse and
  also takes base64 ids, told apart by length, and one request per line).
  No hand-written structs: the proto types are already a dependency.
  Conversions: stored log rows → logs request (`FromLogRows`), range
  result → gauges (`FromSeries`), metrics request → series
  (`SeriesOf`), Jaeger trace ⇄ traces request (`FromJaeger`/`ToJaeger`,
  OpenTelemetry's Jaeger names: `span.kind`, `otel.status_code`,
  `otel.scope.name`, `error`, `w3c.tracestate`). Round trips tested
  against the specification's examples and the Claude Code fixtures.
- Server (`internal/server/otlpjson.go`): `POST /api/v1/otlp/export/logs`
  (the interface sends the rows it has), `…/export/metrics` (the server
  runs the range query, `rangeMatrix`), `GET …/export/traces/{id}` (the
  trace store's Jaeger API, the same answer the waterfall draws; LogsQL
  rows would carry more but their field names were not verifiable without
  a trace store), `POST /api/v1/otlp/import` (10 MB, viewer, stores
  nothing). Built on the server so the browser holds no OTLP mapping and
  the import shows names as the receiver would store them: logs through
  `otlp.LogEntries` (a wrapper of the receiver's `convertLogs`, in
  `internal/otlp/view.go`), plus `vigil.agent` back to `agent`.
- Import into the stores is not built: it would bypass the agent (no
  agent id, limits, emitter stamping); a person who wants that can send the
  file to an agent's OTLP endpoint.
- `POST /api/v1/attributes/logs` and `/spans`: `field_names` for the
  counts, then per field (40 most common, 6 at a time)
  `<query> | filter "f":* | top 5 by ("f")` for the values (`field_values`
  with a limit gives an arbitrary subset, and `top` without the filter
  counts the empty value first). Type guessed from the top values.
- UI: Explore → Logs **Fields** and **Download as OTLP JSON** (lines
  shown; an opened line), Metrics **Labels** (from the result, in the
  browser; a click adds a matcher only to a single selector) and
  **Download as OTLP JSON**, a new tab **Open a file** (drop zone; lines,
  chart, waterfalls; local filter/exclude). Services: **Attributes** above
  the traces list (values not clickable: the list has no free query), and
  **Download as OTLP JSON** on a trace. `traceModel`/`Waterfall` split out
  of `TraceView` for the file view.
- Checked against the VM's VictoriaLogs and VictoriaMetrics with
  `otlpjsontest` data: fields and values on 20 synthetic lines and on 24 h
  of real lines (40 fields listed, 1 more), log and metric export, the
  exported files opened again. Not checked: anything with a trace store
  (export of a real trace, span attributes), and the interface in a
  browser.
## Reports by email and share links (built 2026-12-11)

- `internal/mail`: a message may carry `HTML`; it is then
  multipart/alternative (text, then HTML), both quoted-printable so long
  generated lines stay under SMTP's 998. Plain mail is unchanged.
- `reportdata.go`: the server runs a dashboard's panels itself (what
  `dashboards.js` `run` does): variables filled (empty = `.*`),
  `$__range`, metrics/history/logs, instant and range queries; maps are
  skipped (admin-only in vigil). `reportrender.go` + `report.html`: one
  html/template, inline styles and tables, for both the email and the
  share page; `fmtUnit`/`fmtNum` ported from lib.js; a text sparkline per
  series (no chart images: the repo has no renderer and mail programs drop
  SVG); the share page adds a server-drawn SVG line chart (top 10 series by
  mean). Plain-text part made from the same view.
- Schedules (`reports.go`, admins): table `report_schedules` (doc JSON +
  `last_slot`, `tries`, `failed_at`, `last_sent`, `last_error`). Dashboard
  (range 1h-30d, fixed variable values) or SLA report (last_month,
  this_month, last_quarter through `sloReport`). Daily / weekly on a
  weekday / monthly on the 1st, at an hour in an IANA zone; due times are
  worked out per local day (`nextRun`), so DST keeps the local hour, a
  skipped hour is moved on by Go's rules, a doubled hour sends once.
  `reportLoop` every minute: the latest passed due time is sent once
  (missed ones are not replayed); a failure is retried after 10 min, 3
  tries, then the due time is given up. An edit or pause/resume counts due
  times from now. Send now and Preview (`/preview`, CSP like the status
  page) do not move due times. Up to 20 recipients, 200 schedules.
- Share links (`shares.go`, admins): `vsh_` + 32 random bytes base64url,
  only SHA-256 in `dashboard_shares`; expiry 1/7/30/90 days (no "never"),
  DELETE removes. `/share/{token}` is a server-drawn page without script
  (CSP `default-src 'none'`, no-referrer, noindex, no-store): the stored
  panel queries of that dashboard with the link's fixed variables and
  range (relative, with a 60 s meta refresh, or fixed); URL parameters are
  ignored; the token is no credential for `/api/v1`. 30 views a minute per
  link (429), the page cached 30 s per link, `last_used`/`uses` recorded.
  Expired, removed, unknown and deleted-dashboard all give the same 404.
  The share shows the dashboard as it is now (later panel edits show).
- UI: dashboard header Email… and Share… (admins), SLA report page Email
  regularly…, Email page lists all schedules and links (`reports.js`).
- Checked against the VM's VictoriaMetrics/VictoriaLogs: Hosts,
  Containers, Logs and security sent through a local fake relay, all
  panels read; the share page drew 6 charts; the token was in no data
  file. SLA mail only checked with no SLOs on the VM (rows by unit test).
- Not built: chart images in mail; viewers making schedules for
  themselves; a per-link choice of variable values for the visitor;
  monthly on a day other than the 1st; share links to the SLA report.
  `created_by` is "admin-token" when made with the admin token.
## Release comparison (built 2026-12-11)

- Agent (`internal/otlp/traces.go`): `traces_spans_total` and
  `traces_span_duration_seconds_*` carry `service_version` from the
  resource's `service.version` (only when set; the string only, cut to 60
  characters). At most 8 versions per service at a time (`maxVersions`);
  more become `(other)`, versions unseen for an hour make room. Calls,
  model and token metrics do not carry it. Existing queries all aggregate
  (`sum by`), so they are unchanged. Agent size +~0 (16.56 of 17 MB).
- Server (`internal/server/releases.go`): `GET /api/v1/services/{name}/releases`
  (viewer). A server route rather than PromQL in the page: the
  per-version join, first-seen order and noise rules are shared by the
  page, the API and agents; the queries are fixed and versions are
  picked from the answers, never written into a query. One range query
  (`sum by (service_version) (increase(...[step]))`, at most 720 points,
  step ≥ 1m) gives first/last seen; six instant queries over the window
  give requests, failures, p50/p95 per endpoint and version and for the
  whole service.
- No deploy time: versions ordered by first seen (ties: last seen, name);
  default compares the newest with the one before. Rate is per second of
  the version's own seen time. Noise rules: ≥ 20 requests each side;
  failures ≥ 1 point, ×2 and two-proportion |z| ≥ 2; p50 ≥ 25 ms, p95 ≥
  50 ms, both ×1.25 (reuses `compareUp`/`combine` from verify.go).
- UI: `releases.js` (`Releases` component), mounted once on the service
  page between "Depends on" and "Traces".
- Checked against VictoriaMetrics in the Lima VM with synthetic
  `reltest_` series for two overlapping versions (through a proxy that
  renamed the metrics): counts, error shares, rates and first seen came
  out exact; VictoriaMetrics' `increase` counts a new series from zero.
- Not built: release markers on the charts (gaps.md item 9 is wary of
  guessed deploys), per-version charts over time, versions in the
  Services list, comparison of dependencies (`traces_service_calls_total`)
  by version.
## Composite and anomaly rules (built 2026-12-11)

- Anomaly: `anomaly: {expr, weeks, sensitivity, direction, min_spread,
  min_value}` on an alert in a metrics group. `rules.Parse` turns it into
  a MetricsQL `WITH (...)` expression in `Rule.Expr`
  (`internal/rules/anomaly.go`): the weeks as `label_replace((q) offset
  Nw, "anomaly_week", ...)` joined with `or` (a missing week drops only
  itself), baseline = `quantile without (anomaly_week) (0.5, ...)`,
  spread = 1.4826 × MAD, floored at 5% of |baseline| and `min_spread`;
  fires on deviation > sensitivity × spread, needs half the weeks (>= 2).
  Chosen over engine code so Status, backtest and calibration work on
  it unchanged. Median/MAD over mean/stddev: one bad week does not move
  it. The user query comes first in WITH so the names cannot shadow its
  metrics. Uses MetricsQL (`WITH`, `offset` on a subexpression): VM only.
- `POST /api/v1/rules/anomaly` (viewer) returns the expression;
  `POST /api/v1/rules/config/alerts` takes `anomaly` and writes an
  `anomaly:` block. Explore's AlertDialog has a checkbox (sensitivity,
  direction; weeks fixed at 4 there) and tests/backtests the generated
  expression.
- Composite: `type: composite` groups (`internal/rules/composite.go`),
  grammar `or` > `and` / `and not` > names and parentheses, optional
  `on(...)` / `ignoring(...)` after the operator. Sets of firing
  instances (pending ignored), labels without alertname/alertstate/
  severity; default matching = labels both carry must agree. Evaluated
  from the manager's current states (`ruleState.lookup`, one lock at a
  time), in dependency order within a group (`evalOrder`); across groups
  up to one interval behind. Circles refused by `Parse` and `Apply`;
  unknown names refused on save against the full set (built-in,
  integration, SLO groups: `Server.withServerRules`, split out of
  `applyRules`), and an error on the rule at run time (an integration
  removed later).
- Checked against VictoriaMetrics in the Lima VM with five weeks of
  synthetic `anomtest_requests` (5-minute samples, daily curve + noise,
  a spike, a drop, a flat series, a 3-day-old series): the spike and the
  drop fire, the flat and new ones do not. Backtest over 72h with
  `min_spread: 0` also fired a few times at night troughs (noise at
  low values); `min_spread: 5` left only the real two. Composites ran on
  a local server against the same data with the expected results.
- Not built: composite backtest; a choice of mean/stddev; weeks in the
  form; per-hour smoothing across neighbouring hours.
## Entities and verdicts on security incidents (built 2026-12-11)

- `internal/entities`: a rule names its entities in the annotation
  `entities` (`ip=ssh_from, user=ssh_user, host=agent`); the field is a
  label, else an annotation. Types ip, user, host, email, url, file, hash;
  `Normalize` (IPs parsed, port and IPv4-mapping dropped, loopback left
  out). `rules.Parse` refuses an unknown type. An annotation was chosen
  over a rule field: the rule-file format stays Prometheus', and the value
  travels with the alert to the incident without the rule manager knowing.
- Filled in: the sshd rules and Portun's SshLoginNotThroughPortunJump (ip,
  user, host), PortunEventsFromUnknownSource (host); detections get
  `host=agent, ip=addr, file=path` with `addr`/`path` annotations of the
  latest event (the alert is per rule and place, so the incident keeps
  every value seen across 15 s passes; two events in one pass keep one).
- Security incident = kind security (detection) or label
  `category: security` (added to the sshd rules and Portun's break-glass,
  unknown-source and not-through-Jump rules). A label rather than reusing
  `source=security`, which means "runtime detection" to the evidence
  bundle and the log ingest. Adding it re-keys those alerts' incidents once.
- `internal/incidents`: table `incident_entities` (filled on every Sync,
  pruned with incidents), `Related` (shared entity, other began within 7
  days of this one's start..end; most shared first; at most 200 read, 50
  returned), `WithEntity`. Verdict columns on `incidents` plus table
  `incident_verdicts` (one row per incident, kept 400 days, so 90-day
  rates outlive the 30-day incidents); `SetVerdict` (security only, open
  or resolved, replaces, "verdict" event), `VerdictRates` (per alertname:
  real / false_alarm / benign, rates, unjudged from kept incidents),
  `NeedVerdict`.
- Server (`entities.go`): `GET /api/v1/entities/{type}?value&days`
  (incidents + per source a stats query and up to 50 lines: ssh by
  `ssh_from`/`ssh_user`/agent under sshd's unit, proxy by `client` and
  401/403/429 as refused, detections by `addr`/`path`/agent; email and
  hash by phrase), `POST /api/v1/incidents/{id}/verdict`,
  `GET /api/v1/rules/verdicts?days`; `GET /api/v1/incidents/{id}` adds
  `entities` and `related`; the briefing adds `need_verdict` (7 days).
- UI (`security.js`): hidden page `#/entity/<type>/<value>`; in the
  incident dialog a Verdict panel and "Related by entity"; Home lists
  closed security incidents waiting for a verdict; a sortable false-alarm
  table (30/90 days) on Captures and at the top of Alerts → Rules, and
  "n of m false alarms" per rule; Explore links entity fields.
- Checked: unit tests (entities, linking window, verdicts and rates, API
  against a fake log store); the entity queries against the VM's
  VictoriaLogs with synthetic lines (`enttest="1"`) and its real sshd
  lines, and a local server with two test log rules: incidents linked,
  verdicts and rates as expected. Not checked in a browser.
- Not built: entities from detections' user (only uid is known), a WAF of
  its own (proxy refusals stand in), linking shown on Home's list itself,
  rates as metrics.

## Modules, first slice (built 2026-12-22, branch modules/first-slice)

- `internal/module`: frame protocol (length, type byte; JSON control
  frames hello/config/health, remote-write samples), the module side
  (`Dial`), the catalog (`gpu` native, `obi` OTLP with the pinned v1.0.0
  archive and binary SHA-256 for amd64 and arm64), `Check` (root-owned,
  not group/other-writable, hash) and `Install` (archive hash, then the
  binary's, then rename).
- Agent (`internal/agent/modules.go`): a supervisor that lives across
  config reloads; `modules:` in the managed config, `modules_allow:` and
  `module_dir:` local only. States go to the server with the config poll
  and show on Fleet; `vigil_module_up`, `vigil_module_restarts_total`.
  Modules run as `vigil-module` or `nobody` with ambient capabilities from
  the catalog, in `/run/vigil/modules/NAME` (0700, parent 0711). An OTLP
  module gets its own `otlp.Receiver` on 127.0.0.1:0 with a token file;
  spans go to the traces spool with the `otlp.traces` sampling settings.
- `cmd/vigil-module-gpu`: the GPU collector as a native module; the
  built-in GPU source is off when the module is asked for and allowed.
  Container names are not known to it.
- Checked in the Lima VM (arm64, kernel 6.8): `module install obi`
  verified both hashes; OBI ran as nobody with exactly the seven
  capabilities; a Python http.server on 8088 appeared on Services
  (python3.12, rate, p50/p95, Apdex) with every request counted (export
  lag 20-30 s); Fleet showed `obi: running` and `gpu: not allowed`;
  removing the profile stopped OBI. Not run: amd64, the gpu module on a
  real GPU, trace storage (the VM has no trace store).
- Not done: no_new_privs (Go's SysProcAttr has no field for it; would
  need a small exec wrapper), context propagation in OBI (needs
  CAP_NET_ADMIN), cosign verification of OBI's bundle (the pinned hash is
  the check), the module programs in the agent's container image.

## Continuous profiling (built 2026-12-22, branch modules/first-slice)

- Store chosen by the owner: VictoriaLogs, no new service. The agent's
  `profiler` module (otelcol-ebpf-profiler v0.166.0, pinned like obi,
  otlp kind) sends OTLP profiles to its private endpoint
  (`/v1development/profiles`); `internal/profiles` decodes them with
  protowire (schema taken from the collector v0.166 pdata decoder: the
  dictionary is request-wide) and folds samples per service, process,
  container, kind and stack. Once a minute the rows (stack in _msg, root
  first, `;`-joined; `samples`) go through a separate `profiles` spool to
  `POST /api/v1/profiles`, which alone sets `source=profile` (renamed on
  /api/v1/logs like `security`); error tracking excludes them.
- `GET /api/v1/profiles/services` and `/stacks` (LogsQL stats, top 5000
  stacks plus an "other" entry); `flame.js` draws an icicle on the
  service page with zoom and highlight; profile-only services are listed.
- Checked: unit tests (decoder against a request built from the schema,
  folding, server ingest and the source rule, receiver path, config) and
  the UI in the browser with rows posted to the VM server.
- Real run in the Lima VM (arm64, kernel 6.8), approved by the owner:
  installed with `module install profiler` (both hashes), ran as nobody
  with the catalog's capabilities. It needed CAP_SYSLOG (kallsyms
  addresses, kptr_restrict=1); with it, a busy Python process showed as
  `python3.12` with `<module>;fib;…` frames, at about 1% CPU and 130 MB
  RSS for the profiler. Found on real data: v0.166 sends no resource or
  process attributes (only thread.name/id, cpu), so the program is the
  outermost non-library frame's file, else the thread name; unsymbolised
  native frames are named by file alone and merged when adjacent (with
  offsets one Python stack split into dozens of bars).
- Not done: native symbolisation (frames show their file), off-CPU
  profiles (the probe exists, not switched on), linking a span to its
  stacks, diffing two ranges.

## Investigations (built 2026-12-22)

Item 4 of the 2026-12-22 comparison in gaps.md: every alert investigated
at once with no model. `internal/server/investigate.go`.

- Alertmanager got a `Firing` hook (called in Send for alerts not ended)
  and `AddAnnotations`. The first send of an episode (incident key + start
  within 2 min) starts a run in the background, 4 at once, at most 30
  automatic ones per 10 minutes. When done, its one line is put on the
  alert Alertmanager already holds, so the first message (after
  group_wait) carries it; Annotate keeps it on later sends. After a
  restart an episode's stored run is read back, not run again.
- A run: the incident's evidence bundle (local, as for likely causes),
  likely causes, what degraded (15 min against the hour before: service
  error share and p95 from span metrics with 20+ requests, checks, agents
  silent, containers stopped or restarted, OOM kills, pressure) and what
  changed (new service_version / image / agent version for something seen
  before, profile versions in 6 h, new or regressed error issues,
  incidents started in the hour before). Own host/service first, 12 each.
  Stored in table `investigations` with the evidence, pruned with
  incidents (30 days). Explain gets the findings as one evidence item.
- UI: Investigation panel in the incident dialog (Run again /
  Investigate for any viewer; old incidents fall back to the on-the-spot
  likely causes).
- Checked in the Lima VM with a real ContainerDown (a container crashing
  with "connection refused" in its logs): line on the alert "Likely: The
  program crashed · Degraded: Container inv-shop on docker restarted 6
  times", panel and Run again in the browser. Alerts went to receiver
  `none` there; the line in a real Telegram/email message is not seen yet.
- Not done: a local model provider for Explain (owner: later, separate);
  degraded checks on Kubernetes objects and HAProxy backends; using the
  service map to mark callers/callees as related.
- On the trial (2026-12-22) the line named an unrelated container image
  change on the same host for a HAProxy alert; since then the line names a
  change only if it is about the incident's own service or container
  (`Finding.Own`); the panel still lists the rest.
- Also seen on the trial: incidents open since October whose alerts
  restarted in November (the tracker kept the incident open). Runs were
  matched to an episode by the start they looked before, so Run again
  (incident start) and the alert (alert start) disagreed and the panel
  could miss the automatic run. Now a run belongs to whatever started
  before it ran, the newest wins (index on key, at); a stored run is read
  back in the same send, not in the background, and does not count
  against the burst limit; an open incident's start is what the automatic
  run looks before.

## Next

- Incidents: items 1-7 merged (2026-11-29). Status page email
  subscriptions built 2026-12-11. On-call steps 1-3
  (schedules, paging, escalation) merged 2026-12-01; calls/SMS later (an
  own PBX/WebRTC idea in gaps.md).
- Foundations, build order in `direction.md`: step 1 on paper (data
  classes, tenant model, envelope, retention, integrity claims), reviewed
  by a second model; step 3 (CI budgets) can run beside it; step 4 (mTLS,
  envelope, spools) waits for step 1.
- Open from the original plan: AI investigator and MCP server (Claude API
  or local models?), and the watched eBPF window on the trial host.
- The 2026-12-11 batch (single sign-on to entities and verdicts above)
  went in as one change; each part was checked in a browser against one
  merged server. Not yet run on the trial: failed-span exceptions and trace
  export need a trace store; release comparison needs agents of this build.

## Never run for real

- Any kernel older than 6.12; there is no fallback below 5.8. (The x86-64
  probe loaded and worked on Debian 13, kernel 6.12, on 2026-10-10: all five
  event types, container names, about 33 events a second on a busy Docker
  host, no measurable change in host CPU.)
- Kubernetes on a multi-node cluster, or with a runtime other than containerd.

## Modules on Debian: `modules_sys_admin` (built 2026-12-24, branch modules/profiler-sys-admin)

Found on the first amd64 host: Debian's `kernel.perf_event_paranoid=3`
refuses `perf_event_open` without CAP_SYS_ADMIN, CAP_PERFMON is not enough.
The profiler exits; OBI keeps running and captures nothing (its probes
attach through perf events). Ubuntu's level 4 accepts CAP_PERFMON, so the
Ubuntu test VM never showed it.

- `modules_sys_admin:` (agent's own file only) + catalog `PerfAdmin` +
  level above 2 → CAP_SYS_ADMIN added to that start (`modules_perf.go`).
  Default unchanged. It does not imply `modules_allow`.
- The agent reads the module's output for a refused perf event: state
  `degraded` (OBI) or `failed` (profiler), with the line to add.
- Checked in a throwaway Debian 13 VM (arm64, 6.12, level 3): without the
  line profiler failed and OBI saw 0 of 6 requests, both with the hint;
  with it, stacks of a busy Python program and OBI's request counts arrived.
- On the first amd64 host (18 cores, 60 containers, about 40 new processes
  a second) the profiler takes 13-35% of a core and about 160 MB, not the
  1% of the quiet VM; the agent's service limits have to leave room for it.

## Container names in security rules (fixed 2026-12-24)

A rule with `container != "NAME"` fired for that container after an agent
restart. Two causes, both fixed:

- `containerSource.Setup` inspected the container and then listed all of
  them for the name; when the list failed the event went out with the id.
  The name now comes from the inspect itself.
- `containers.apply` read names at most every 5 s for all ids together, so a
  container starting just after another lookup went by its id. The limit is
  now per id.
- Reproduced and checked in the Lima VM with a proxy that refuses the list
  after an inspect: old agent reports the excluded container, new does not.
