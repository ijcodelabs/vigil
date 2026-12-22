# Alerts

Three things make an alert reach someone:

1. a **rule** says what is wrong;
2. **routing** says who is told;
3. a **silence** can hold it back for a while.

Rules are evaluated by the server. Notifications, grouping and silences are
done by Alertmanager, which runs inside the server and takes its usual
configuration.

## The Alerts page

- **Alerts**: what is firing, pending (the condition holds, but not yet for
  as long as the rule asks) or silenced. **Silence** on a row starts a
  silence for exactly that alert.
- **Rules**: every rule with its state and, if its query fails, the error.
- **Silences**: active and ended ones.
- **Contacts & routing** (admins): the Alertmanager configuration, whether
  each contact's messages get through, a **Send test** for each, and **Who
  would be told** for any alert's labels (see
  [Did the message get through?](#did-the-message-get-through)).

## Rules

**Alerts → Rules → Edit rule file.** The file is in Prometheus' rule format.
Saving replaces all rules. Every expression is run once against its store
first; if anything is wrong nothing changes and the reason is shown.

A single alert can also be made from a query in
[Explore](explore.md#from-a-query-to-a-dashboard-or-an-alert) with **Add
to → Alert rules…**: a form writes the rule into this file, which is
checked in the same way.

```yaml
groups:
  - name: hosts
    interval: 30s
    rules:
      - alert: DiskAlmostFull
        expr: 100 * (1 - host_filesystem_free_bytes / host_filesystem_size_bytes) > 90
        for: 10m                         # must hold this long before it fires
        labels: {severity: warning}
        annotations:
          summary: '{{ $labels.mountpoint }} on {{ $labels.agent }} is {{ $value | humanize }}% full'
```

Every series the expression returns is one alert, with that series' labels.

### Backtest: how often would it have fired?

Before you save a rule, find out how loud it would be. **Backtest** is on
each metric alert in **Alerts → Rules**, and under the expression in
Explore's alert form. It runs the expression over the last day, 3 days
or 7 days, one evaluation per group interval, and replays the rule with
the same code that runs it live: `for` and `keep_firing_for` count as
they would. It shows:

- how many times it would have fired, how many different alerts (label
  sets) that was, and how long they fired in all;
- how many times the condition was met but did not last for `for`: what
  `for` kept quiet, so you can see what a shorter or longer `for` would
  change;
- when, on a strip over the range, and a list of each firing with its
  labels, when it fired, how long it lasted and its highest value.

In the dialog from the Rules tab you can change the expression and `for`
and run it again; nothing is saved from there. Change the rule file to
keep a change.

Good to know:

- Silences, maintenance windows and ignores are not taken into account:
  it says when the rule would have fired, not who would have been told.
- A week at a 30-second interval is more evaluations than the backtest
  makes (at most 10,080); it then uses a longer step and says so, and
  firings shorter than that step can be missed.
- It reads what the metric store still has: nothing older than its
  retention, and nothing from before a metric existed.
- Anomaly rules are backtested like any metric rule (the store has to
  keep the weeks before the range too); composite rules are not
  backtested.
- Log rules are not backtested yet: their `_time:5m` window moves with
  each evaluation, which a range query over the log store does not give.
- An expression that returns more than 2,000 series over the range is
  refused; narrow it.

### Calibration: which rules need a look?

**Alerts → Calibration** shows how every alert rule really behaved over the
last day, 7 days or 30 days, read from the `ALERTS` series the rules write
at each evaluation. Silences and maintenance windows hide nothing here.
The rules that need a look come first:

| Verdict | Means | What to do |
|---|---|---|
| failing | it cannot be evaluated now | fix the expression or the store |
| always firing | firing more than half of the time | raise the threshold, or fix what it points at |
| noisy | more than three firings a day | a longer `for`, a higher threshold, or a quieter contact |
| flapping | most firings over within five minutes | a longer `for` or `keep_firing_for` |
| never fired | not in this range, or not since it was added | backtest it over a known bad day |

For each rule it shows the firings (over all the alerts, that is label
sets, it made) and how many a day, the short ones, how many times `for`
kept it quiet (pending, then gone), the share of the time it was firing,
how long a firing usually lasts, and when it last fired. **Backtest**
opens the replay with the rule filled in, to try another threshold or
`for`. The rules that never fired are listed by name under the table.

Good to know:

- Over 30 days it reads one point every few minutes: very short firings
  may not show, and short ones are not counted. Choose 7 days for those.
- A log rule's firings are events and short by nature; they are never
  called flapping.
- It reads what the metric store still has: nothing older than its
  retention, and nothing from before vigil wrote `ALERTS`.

### Rules on logs

A group with `type: logs` holds LogsQL. The query must end in `| stats …`;
every row it returns is an alert.

```yaml
  - name: logs
    type: logs
    interval: 1m
    rules:
      - alert: ErrorBurst
        expr: '_time:5m level:error | stats by (agent, app) count() as errors | filter errors:>50'
        annotations:
          summary: '{{ $value }} error lines from {{ $labels.app }} in 5 minutes'
      - alert: NginxSilent                # no lines at all is also a signal
        expr: '_time:10m app:nginx | stats count() as lines | filter lines:0'
        for: 5m
```

### Anomaly rules: unusual for this hour and weekday

Some values have no good threshold: traffic that is high at noon and low
at night, a queue that is always long on Monday mornings. An anomaly rule
fires when a value is unusual for the same hour of the same weekday,
compared with the weeks before. Write `anomaly:` in place of `expr:`:

```yaml
  - name: traffic
    rules:
      - alert: TrafficUnusual
        anomaly:
          expr: sum by (service) (rate(http_requests_total[10m]))
          weeks: 4            # 2 to 12; default 4
          sensitivity: 3      # how many spreads away is unusual; default 3
          direction: both     # up, down or both (default)
          min_spread: 5       # optional, in the metric's own unit
          min_value: 1        # optional: ignore series below this, value and baseline both
        for: 15m
        annotations:
          summary: '{{ $labels.service }} gets {{ $value | humanize }} requests/s, unusual for this time of the week'
```

For every series of `expr`, vigil takes its values at the same time of
the week over the last `weeks` weeks (`offset 1w`, `2w`, …). Their median
is the **baseline**, and the median distance from it (scaled to read like
a standard deviation) is the **spread**. The rule fires while the value is
more than `sensitivity` spreads from the baseline: above it with
`direction: up`, below with `down`, either way with `both`. The median
rather than the average, so one odd week (an incident, a holiday) does not
move the baseline.

- The spread is at least 5% of the baseline, and at least `min_spread`. A
  series that was the same every week would otherwise have no spread, and
  any change at all would be unusual. Set `min_spread` to the size of the
  usual noise; a backtest shows quickly whether it is too low.
- A series needs half of the weeks (at least two) before it can be
  unusual: a new service is not an anomaly on its first day.
- Smooth `expr`: a rate or `avg_over_time` over 5 or 10 minutes. One
  sample is compared with one sample a week earlier.
- The metric store has to keep `weeks` weeks (its retention); with 30
  days, 4 weeks is the most.
- `$value` is the series' value now.
- The hour moves with summer time: for a week after the change, the
  weeks before are an hour off.

The rule is an ordinary metric rule underneath: the server turns
`anomaly:` into a MetricsQL expression when it reads the file, and that is
what **Alerts → Rules** shows, what runs and what **Backtest** replays.
`POST /api/v1/rules/anomaly` gives the expression for a set of options.
In Explore's alert form, tick **Alert when the value is unusual for the
hour and weekday** to make one from the query on screen.

### Composite rules: alerts made of other alerts

A group with `type: composite` holds alerts whose expression combines
other alerts' states, metric and log alerts alike, the built-in ones and
other composites:

```yaml
  - name: combined
    type: composite
    interval: 30s
    rules:
      - alert: DiskFullOutsideMaintenance
        expr: DiskAlmostFull and not on(agent) MaintenanceRunning
        labels: {severity: critical}
      - alert: ShopDegraded
        expr: HighLatency and on(service) HighErrorRate
        for: 5m
      - alert: AnyQueueStuck
        expr: QueueStuck or ConsumerDown
```

- A name stands for the alerts of that name that are **firing**. Pending
  ones do not count: their own `for` has to pass first.
- `A and B`: where an alert of A and one of B match. `A and not B`: the
  alerts of A that no alert of B matches. `A or B`: every alert of either.
  `and` binds tighter than `or`; use parentheses for anything else.
  `not` only comes after `and`: on its own it would mean "every alert but
  B", which has no labels to alert with.
- Two alerts **match** when the labels both carry have the same values,
  `severity` left out. `on(service)` matches on those labels only;
  `ignoring(instance)` on the shared ones but those. Two alerts with no
  labels in common always match: the composite then fires once while both
  fire anywhere.
- The composite's **labels**: with `and`, the labels the two have in
  common (or those of `on(...)`); with `and not`, all of the first
  alert's; with `or`, each alert's own (or only those of `on(...)`). Then
  the group's and the rule's labels. `severity` never comes from the
  alerts it combines: set it on the composite.
- `for`, `keep_firing_for`, labels and annotations work as on any alert;
  `$value` is 1.
- The rule file is refused when a composite names an alert no rule
  defines, or when composites name each other in a circle.
- A composite reads the states as they are when it runs, so it can be one
  of its group's intervals behind the alerts it combines. Composites in
  the same group that name each other run in order, in the same round.
- Composite rules are not backtested.

This is not the same as Alertmanager's `inhibit_rules`, which keep an
alert from being sent while another fires: a composite is an alert of its
own, with its own name, routing and history.

### Recording rules

`record:` instead of `alert:` stores a query's result as a new metric. In a
`type: logs` group this turns log counts into metrics you can chart cheaply.

```yaml
      - record: app:log_errors:count5m
        expr: '_time:5m level:error | stats by (app) count() as errors'
```

A metrics group with `store: history` writes what it records to the
[history store](install.md#long-term-history) instead. Its queries still
read the main store. Such a group holds recording rules only, and it
records each interval once, at its end, five minutes late. The first time
it runs, it also records the intervals the main store still keeps, up to
90 days or 2200 intervals:

```yaml
groups:
  - name: shop-orders-history
    interval: 1h
    store: history
    rules:
      - record: shop_orders_per_hour
        expr: sum(increase(shop_orders_total[1h]))
```

### What a rule can use

| Field | Meaning |
|---|---|
| `expr` | the query; in a `type: composite` group, other alerts combined ([composite rules](#composite-rules-alerts-made-of-other-alerts)) |
| `anomaly` | instead of `expr`, in a metrics group: fire when the value is unusual for the hour and weekday ([anomaly rules](#anomaly-rules-unusual-for-this-hour-and-weekday)) |
| `for` | how long it must hold before firing |
| `keep_firing_for` | keep firing this long after it stops holding |
| `labels` | added to the alert; routing matches on these |
| `annotations` | text for people |

In labels and annotations: `{{ $labels.name }}`, `{{ $value }}`, and the
functions `humanize` (1234567 → 1.235M), `humanize1024`, `humanizeDuration`
(seconds → 2h3m), `humanizePercentage` (0.153 → 15.3%), `toUpper`,
`toLower`.

### Rules that come with vigil

A server with an empty rule file still tells you when something is down.
The group **builtin** always runs:

| Alert | Fires when |
|---|---|
| `HostDown` | an agent has not reported for a minute |
| `ProbeFailing` | a check (HTTP, TCP, TLS, ping) has failed for two minutes |
| `CertificateExpiresSoon` | a checked certificate has less than 14 days left |
| `CertificateExpired` | a checked certificate has expired |
| `AgentDroppingData` | an agent had to drop data it could not send or was not allowed to |
| `SecretStoreDown` | the secret store set up under [Secrets](secrets.md) has not answered for five minutes (sealed, down, or vigil's login refused); vigil goes on with the values it read last |
| `SecretStoreLoginExpiring` | vigil's token for the secret store cannot be renewed and expires within three days |
| `ContactSecretUnreadable` | for ten minutes, a secret a contact names (`bot_token_secret: …`) could not be read while the store answers (deleted, moved, not allowed); the value read last is in use |
| `ContactLeftOut` | a contact's integration is not in use because its secret has not been read since the server started (see [Secrets from the secret store](#secrets-from-the-secret-store)) |
| `NotificationsFailing` | a contact's sends (one Telegram, one webhook, …) failed in the last 15 minutes and none succeeded; sent to the contacts that still work |
| `NotificationCheckFailing` | the scheduled delivery check of a contact (see [Checked on a schedule](#checked-on-a-schedule)) failed twice in a row |
| `CheckinMissed` | a job with a [check-in](#check-ins-jobs-that-report-when-they-finish) has not finished on time (its severity is the check-in's own) |
| `CheckinFailed` | a job with a check-in reported that its last run failed |

#### Laptops and other hosts that sleep

`HostDown` fires whenever an agent stops reporting, so a laptop pages every
time its lid closes. Give such hosts a label in their agent file (for
example `role: workstation`) and put an alert named `HostDown` in the rule
file; it then runs instead of the built-in one:

```yaml
groups:
  - name: hosts
    rules:
      - alert: HostDown
        expr: vigil_agent_up == 0 unless on(agent) last_over_time(vigil_agent_info{role="workstation"}[7d])
        for: 1m
        labels: {severity: critical}
        annotations:
          summary: 'Agent {{ $labels.agent }} stopped reporting'
      # A workstation silent for three days is not asleep.
      - alert: WorkstationSilent
        expr: vigil_agent_up == 0 and on(agent) last_over_time(vigil_agent_info{role="workstation"}[7d])
        for: 72h
        labels: {severity: warning}
        annotations:
          summary: 'Workstation {{ $labels.agent }} has not reported for three days'
```

`vigil_agent_up` is written by the server and carries only `agent`; the
agent's own `vigil_agent_info` carries its labels. `last_over_time` over a
week keeps the exception while the laptop sleeps and sends nothing.

Integrations bring their own rules, shown as `<integration>/<group>`, and
run while a profile uses the integration:

| What is down | Alert | Comes with |
|---|---|---|
| a Docker container | `ContainerDown`: it stopped with an exit code other than 0 and has not come back for two minutes. `ContainerRestarting`: more than three restarts in 15 minutes | Docker |
| a pod | `PodNotReady`, `PodCrashLooping`, `PodStuckPending` | Kubernetes node |
| a node | `NodeNotReady` | Kubernetes cluster |
| a deployment, stateful set or daemon set | `DeploymentReplicasUnavailable`, `StatefulSetNotReady`, `DaemonSetUnavailable` | Kubernetes cluster |

A container that ended with exit code 0 (a migration, a one-off job) does
not alert. Removing a stopped container ends its alert, a few minutes
after the removal. `ContainerDown` needs
agents from the version that introduced it; older ones do not report
stopped containers.

To change a built-in rule, define an alert **of the same name** in the rule
file; yours runs instead. A group named `builtin` in the rule file replaces
all of them, and with `rules: []` switches them off:

```yaml
groups:
  - name: hosts
    rules:
      - alert: HostDown                  # replaces the built-in HostDown
        expr: vigil_agent_up == 0
        for: 5m
        labels: {severity: critical}
```

`GET /api/v1/rules/builtin` returns the built-in rules as they are in the
running version, to copy from.

The same holds for the rules of an integration in use: an alert of the
same name in the rule file runs instead of the integration's. So a rule
file that carries a product's own copy of its rules (Portun's, for one)
alerts once, not twice. A group in the rule file named like the
integration's (`nginx/alerts`) replaces that whole group.

### Rules in git

The rule file is one document, so keep it in a repository and let a
pipeline upload it:

```bash
curl -fsS -X PUT -H "Authorization: Bearer $VIGIL_ADMIN_TOKEN" \
     --data-binary @rules.yaml https://vigil.example.com/api/v1/rules/config
```

The upload is refused, with the reason, if anything in it is wrong, so a
bad commit fails the pipeline and the running rules stay. The repository
then holds only what differs from the built-in rules, which change with the
version of vigil you run.

`configs/rules.example.yaml` has more rules for hosts, services, logs and
the agents themselves.

### History: going back to an earlier version

Every save of the rule file and of the contacts & routing config is kept,
with who saved it, when, and whether it was uploaded (`X-Vigil-Origin:
files`) or saved in the interface. Saving the same text again adds no
version; the last 200 are kept. The first save after an upgrade keeps the
text that was there before as version 1.

In either editor, **History** lists the versions. **Compare** shows what
the editor has that a version does not, and the reverse; **Put vN back
into the editor** loads it, and **Save** then uses it, checked like any
other save, so a version that no longer passes the checks is refused with
the reason. The history of contacts & routing holds webhook addresses and
passwords as written (but not the values of
[secrets from the store](#secrets-from-the-secret-store)), so like the
config itself only admins can read it.

## Who is told: contacts and routing

**Alerts → Contacts & routing → Edit.** This is Alertmanager's configuration
format; its documentation applies unchanged.

```yaml
route:
  receiver: team-email                 # default
  group_by: [alertname, agent]
  group_wait: 30s                      # collect related alerts before the first message
  group_interval: 5m
  repeat_interval: 4h                  # remind while still firing
  routes:
    - matchers: [severity="critical"]
      receiver: oncall

receivers:
  - name: team-email
    email_configs:
      - to: ops@example.com
        send_resolved: true
  - name: oncall
    webhook_configs:
      - url: https://hooks.example.com/pager

inhibit_rules:                         # a down host does not also page for what runs on it
  - source_matchers: [alertname="HostDown"]
    target_matchers: [severity="warning"]
    equal: [agent]
```

Email, Slack, webhooks, PagerDuty, Opsgenie, Microsoft Teams, Telegram and
the rest of Alertmanager's receivers work. `configs/alerting.example.yaml`
is a fuller example.

> On a new server the only contact is a placeholder called `none`: alerts
> are evaluated and shown, but nobody is notified until you add a receiver.

Passwords and webhook URLs written in this configuration are stored on
the server as written (in the database and in the config's
[history](#history-going-back-to-an-earlier-version)). To keep a secret
out of it there are two ways.

### Secrets from the secret store

With a [secret store](secrets.md) set up, any secret field of a contact
(`bot_token`, a webhook `url`, `api_url`, `auth_password`,
`routing_key`, `http_config`'s `password` or `credentials`, …) can name a
secret there instead of holding it: add `_secret` to the field's name and
give the secret's path under the mount and the field in it, as
`path#field`:

```yaml
receivers:
  - name: telegram
    telegram_configs:
      - bot_token_secret: alerts/telegram#bot_token
        chat_id: -1001234567890
  - name: oncall
    webhook_configs:
      - url_secret: alerts/oncall#webhook_url
```

Only the name is saved. vigil reads the value when the configuration is
applied, keeps it in memory, and puts it into the copy it gives the
alerting engine; nothing is written to a file. Which fields are secret is
Alertmanager's own list (a Telegram `api_url` is not, a Slack `api_url`
is); a `_secret` field next to the same field or its `_file` is refused.

**Secrets in contacts** (on the same tab) lists every secret field of the
saved configuration: whether it is written in or comes from the store,
and, for the store, whether the secret is there, its version and its last
four characters. Never the value. Per field:

- **Move to the store…** writes the value that is written in into the
  store (by default `alerts/<contact>`, field `<integration>_<field>`, such
  as `telegram_bot_token`), changes only that line of the configuration to
  the `_secret` form, saves it as a new version and applies it. The value
  is also taken out of the config's saved versions (replaced with
  `<moved to the secret store: …>`), unless the configuration still holds
  it elsewhere.
- **Type a new value** writes a value you type into the store, for a field
  that is written in or one that already comes from the store (to rotate
  a token).
- **Choose** points the field at a secret that is already in the store; it
  must be there and readable.

Each change asks for your password again (or the admin token, if you
signed in with it), and needs a login for the store that may write there
(read is enough for **Choose**). Contacts that are written in keep working
as before; nothing is moved unless you ask.

How it behaves:

- **Saving** a configuration (in the editor, by upload or by putting back
  a version) reads every secret it names fresh; one that is not there or
  cannot be read is refused with the reason, and the running configuration
  stays. So do **Send test** and **Who would be told** on unsaved text.
- **Every minute** the secrets are read again; when one changed (a rotated
  token), the configuration is applied again, so a new value is in use
  within a minute without a restart. A value that makes the configuration
  invalid (a URL that does not parse) is not applied; the running one stays
  and the server log says why.
- **When the store does not answer**, the values read last stay in use and
  `SecretStoreDown` fires. When the store answers but a secret is gone or
  not allowed, the last value stays in use and `ContactSecretUnreadable`
  fires.
- **After a restart while the store is down** there is no value to use
  (values are never kept on disk). The server starts anyway, without the
  integrations whose secret is missing; the other contacts work, the page
  shows the field as *not in use*, and `ContactLeftOut` fires. Once the
  store answers, they are put back within a minute, and alerts still
  firing then reach them at their next group interval.
- The secret store cannot be removed while the configuration names
  secrets in it.

### Secrets in files

Without a secret store, use the `_file` form most receivers have and put
the secret in a file only the server can read:

```yaml
receivers:
  - name: telegram
    telegram_configs:
      - bot_token_file: /etc/vigil/telegram-token   # the file holds just the token
        chat_id: -1001234567890
        parse_mode: HTML
        send_resolved: true
        message: |-
          {{ if eq .Status "firing" }}🔴 <b>FIRING</b>{{ else }}🟢 <b>resolved</b>{{ end }}
          {{ range .Alerts }}<b>{{ .Labels.alertname }}</b> [{{ .Labels.severity }}] on {{ .Labels.agent }}
          {{ .Annotations.summary }}
          {{ end }}
```

A `_file` is read each time a message is sent, so changing the secret
needs no restart. In a container, mount a **directory** with these files
(`./notify:/etc/vigil/notify:ro`), not each file on its own: most editors
save a file by replacing it, and a container that mounted the single file
keeps seeing the old one until it is restarted.

### Did the message get through?

**Alerts → Contacts & routing → Delivery** lists every way a contact is
reached (its Telegram, its second webhook, …) with how many messages went
out and how many failed since the server started, when the last one got
through, and the last failure with its error. Addresses in the errors are
cut to their host, so a token in a URL does not show. The same counts are
the metric `vigil_notifications_total{receiver, integration, index,
result}`, and the built-in `NotificationsFailing` alert fires when one of
them only fails. Give important alerts two contacts, so that one can tell
you when the other stops working.

Every integration of the contacts in use is listed, also before it has
sent anything. **Send test** on a row sends one message through that
integration only: an alert `VigilTest` with severity `info` that says who
sent it, past routing, grouping and silences, so testing the chat does not
also message the pager. The answer shows next to the button (delivered, or
the error the other side gave), and the attempt is counted like any other.
One integration can be tested once every ten seconds.

### Checked on a schedule

A contact that broke weeks ago is otherwise found when an alert does not
arrive. So vigil checks every integration of the contacts in use by itself,
in two ways, shown in the **Check** and **Proved** columns:

- **A check that posts nothing**, every 15 minutes. For Telegram, vigil
  asks the Bot API whether the token is valid and the bot can see the chat
  (`getChat`), so a revoked token or a bot removed from the group shows up.
  For Slack-style, webhook, Discord, Teams and Mattermost contacts it
  reaches the address: DNS, a connection and the TLS handshake, without
  sending a request. Email connects to the mail server. Kinds where nothing
  can be checked without sending (PagerDuty, Opsgenie, a webhook whose URL is
  a template, …) say **no silent check**; after a restart every row says
  **not checked yet** until the first round, a minute after the start.
  Neither is ever shown as working. Two failed checks in a row raise
  `NotificationCheckFailing`.
- **A real message**, once a week by default: an alert `VigilDeliveryCheck`
  with severity `info` through that integration alone, without sound on
  Telegram. It is sent only when nothing else got through that
  integration for the whole week: a delivered alert or a **Send test**
  proves the path just as well and moves the next one back. A new contact
  gets its first one a week after it appears, not at once. When it fails,
  the error shows under **Proved**, it counts as a failed send (so
  `NotificationsFailing` fires), and it is tried again an hour later.
  When each integration was last proved is kept on disk, so a restart does
  not send a round of messages.

```yaml
# server config; "0s" turns either part off
delivery_checks:
  interval: 15m       # the check that posts nothing
  send_interval: 168h # the real message, when nothing else got through
```

The state is also the metric `vigil_notification_check{receiver,
integration, index, state}` (`ok`, `failing`, `cannot_check`,
`not_checked`). These checks run inside the server: if the server itself is
down, nothing can tell you. For that, have an outside uptime check watch the
server's `/healthz`.

### Who would be told?

**Who would be told** on the same tab takes the labels of an alert
(`alertname=HostDown severity=critical agent=web-1`) and shows which
contacts the routing in use sends it to, on which route, how it is grouped
and how long it waits, with a Send test for each integration. Nothing is
sent until you press one. It also says when a silence in effect now covers
those labels. Inhibit rules are not considered: they depend on the other
alerts that fire.

In the editor, **Try this text before saving** does the same with the text
as it stands: the routing and contacts you are writing, tested before
anything is saved. Such a test is not counted under Delivery.

### Slack

In Slack, create an app with an **incoming webhook** for the channel
(api.slack.com/apps → your app → Incoming Webhooks) and put its URL in a
file on the server. The URL is the whole secret: anyone who has it can post
to the channel.

```yaml
route:
  receiver: slack-ops                  # everything goes to #ops-alerts ...
  group_by: [alertname, agent]
  routes:
    - matchers: [severity="critical"]  # ... and what is critical to #oncall instead
      receiver: slack-oncall

receivers:
  - name: slack-ops
    slack_configs:
      - api_url_file: /etc/vigil/slack-ops-webhook   # the file holds just the URL
        send_resolved: true
        username: vigil
        title_link: '{{ reReplaceAll "/alertmanager$" "" .ExternalURL }}/#/alerts'
        fallback: '{{ template "slack.default.title" . }}'   # the text of the push notification
        text: |-
          {{ range .Alerts }}{{ if eq .Status "resolved" }}:white_check_mark: {{ end }}*{{ .Labels.alertname }}*{{ with .Labels.agent }} on `{{ . }}`{{ end }}: {{ .Annotations.summary }}
          {{ end }}
  - name: slack-oncall
    slack_configs:
      - api_url_file: /etc/vigil/slack-oncall-webhook
        send_resolved: true
        username: vigil
        title_link: '{{ reReplaceAll "/alertmanager$" "" .ExternalURL }}/#/alerts'
        fallback: '{{ template "slack.default.title" . }}'   # the text of the push notification
        text: |-
          <!channel>
          {{ range .Alerts }}{{ if eq .Status "resolved" }}:white_check_mark: {{ end }}*{{ .Labels.alertname }}*{{ with .Labels.agent }} on `{{ . }}`{{ end }}: {{ .Annotations.summary }}
          {{ end }}
```

- Set `title_link`, `fallback` and `text` as above. Left alone, the title
  and the push notification link to Alertmanager's own web page, which
  vigil does not have, and the message has no text, only a title like
  `[FIRING:2] DiskAlmostFull web-01`. The
  link above opens vigil's Alerts page; it relies on `external_url` in the
  server config being the address people use.
- A webhook belongs to one channel, so a second channel is a second
  webhook. `channel:` only has an effect with the old "legacy" webhooks and
  with a bot token.
- With a bot token instead (`app_token_file: /etc/vigil/slack-token` in
  place of `api_url_file`, scope `chat:write`, the bot invited to the
  channel) one token serves every channel, and each receiver names its own
  with `channel: '#ops-alerts'`.
- The bar next to the message is red while firing and green once resolved.
  `<!channel>` notifies everyone in the channel; leave it out where that is
  too loud.

### Portun Chat, Mattermost and other Slack-compatible chats

Chats that take Slack's incoming-webhook format work with the same
`slack_configs` as above; only the URL changes.

- **Portun Chat:** in the channel (say `#alerts`), **⚙︎ → Webhooks → Add
  webhook**, name it `vigil`, copy the URL (it is shown once) into
  `/etc/vigil/portun-chat-webhook` and use the Slack receiver above with
  `api_url_file: /etc/vigil/portun-chat-webhook`. The message posts into the
  webhook's own channel whatever `channel:` says. `<!channel>` only
  notifies everyone when the webhook was made with **May notify
  everyone**. Portun Chat takes about one message a second per webhook, which
  Alertmanager's grouping stays well under.
- **Mattermost** and **Rocket.Chat:** an incoming webhook for the channel,
  used the same way.

When vigil and the chat run on the same Docker host, the chat's internal
address in the webhook URL (for example `http://portun-chat:7470/hooks/…` on a
shared network) keeps alerts flowing when the public edge in front of the
chat is down.

An internal address also avoids a web application firewall at the edge,
which may refuse the line breaks in an alert's text (the chat answers 403).

To check a contact without waiting for trouble, press **Send test** on its
row under Delivery (see [Did the message get through?](#did-the-message-get-through)).
To test the whole way, routing included, hand Alertmanager an alert
yourself; it goes the same way a real one does:

```bash
curl -X POST -H "Authorization: Bearer $VIGIL_ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '[{"labels":{"alertname":"Test","severity":"info"},"annotations":{"summary":"test"}}]' \
  https://vigil.example.com/alertmanager/api/v2/alerts
```

## Silences

A silence holds back notifications for alerts whose labels match, for a
chosen time, with a reason.

- **Silence** on an alert's row fills in its labels.
- **Silences → New silence**: one matcher per line.

  ```
  alertname=DiskAlmostFull
  agent=~db-.*
  ```

`amtool` works too, since the server exposes Alertmanager's API:

```bash
amtool --alertmanager.url=https://vigil.example.com/alertmanager silence add alertname=HostDown agent=web-01 -c "maintenance" -d 2h
```

(give it the admin token with `--http.config.file`).

### Ignoring alerts

Some alerts are wrong on purpose: a backend switched off, a host kept for
tests. **Ignore** on an alert's row keeps such alerts quiet until you say
otherwise, so nobody has to silence them again every week. The form starts
from the alert's labels (severity left out, so a change of severity stays
ignored); widen it to cover more, for example `alertname=~Haproxy.*` for
every HAProxy alert of one backend. A reason is required.

An ignore is a silence vigil keeps renewing (a month at a time, renewed
before it ends, made again if someone ends it under Silences). Ignored
alerts are listed at the top of **Silences**; **Stop ignoring** ends it,
and the alerts notify again at once if they fire. The contacts are told
once, when the ignore is made.

For alerts that should never exist, changing the rule (or the HAProxy
backend) is still the better fix; an ignore is for "off for now, maybe for
long".

### Who hears about a silence

Alertmanager itself says nothing about a silenced alert. vigil adds two
messages, sent to the contacts the alerts are routed to:

- **When a silence is made**: who silenced what, until when, and the
  comment. It goes to the contacts of the alerts the silence covers at that
  moment. If it covers none yet (planned work), it goes to the contacts an
  alert with the silence's own labels would reach. The message is an alert
  named `AlertsSilenced` with severity `info`, so routing and templates
  treat it like any other.
  A message template of your own can give it a heading that is not
  "firing":
  `{{ if eq .GroupLabels.alertname "AlertsSilenced" }}Silenced{{ else }}…{{ end }}`.
- **When an alert ends while silenced**: a "resolved" message with the note
  that it ended while silenced, but only to contacts that had been told it
  was firing (and whose receiver has `send_resolved`). An alert that began
  and ended inside a silence was never announced, so its end is not either.

When a silence ends and the alert still fires, Alertmanager notifies as
usual; nothing extra is sent.

A silence made by someone signed in carries their account name, whatever
the request says. A script using a token may name whom it acts for.

Good to know: what was announced is remembered in the server's memory.
After a restart of the server, alerts that end while silenced do so
quietly. `notify_silences: false` in the server config switches both
messages off.

## Maintenance windows

Planned work (an upgrade, a weekly backup that loads the disks) makes
alerts that nobody needs to hear about. A **maintenance window** silences
the alerts it covers while it runs, and tells their contacts once when it
starts.

**Alerts → Maintenance → New window** (admins):

- **What the work is**: shown in the notification and on the status page.
- **Which alerts**: matchers as for a silence, one per line, all of which
  must match: `agent=db-1`, `alertname=~Host.*`, `service=shop-api`.
- **When**: once (from, until; at most 31 days), or every week on chosen
  days at a time of day, for a length (at most a week), in a time zone
  (yours by default, so summer time is followed).

While a window runs, vigil keeps a silence for it (Silences shows it,
made by `maintenance:<name>`, with the title as its comment), so it works
exactly like one made by hand: no notifications, incidents marked
silenced, and the message about the silence to the alerts' contacts
([Who hears about a silence](#who-hears-about-a-silence)). Each weekly run
gets its own silence. Changing a running window changes its silence at
once; moving it away or deleting it ends the silence at once, and alerts
that still fire notify again.

Not yet: a window does not take its time out of SLO budgets or out of
recovery numbers.

## Status page

`/status` on the server is a plain page (no script, refreshes every
minute) for the people who use your services: one banner, the
components and their state, notices you write, the maintenance running now
or in the next 7 days, and each component's last 90 days.

**Alerts → Status page → Edit components** (admins) holds its settings:

```yaml
title: Shop status
public: false          # true: anyone with the link sees /status, without signing in
components:
  - name: api
    title: API
    description: What the apps talk to
    matchers: [service=shop-api]
  - name: website
    title: Website
    group: Shop          # components with the same group are listed under it
    match_any:           # an alert matching all of any one set is about it
      - ['alertname=ProbeFailing', 'probe=shop-home']
      - ['alertname=HaproxyBackendDown', 'proxy=shop_web']
      - ['container=~shop-web|shop-assets']
```

A component's state comes from the alerts whose labels match all of its
`matchers`, or all of any one set in `match_any`: one service is usually
seen through several kinds of alert (its proxy backend, its containers,
its scrape job or probe), and those carry different labels. Components
with a `group` are listed under that heading, in the order of the file.
A component with `internal: true` is shown only to signed-in users: on a
public page, keep the parts behind your services (a secret store, the
proxy in front, the server itself, the monitoring) out of view, and let
the customer-facing components follow them through their matchers
instead. The banner of the public page follows only what it shows. The
page asks search engines not to list it.
The state: a **critical** one firing is an *outage*, a warning a
*degradation*; alerts held back by a [maintenance
window](#maintenance-windows) show as *maintenance*; alerts silenced by
hand and `info` alerts do not count. The day bars keep each day's worst
state (UTC).

**New notice** writes what people should know: a title, an impact (none,
minor, major), the components it is about, and a message. **Update** adds
the next step (identified, monitoring, ...) until **resolved**; resolved
notices stay on the page for 7 days. An open notice makes the banner at
least *degraded* (minor) or *outage* (major).

What the page never shows: alerts, their labels, hosts, matchers or who
wrote a notice. On a public page, notices and maintenance
titles are what people read: say what they notice and when it is fixed,
not which software, version or weakness is behind it. Only the titles and messages you wrote and the states.
While `public` is false only signed-in users see it.

### Email updates

People can subscribe to a **public** page by email: the form at the bottom
of `/status` takes an address and, under *Only some components*, the
components they care about (none ticked: all of them). It is offered when
the page is public, [email](email.md) is set up and `external_url` is set
(the links in the mails point there); otherwise the page says updates by
email are not available. An internal page offers no form: its readers are
signed in and have vigil's own alerts, and a mail would carry the page's
state to an address nobody checked. While a page is internal no update
mail is sent; its subscribers are kept and hear again once it is public.

- **Double opt-in.** vigil mails a link to confirm, signed and good for
  two days; nothing is stored for an address until its owner follows the
  link and presses Confirm. Opening a link only shows a button, so mail
  scanners and link previews change nothing.
- **What is mailed**: a component going *down* (outage), *degraded* or
  *back to normal* from either, and a notice posted, updated or
  resolved. Maintenance coming and going is not mailed (the page shows it
  ahead). Internal components are never in a mail. A notice about some
  components goes to those who chose one of them; a notice about none to
  everyone.
- **One mail per burst.** A change waits two minutes: changes in that
  time go in one mail, and a change that undoes itself (down and back
  within the two minutes) is not mailed at all. Two update mails are at
  least five minutes apart; what happens meanwhile goes in the next one.
- **Stopping them.** Every update mail ends with a link that stops them,
  without signing in, and carries `List-Unsubscribe` with one-click
  unsubscribe (RFC 8058), so mail programs can offer their own button.
- **Limits.** Ten subscribe requests an hour from one client address, three
  confirmation mails a day to one address, 300 an hour in all, and at most
  5,000 subscribers. The answer to the form is the same whether an address
  is new, already subscribed or over its limit, so nobody learns who is
  subscribed.
- **Sending.** Mail goes through an outbox in vigil's database, sent by its
  own loop: neither the form nor the alerts wait for the relay. A failed
  mail is tried again after 1, 5 and 15 minutes, an hour and three hours,
  then dropped and logged. Logs show addresses shortened (`p***@example.com`).

**Alerts → Status page → Email subscribers** (admins) lists the confirmed
addresses with their components and since when, how many mails wait and
the last error, and **Remove** stops one.

## On-call schedules

**Alerts → On-call** says who is on call, now and for the next two weeks.
A schedule is a rotation of this server's users (add them on the Users
page first):

- **Layers**: each rotates through its people **daily**, **weekly** or
  **every N hours**, handing off at a local time of day in the schedule's
  time zone (a 09:00 handoff stays at 09:00 across daylight saving). A
  weekly layer hands off on the weekday of its first shift. **Only shifts
  starting on** limits a layer to some days: a weekend layer of
  Saturday and Sunday. Where several layers have someone, the top one
  wins.
- **For alerts whose labels match** (`team=shop`): the alerts the schedule
  covers; empty covers every alert.
- **Overrides** put one person on call for a stretch, over every layer:
  swapping a shift, covering a day off. Admins can put anyone on call;
  everyone else can **take over** for themselves, and remove their own
  overrides. Of overlapping overrides, the one made last wins.

Every alert a schedule covers gets the annotation **`oncall`**: the name of
the person on call when the alert was sent (`ana`, or `ana (ops), ben
(db)` when several schedules cover it). Use it in your message templates:

```yaml
text: '{{ range .Alerts }}{{ .Annotations.summary }}{{ with .Annotations.oncall }} · on call: {{ . }}{{ end }}{{ end }}'
```

### Paging the person on call

**Page the person on call** on a schedule (for critical alerts, or for
warnings and critical alerts) sends whoever is on call a message when an
alert the schedule covers starts firing: once per alert, with its summary
and its "I'm on it" link. Alerts that start together go out as one
message. Alerts already firing when paging is switched on, silenced ones
and those below the chosen severity do not page.

How each person is reached, at the top of **Alerts → On-call** (everyone
sets their own; admins anyone's), with **Send me a test page**:

- **Email**, through the [Email settings](email.md).
- **Telegram**: a chat id. Create a bot with @BotFather, put its token in
  the secret store and choose it under **Secrets** as *Telegram bot
  token*; each person writes to the bot once and reads their chat id from
  `https://api.telegram.org/bot<token>/getUpdates`. A server that cannot
  reach Telegram can use a Bot API server of its own: `telegram_api` in
  the server config.

**Recent pages** lists each page: the alert, who was paged and how each
way went. A page that got through nowhere is tried again at every look
(each 30 seconds) for ten minutes after the alert started; "nobody on call"
and "no contact method" are recorded and shown, so a gap in the schedule
is seen.

### Escalation

**Escalate when nobody says "I'm on it"** on a paging schedule: if the
page is not acknowledged within **after** minutes (the incident's "I'm on
it", from the link in the page or on Home), vigil pages the people you
name and whoever is on call on another schedule (a backup rotation).
**And again** repeats that every *after* minutes, up to five times, while
the alert fires and nobody has acknowledged. Each escalation is in
**Recent pages** and noted on the incident.

The acknowledge page gets an **Escalate** button next to **I'm on it**:
whoever is paged and needs help pages the next level at once, whether or
not the incident is acknowledged.

Pages and escalations also carry the acknowledge link for alerts posted
straight to the Alertmanager API (those do not get the `ack_url`
annotation otherwise).

Not yet: calls or SMS.

## Check-ins: jobs that report when they finish

A backup, a cron task or a nightly export runs on a schedule, and nothing
notices when it stops. A **check-in** fixes that: the job calls vigil when
it finishes, and vigil alerts when the call does not come in time, or when
the call says the job failed.

1. **Alerts → Check-ins → New check-in**: a name, how often the job runs
   (`24h`, `15m`), how late it may be (`30m`), and the severity of its
   alerts. Admins only.
2. vigil shows the check-in's **token** once, with the commands to add to
   the job. Keep it in a file only the job can read.
3. At the end of the job:

   ```bash
   curl -fsS -m 10 --retry 3 -H "Authorization: Bearer $(cat /etc/vigil/nightly-backup.token)" \
     "https://vigil.example.com/api/v1/checkins/nightly-backup/ping?exit_code=$?"
   ```

   `exit_code=0` (or no parameter) is a success, any other code a failure.
   `?result=fail` says it failed without a code. Optionally call
   `?result=start` when the job begins: vigil then shows how long it took.

| State | Means |
|---|---|
| waiting for the first call | made, never called yet |
| ok | the last run finished and succeeded, and the next is not due yet |
| running | it called `start` and has not finished yet |
| late | no run has finished for "runs every" plus "may be late by" (since the check-in was made, if it never called). Raises `CheckinMissed` |
| failed | the last finished run failed. Raises `CheckinFailed` until a run succeeds |

Clicking a check-in's name shows its last 100 calls: when, ok, failed or
started, how long the run took, the exit code, and the address it came
from. **New token** replaces the token (the old one stops working at
once); **Delete** removes the check-in and its history.

A token only reports for its own check-in, and only to the ping URL; it
reads nothing. The ping accepts `GET` too, for tools that can only fetch a
URL, but the token always goes in the `Authorization` header, never in the
URL, so it does not end up in proxy logs. The state is written every 30
seconds as `vigil_checkin_state{checkin, state, severity}`, with
`vigil_checkin_last_done_timestamp_seconds` and
`vigil_checkin_duration_seconds`, for dashboards and rules of your own.

## Alerts that do not come from a rule

Each [service level objective](slo.md) brings its own burn-rate and budget
alerts (`SLOBurnFast`, `SLOBurnSlow`, `SLOBudgetExhausted`), generated from
the SLO and listed under Rules as the groups `slo:<name>` and
`slo:<name>:alerts`. Change them by changing the SLO.

Security detections from agents ([Runtime events](security.md)) are raised
as alerts the moment they arrive, named after the rule that matched, with a
link to the capture if there is one. They clear ten minutes after the last
detection.

## Incidents

Every firing alert, from a rule or from a detection, is also an
incident, which is what the [Home](home.md) page lists. Pending alerts
are not. An incident is one thing that
is wrong, with a history:

- **One per alert.** Two alerts on the same host that differ in any label
  are two incidents.
- **A host that is down holds its other incidents.** While `HostDown`
  fires for an agent, that agent's other incidents (its containers,
  checks, detections) are listed under it instead of beside it, and come
  back on their own when it reports again. The same holds for a HAProxy
  backend and its servers. Correlation goes no further than that.
- **An SLO's alerts are about the SLO**, not a host: they are incidents of
  kind SLO, listed next to the alert that causes the burn (a failing check,
  say), not under it. One is the cause, the other what it costs.
- **Open, acknowledged, resolved.** An admin can acknowledge an incident
  with a comment ("someone is on it"). It is resolved a minute after its
  alert ends. If the same alert comes back within 30 minutes it is the
  same incident, reopened (and needs acknowledging again); later, it is a
  new one.
- **Silenced** incidents stay listed, marked, below the others.
- **If the server cannot read its alerts,** nothing is resolved: no data
  is not the same as all clear.
- Resolved incidents are kept for 30 days.
- **Security incidents** (a runtime detection, or a rule with the label
  `category: security`) are linked to others **about the same address,
  user or host**, and ask for a **verdict** (real, false alarm, benign)
  once closed; the verdicts give each rule a false-alarm rate. A rule
  names what its alerts are about with the annotation `entities`. See
  [Entities](security.md#entities) and [Verdicts](security.md#verdicts).

### Working an incident

Click an incident on Home to open it. Admins can:

- **Name who leads it** (Led by) and **change its severity**.
- **Add an update** for the others: what was found, what is being tried.
  Updates go into the incident's **timeline**, together with its history
  (opened, acknowledged, silenced, ...) and the configuration changes made
  in vigil from an hour before it began until it ended.
- **Declare an incident** (Home → Needs attention) for something people
  noticed before any alert did, or that no alert covers. A declared
  incident has no signal to end it: it stays open until someone
  **resolves** it, with what fixed it. Its declarer leads it at first.

### Postmortem

At the bottom of an incident, **Draft from the timeline** writes a
postmortem from what vigil recorded: the template's headings, the
incident's facts (severity, when it began and ended, how long it lasted,
who acknowledged and after how long, who led it) and the timeline as a
table, with the rest left for you to write. **Draft with AI** (when an AI
provider is set up, see [Explaining incidents](home.md)) has the model
fill in every section from those facts only, blameless, writing
"Unknown: to fill in" where the record says nothing; it is counted with
the other AI calls and their cost. Edit it in place, **Save**, and
**Download .md** to share it. Drafting again replaces the text.

The template is Markdown with `{{title}}` and `{{timeline}}` where those
go; `PUT /api/v1/postmortem/template` changes it (admin):

```markdown
# Postmortem: {{title}}
## Summary
## Impact
## Timeline
{{timeline}}
## Cause
## What went well
## What went badly
## Actions
```

### "I'm on it" from the notification

Every alert carries an annotation `ack_url`: a link to a small page where
whoever got the message says who they are and acknowledges the incident,
without signing in to vigil. Opening the link changes nothing (chat apps
fetch links to preview them); only the button does. The link is signed by
the server, works only for that alert's incident and for 7 days, and the
acknowledgement records the name given and the address it came from.

Put it in your message template to use it, for example in a Telegram
`message`:

```
{{ range .Alerts }}{{ .Annotations.summary }}
{{ if .Annotations.ack_url }}<a href="{{ .Annotations.ack_url }}">I'm on it</a>{{ end }}
{{ end }}
```

The annotation `investigation` is one line of what vigil found when the
alert fired: the likeliest cause, what degraded and what changed in the
alert's own service or container just before ([Investigation](home.md#investigation)). Add
`{{ with .Annotations.investigation }}{{ . }}{{ end }}` to the template to
send it along.

It needs `external_url` set in the server's config. Anyone who has the
message can acknowledge with it, so keep alert messages in places only
your team reads.

The briefing also says how complete it is: how many agents report, which
rules cannot be evaluated, how many silences are in effect. Each person
has a "seen up to" marker, so the briefing can say what happened since
they last looked.

## Good to know

- Rules see data about 30 seconds late (see [Explore](explore.md)).
- Pending and firing alerts, silences, and the record of what was already
  notified all survive a server restart.
- Removing a rule ends its alerts at once: they leave the Alerts page, and
  contacts that get "resolved" messages get one. Editing a rule's
  expression keeps its alerts; they go on, or end, by what the new
  expression returns.
- Firing and pending alerts are also stored as the metric
  `ALERTS{alertname, alertstate}`, so they can be charted.
- A rule file can only be saved while both stores are reachable, because
  each expression is test-run.
