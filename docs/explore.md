# Explore

Explore is for asking questions of the data directly: **Metrics** with
PromQL, **Logs** with LogsQL. The address bar always holds the query and the
time range, so copying it shares exactly what you see.

## Saved queries

A query you will want again can be kept under a name, on both the Metrics
and the Logs tab.

- **Save** keeps the query that is in the box. If it came from one of your
  saved queries and you changed it, Save offers to update that one or to
  save a new one.
- **Saved** lists what there is, with a field to search names and queries.
  Click one (or press Enter for the first match) and it runs. While the
  query in the box is a saved one, the button shows its name.
- What is saved is the query, not the time range: picking one keeps the
  range you are looking at.

The list has up to four parts:

| Part | What is in it | Who can change it |
|---|---|---|
| **Yours** | what you saved | you. Viewers can save too; nobody else sees these, not even admins |
| **Shared** | what an admin saved with **Shared** ticked | admins. Everyone sees them |
| **Comes with vigil** | starter queries, and those of the [integrations](fleet.md#integrations) in use (marked with the integration's name) | nobody: they follow the version. Pick one, change it and save it as your own |
| **Recent** | the last 20 queries you ran that are not saved | kept in this browser only, per account |

**Edit** on a saved query renames it, changes its text or (admins) shares
it or takes it back. A shared query that is taken back becomes the query of
the admin who did it. Deleting an account deletes what it saved for itself;
what it shared stays.

A name is used once among your own queries, and once among the shared
ones, separately for metrics and logs. There can be 200 of your own and
1,000 shared.

Shared queries can also be kept as files in git and applied with `vigil
apply`; see [Fleet](fleet.md#keeping-profiles-in-git). Those are marked
"from files".

### From a query to a dashboard or an alert

**Add to** (admins) sends the query in the box on:

- **Dashboard…** opens the panel editor with the query filled in. Choose a
  dashboard, or a new one, and the panel is added at its end. A LogsQL
  query without `| stats` becomes a panel of log lines, one with it a
  table.
- **Alert rules…** makes an alert of it. For PromQL, choose what to
  alert on:
  - **the value**: "is above 90";
  - **against the same time last week**: rises, falls or changes by more
    than a percentage, each series compared with itself a week ago
    (`offset 1w`). A series that did not exist a week ago is not compared;
  - **no data at all** for some minutes: one alert when the query returns
    nothing, such as a job that stopped sending (`absent_over_time`);
  - **a series stops arriving**: one alert per series that was there in the
    last 6 hours and has been gone for some minutes, such as one host among
    many. It resolves by itself 6 hours after the series stopped, when it
    is no longer remembered.

  For LogsQL, more or fewer matching lines than a number in how long;
  "fewer than 1" alerts when a log goes quiet. The expression that results can be edited, and the dialog runs it as
  you type and tells you how many alerts it would raise right now. The
  rule is written into the rule file, into the group you name, and the
  whole file is checked before anything changes, as when you
  [edit it by hand](alerts.md#rules). Comments and everything else in the
  file stay. If your rule file lives in git, copy the rule from **As
  YAML** instead of adding it here.

## Metrics

### Finding what there is

**Show metrics** lists every metric that has data in the chosen time range,
grouped by its first word (`host_`, `container_`, `kube_`, `probe_`, …).
Type to filter; click a name to graph it. The table under the chart then
shows the labels on each series, which is how you find out what you can
filter on. [Metric reference](metrics.md) says what each one means.

### The controls

- **Enter** runs the query; Shift+Enter adds a line.
- **Time range**: the button opens the picker. On the right, a quick
  range from the last 5 minutes to 7 days (type to search them); on the
  left, an absolute range: **From** and **To**, typed or picked in the
  calendar, then **Apply time range**, for example 2026-10-01 08:00 to
  09:00. Times are in the browser's time zone, shown at the bottom. The
  last five absolute ranges you applied are offered again (kept in this
  browser). **«** and **»** move the range back and forward by its own
  length; **−** zooms out to twice the length. The same picker is on Logs,
  dashboards, Services and Sessions.
- **Drag across the chart** to zoom into that window; a quick range in the
  picker returns to "the last …".
- **Refresh** re-runs the query on a timer.
- Up to 60 series are drawn. If the query returns more, narrow it.
- **Labels** lists every label of the result's series: how many series
  carry it, how many values it has and the most common ones. Clicking a
  value adds `label="value"` to the query (Alt-click: `label!="value"`)
  when the query is one selector such as `metric{…}`; for anything more
  it says what to add.
- **Download as OTLP JSON** saves the result over the time range as an
  OTLP metrics file: one gauge per metric name, a data point per step,
  the labels as attributes and the query as the description. See
  [OTLP JSON in and out](#otlp-json-in-and-out).

### PromQL in five minutes

A metric name selects every series of that metric:

```promql
host_load1
```

Braces filter by label. `=` equals, `!=` differs, `=~` matches a regular
expression (the whole value), `!~` does not match:

```promql
host_load1{env="prod"}
host_filesystem_free_bytes{agent=~"db-.*", mountpoint="/"}
```

Counters (names ending in `_total`) only ever go up, so you almost always
want their rate of change per second, over a window:

```promql
rate(host_network_receive_bytes_total[5m])
```

Aggregate across series with `sum`, `avg`, `max`, `min`, `count`, keeping
the labels after `by`:

```promql
sum by (agent) (rate(host_network_receive_bytes_total[5m]))
```

Arithmetic works between series with the same labels:

```promql
100 * (1 - host_memory_available_bytes / host_memory_total_bytes)
```

### Queries to start from

Most of these are under **Saved** already.

| Question | Query |
|---|---|
| Which agents are reporting? | `vigil_agent_up` |
| CPU used, percent, per host | `100 * (1 - sum by (agent) (rate(host_cpu_seconds_total{mode="idle"}[5m])) / sum by (agent) (rate(host_cpu_seconds_total[5m])))` |
| Memory used, percent | `100 * (1 - host_memory_available_bytes / host_memory_total_bytes)` |
| Fullest filesystems | `topk(10, 100 * (1 - host_filesystem_free_bytes / host_filesystem_size_bytes))` |
| Network in, bytes per second | `sum by (agent) (rate(host_network_receive_bytes_total[5m]))` |
| Is the host short of memory? | `host_pressure_ratio{resource="memory", kind="some"}` |
| Scrape targets that are down | `up == 0` |
| Containers using most memory | `topk(10, container_memory_usage_bytes)` |
| CPU cores used per container | `rate(container_cpu_usage_seconds_total[5m])` |
| Pods not running | `kube_pod_status_phase{phase!="Running"}` |
| Containers restarting | `increase(kube_pod_container_status_restarts_total[1h]) > 0` |
| Probes that fail | `probe_success == 0` |
| Days left on certificates | `probe_tls_cert_expiry_seconds / 86400` |
| Things that are not running | `process_group_count == 0` |
| Alerts firing now | `ALERTS{alertstate="firing"}` |
| Agents dropping data | `increase(vigil_agent_dropped_total[1h]) > 0` |

### Things that surprise people

- **The last 30 seconds are not shown.** The metric store hides the most
  recent half minute so that late-arriving data does not make charts jump.
- **A series stays visible for about 5 minutes after it stops.** A host
  that went away keeps its last value for that long.
- **`rate()` needs a window at least twice the collection interval.** With
  a 30-second interval, use `[1m]` or more, or the result is empty.

## Logs

### The controls

- **Enter** runs the query. An empty query or `*` shows everything.
- The **bar chart** shows how many lines matched over time.
- **Click a line** to see all its fields. **filter** next to a field adds it
  to the query, so only lines with that value stay; **exclude** hides the
  lines with that value instead (it adds `-field:"value"`). Each undoes the
  other for the same value.
- **Live tail** shows matching lines as they arrive, newest on top. It
  stays open while no line matches (the server sends an empty line every
  15 seconds, so proxies keep the connection). When the connection drops,
  or after an hour, when the server ends it, the page reconnects by itself
  ("reconnecting…" shows meanwhile) and picks up the lines since the last
  one it got. Lines an agent could not send while the server was away
  arrive late, with their own times; 20 seconds after a reconnect the page
  looks for those and puts them in place. It keeps the newest 1,000.
- **Stop sending lines like this…** (admins, under the fields of an opened
  line) makes a rule so that the line's agent no longer sends such lines.
  It proposes a pattern from the line, with numbers and ids replaced by
  what they may be; edit it down to what the unwanted lines have in common.
  Before anything is saved it shows how many lines of that source in the
  last hour the pattern would have dropped and kept, with examples of both.
- **Context** (under the fields of an opened line) shows what you would
  otherwise look up by hand before deciding whether a line matters; see
  [A line's context](#a-lines-context). **Explain…** (admins, with a
  language model set up) asks the model about it, from that context.
- The newest lines up to the chosen limit are shown.
- **Fields** lists every field of the lines the query matches in the time
  range (all of them, not only those shown): how many lines carry it, what
  type its values look like (number, bool or text) and its five most common
  values with counts. Click a value to filter on it, Alt-click to exclude
  it, the same as **filter** and **exclude** on a line. It answers "what can
  I filter on here?", and what a log alert rule or an SLO can match. The 40
  most common fields are listed; a narrower query shows the rarer ones.
- **Download as OTLP JSON** (next to the controls: the lines shown; under
  an opened line: that line) saves them as an OTLP logs file. See
  [OTLP JSON in and out](#otlp-json-in-and-out).

### A line's context

**Context** gathers, without any AI:

- **Lines like it**: lines of the same source (the container, pod, unit or
  app) that match a pattern made from this one, with numbers and ids
  replaced, counted in the last hour, 24 hours and 7 days, when the first
  and last came, and on which agents. **show them** opens them in Explore.
- **Around it**: up to ten lines before and after it in the same stream,
  the line itself highlighted.
- **On the host, 10 minutes either side**: the vigil agent starting,
  containers stopping or starting, container restarts, out-of-memory kills,
  and profile changes; and the incidents of that host open at the time.
- **What stands out**, said plainly, for example: the text says *error*
  but the line's level is *info*; it is the only line like it in a week;
  the agent started in the same second (a request it had open was cut off
  by its own restart).

**Explain…** sends that context to the language model, after showing
exactly what would be sent, the same way as for an incident (see
[Home → AI explanations](home.md#ai-explanations)). The answer says whether
the line is **harmless**, **needs attention** or is **unclear**, what it
means, why it happened and what to check, each fact citing the evidence it
rests on. A line is log content, so this needs `data: [logs]` in the
server's `ai` settings; without it nothing is sent. Lines like each other
(same pattern, source and host, on the same day) share one explanation:
asking about the next one shows the earlier answer at no cost, and
**Explain again…** makes a new one.

### What a log line has

Every line has the message, a time, and fields. Some fields are **labels**
(they identify where the line came from and are fast to filter on):

| Label | Present on |
|---|---|
| `agent` | everything: the host that sent it |
| your agent labels (`env`, `role`, `cluster`, …) | everything |
| `source` | `file`, `journald`, `docker`, `kubernetes`, `kubernetes-events`, `otlp`, `security` |
| `app` | file sources that set it; pods with an `app` label |
| `path` | file sources |
| `unit` | journald |
| `container`, `image` | Docker containers |
| `namespace`, `pod`, `container` | Kubernetes pods |
| `service` | OpenTelemetry |
| `rule`, `severity` | security detections |

Whatever a parsing template extracted (`level`, `status`, `method`, …) is
there too.

### LogsQL in five minutes

Words find lines containing them; several words must all be present:

```logsql
error timeout
```

Quotes search for a phrase:

```logsql
"connection refused"
```

`field:value` filters on a field; `field:~"regex"` on a pattern; a leading
`-` excludes:

```logsql
app:nginx status:~"5.." -path:"/healthz"
source:kubernetes namespace:shop level:error
```

`or` between alternatives, with brackets:

```logsql
namespace:shop (level:error or level:warn)
```

After a `|`, lines can be counted and grouped:

```logsql
level:error | stats by (app) count() as errors | sort by (errors desc) | limit 10
```

### Queries to start from

Several of these are under **Saved** already.

| Question | Query |
|---|---|
| Everything from one host | `agent:web-01` |
| Errors anywhere | `level:~"(?i)^(err\|crit\|fatal)"` |
| One container's output | `source:docker container:shop-api` |
| One pod's errors | `namespace:shop pod:~"checkout-.*" error` |
| Failed SSH logins | `unit:sshd.service "Failed password"` |
| Kernel killing processes | `source:journald "Out of memory"` |
| Which apps log most? | `* \| stats by (app) count() as lines \| sort by (lines desc)` |
| Slow nginx responses by path | `app:nginx status:~"5.." \| stats by (path) count() as n \| sort by (n desc) \| limit 20` |
| Kubernetes warnings | `source:kubernetes-events type:Warning` |
| Why was a pod not scheduled? | `source:kubernetes-events reason:FailedScheduling` |
| Security detections | `source:security` |
| Lines of one trace | `trace_id:4bf92f3577b34da6a3ce929d0e0e4736` |

### Things that surprise people

- **Search is by whole words.** `time` does not find `timeout`; use
  `timeout`, or `~"time.*"` for a pattern.
- **A query with `| stats` returns a table, not lines**, so the bar chart
  and live tail do not apply to it.
- Field names and values are case-sensitive; use `(?i)` in a pattern to
  ignore case.

## Log volume

**Explore → Log volume** answers "who writes all these logs": lines and
size per container, pod, systemd unit or application in the chosen time
range, biggest first, with each one's share. **show lines** opens that
source in Logs.

An admin can **stop collecting** the logs of a container, a systemd unit,
a pod or an application on that agent:

- The change is written into the profile of that one agent,
  `agent-<name>`: for a container as `docker.container_logs`, for the
  others as a `logs.drop` rule without a pattern. It is saved like any
  profile: checked first, with a version you can go back to.
- The agent picks it up within a minute. Lines already stored stay until
  they age out; the container's metrics are not affected.
- What is switched off is listed under **Switched off**, with **collect
  again** to take it back.
- **Lines that are dropped** lists every drop rule, also those made from
  a line under Logs, with **remove**.

If your profiles are files in git ([Fleet](fleet.md)), make the same change
there: `vigil apply -prune` removes profiles the files do not have. A
pattern for several containers, or a rule for several agents, goes into a
profile by hand ([Agent configuration](configs.md)).

## OTLP JSON in and out

OTLP is OpenTelemetry's format. Its JSON form is what every OpenTelemetry
tool reads, so a file of it can go with an incident or a postmortem, to a
developer, or to an AI assistant.

**Out.** Every Download as OTLP JSON builds the file on the server:

- **A log line, or the lines shown** (Logs): an `ExportLogsServiceRequest`.
  The line's stream labels become the resource (`service` as
  `service.name`, the agent as `vigil.agent`), `logger` the scope, `level`
  the severity, `trace_id` and `span_id` the record's ids, the other fields
  attributes. The log store keeps every field as text, so the attributes
  are strings.
- **A metric query's result** (Metrics): an `ExportMetricsServiceRequest`
  of gauges over the time range, whatever the metric was where it came
  from: a result is numbers over time, and that is what a gauge says.
- **A trace** (Services → a trace → **Download as OTLP JSON**): an
  `ExportTraceServiceRequest` with every stored span, its attributes,
  events, links, status and resource. Times are to the microsecond, as the
  trace store answers them.

**In.** **Explore → Open a file**: drop an OTLP JSON file on the page or
choose one, up to 10 MB. One export request, or one per line as a
collector's file exporter writes them; logs, metrics and traces may be
mixed. The file is only shown, nothing of it is stored:

- log lines as under Logs, with the names the OTLP receiver would store
  them under (only `service.name`, `service.namespace`,
  `service.instance.id` and `deployment.environment` of the resource are
  kept, as on the way in); **filter** and **exclude** narrow them;
- metrics as a chart and a table, histograms and summaries as their
  `_count` and `_sum`;
- each trace as a waterfall, the same as in Services.

A file that is not OTLP JSON is refused with the reason (not JSON, no
`resourceLogs`/`resourceMetrics`/`resourceSpans`, an id that is not hex).

## From Explore to elsewhere

- A query you will type again: **Save** it.
- A query that is worth looking at every day belongs on a
  [dashboard](dashboards.md): **Add to → Dashboard…**
- A query that should wake someone belongs in a [rule](alerts.md):
  **Add to → Alert rules…** Rules use the same two languages.
