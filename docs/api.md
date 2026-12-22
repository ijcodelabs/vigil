# API

Everything the interface does goes through this API, on the server's
address.

## Signing requests

```bash
curl -H "Authorization: Bearer $VIGIL_ADMIN_TOKEN" https://vigil.example.com/api/v1/agents
```

- The **admin token** may do everything.
- A **read-only token** (Users → Read-only tokens, `vgr_…`) may read what
  a viewer can and change nothing. It is the one to give a script that
  only pulls numbers, or [Grafana](grafana.md). `GET` `POST /api/v1/tokens`
  and `DELETE /api/v1/tokens/{id}` manage them (admins); a new token's
  value is in the answer to the `POST` and nowhere afterwards.
- An **issuer token** (Users → Read-only tokens → It may: only issue
  evidence grants; `"scope": "issue"` in the `POST`) reads nothing. It may
  only issue [evidence grants](#evidence-grants).
- A browser session (cookie) works too; requests that change something must
  then carry the header `X-Vigil-CSRF: 1`.
- **viewer** accounts may read; **admin** accounts may change.
- Agents use their own token or the shared ingest token, and only on the
  ingest endpoints.

Errors come back as plain text with a 4xx or 5xx status.

## Querying

| | |
|---|---|
| `GET` `POST /api/v1/query`, `/query_range`, `/series`, `/labels`, `/label/{name}/values` | the Prometheus query API, answered by the metric store |
| `GET` `POST /api/v1/logs/query` | LogsQL; one JSON object per line. Parameters `query`, `start`, `end`, `limit` |
| `…/logs/hits` | counts over time (`step`) |
| `…/logs/stats_query`, `…/logs/stats_query_range` | numbers computed from logs, in Prometheus' response format |
| `…/logs/tail` | a stream of matching lines as they arrive |
| `…/logs/streams`, `stream_field_names`, `stream_field_values`, `field_names`, `field_values` | what there is to filter on |
| `GET` `POST /select/logsql/…` | the same log operations under the log store's own paths, for tools that expect a VictoriaLogs |
| `GET /api/v1/metadata`, `/api/v1/status/buildinfo` | asked by tools that speak Prometheus' API |

```bash
curl -H "Authorization: Bearer $T" --data-urlencode 'query=up == 0' https://vigil/api/v1/query
curl -H "Authorization: Bearer $T" --data-urlencode 'query=level:error' --data-urlencode 'limit=20' https://vigil/api/v1/logs/query
```

Traces: `GET /api/v1/traces/jaeger/api/…` (the trace store's Jaeger query
API) and `GET` `POST /api/v1/traces/query` (LogsQL over spans); see
[Services and traces](apm.md#finding-traces-yourself).

### Which fields exist

| | |
|---|---|
| `POST /api/v1/attributes/logs` | every field of the log lines a LogsQL `query` matches between `start` and `end` (Unix seconds or RFC 3339): how many lines carry it, a type guessed from its values (`number`, `bool`, `string`) and its five most common values with counts |
| `POST /api/v1/attributes/spans` | the same over the trace store's spans (`span_attr:…`, `resource_attr:…`, `name`, …); 501 without a trace store |

The answer is `{"total", "attributes": [{"name", "hits", "type", "values":
[{"value", "hits"}]}], "more", "errors"}`, the 40 most common fields; `more`
counts the rest, `errors` names a field whose values the store would not
count. The store's own fields (`_msg`, `_time`, `_stream`, `_stream_id`)
are left out. It costs one query to the store per field.

### OTLP JSON

Files in OTLP's JSON encoding (the OTLP/HTTP JSON form: camelCase names,
trace and span ids in hex, 64-bit numbers as strings, enums as numbers).

| | |
|---|---|
| `POST /api/v1/otlp/export/logs` | `{"lines": [ … ]}`, lines as `/api/v1/logs/query` answers them (up to 5000), as an `ExportLogsServiceRequest`: a resource per stream (`service` back to `service.name`, the agent as `vigil.agent`), a scope per `logger`, `level` as severity, `trace_id`/`span_id` as the record's ids, the other fields as string attributes |
| `POST /api/v1/otlp/export/metrics` | `query`, `start`, `end`, `step`: the range query's result as an `ExportMetricsServiceRequest`, one gauge per metric name with the series' labels as attributes and the query as its description. Up to 2000 series and 500 000 points |
| `GET /api/v1/otlp/export/traces/{id}` | the whole trace from the trace store as an `ExportTraceServiceRequest`, read through its Jaeger API (times in microseconds; `span.kind`, `otel.status_code`, `otel.scope.name` back to their OTLP fields) |
| `POST /api/v1/otlp/import` | the body is an OTLP JSON file, up to 10 MB: one export request, or one per line as a collector's file exporter writes them, of any of the three kinds. Nothing is stored; the answer is `{"logs": [lines as /logs/query answers them], "logs_total", "metrics": [series as /query_range answers them], "from", "to", "traces": [traces as the Jaeger API answers them], "notes"}`, named as the OTLP receiver would have named them. A file that is not OTLP JSON gets a 400 that says why |

Ids written in base64 (what protobuf's own JSON mapping writes) are read
too. The export routes answer with `Content-Disposition: attachment`.

```bash
curl -H "Authorization: Bearer $T" -OJ https://vigil/api/v1/otlp/export/traces/4bf92f3577b34da6a3ce929d0e0e4736
curl -H "Authorization: Bearer $T" -OJ --data-urlencode 'query=up' -d start=1765440000 -d end=1765443600 -d step=60 https://vigil/api/v1/otlp/export/metrics
curl -H "Authorization: Bearer $T" --data-binary @trace.otlp.json https://vigil/api/v1/otlp/import
```

## Rules and alerts

| | |
|---|---|
| `GET` `PUT /api/v1/rules/config` | the rule file (YAML). `PUT` replaces it; refused with the reason if invalid |
| `GET /api/v1/rules` | groups, each rule's health and alerts |
| `GET /api/v1/rules/calibration?range=1d\|7d\|30d` | how each alert rule behaved, from the `ALERTS` series: `rules` (each: `alert`, `group`, `type`, `severity`, `query`, `for`, `health`, `error`, `firings`, `flaps`, `blips`, `series`, `firing_seconds`, `share`, `median_seconds`, `last_firing`, `verdicts`: `failing`, `always`, `noisy`, `flapping`, `never`), `step_seconds`, `flaps_counted` |
| `POST /api/v1/rules/backtest` | `{"expr", "for"?, "keep_firing_for"?, "interval"?, "hours"?}`: how often a metric alert rule would have fired over the last `hours` (1 to 168, default 72), one evaluation per `interval` (default `1m`): `firings` (labels, `pending`, `started`, `ended`, `lasted_seconds`, `peak`; newest first, at most 200), `total`, `alerts`, `blips` (met but not for `for`), `firing_seconds`, `firing_now`, `evaluations`, `step_seconds`, `coarse`, `series`; nothing is saved; viewer |
| `POST /api/v1/rules/anomaly` | `{"expr", "weeks"?, "sensitivity"?, "direction"?, "min_spread"?, "min_value"?}`: the MetricsQL an anomaly rule with these options runs (`expr`), and the options with their defaults filled in (`anomaly`); for testing or backtesting one before it is saved; viewer |
| `GET /api/v1/rules/builtin` | the rules that come with vigil (YAML), as they are in the running version |
| `GET /api/v1/alerts` | pending and firing alerts |
| `GET` `PUT /api/v1/alerting/config` | the Alertmanager configuration (YAML); admin only. A field written `<field>_secret: path#field` names a secret in the secret store; a save whose secrets cannot all be read is refused (400; 409 with no store set up) |
| `GET /api/v1/alerting/secrets` | every secret field of the saved configuration, never a value: `location` (e.g. `receivers/0/telegram_configs/0/bot_token`), `receiver`, `integration`, `index`, `field`, `line`, `ref` (`{path, field}` when it comes from the store), `status` (found, version, last four characters, error; read fresh), `left_out` (not in use for want of a value), `read_error`, `suggested` (where Move would put it); plus `store`, `mount` and `digest` (of the configuration's text); admin only |
| `PUT /api/v1/alerting/secrets` | `{"location", "action", "value"?, "ref"?, "digest", "password"}`: `move` the value written in into the store at `ref` (default: `suggested`), `write` `value` there, or `choose` a secret already there; the configuration's line becomes `<field>_secret: path#field`, is saved as a new version and applied, and a moved value is taken out of the saved versions. Needs the signed-in person's password (or the admin token); 409 when `digest` is not the saved text's (it changed) or no store is set up; answers `{"ref", "versions_scrubbed"}`; admin only |
| `GET /api/v1/incidents/{id}/causes` | likely causes of an incident from vigil's own patterns, strongest first, each with what points to it and the check that settles it; viewer |
| `GET`, `POST /api/v1/incidents/{id}/investigation` | the latest automatic investigation of the incident's current episode (likely causes, what degraded and what changed before it started, the evidence as gathered then) and whether one is running; `POST` runs it again now (409 while one runs); viewer |
| `GET /api/v1/sessions/outliers` | `from`, `to` (unix seconds, default the last 24 hours), `days` (1 to 90, default 30): Claude Code sessions active between `from` and `to` that are far above the usual of the `days` before `to` (above the 95th percentile and at least twice the median) in cost, tokens, API calls, tool calls, prompts or length; `baseline` (`sessions`, `enough`, `min_sessions`, each measure's `median` and `p95`) and `outliers` (each with `values`, `running`, `measures` with `value`, `median`, `p95`, `times`, and the largest `times`), the most unusual first; from Claude Code's events in the log store, read at most every 10 minutes; viewer |
| `GET /api/v1/sessions/live` | the AI coding sessions of the last 12 hours and their state now (working, waiting, idle, quiet, ended), from the Claude Code hook's lines; viewer |
| `GET /api/v1/alerting/deliveries` | every integration of the contacts in use and how it did since the server started: sent, failed, last success, last error (addresses cut to their host), and `check`, the scheduled delivery check (state, method, last check, last proof, next check message); admin only |
| `GET /api/v1/alerting/config/versions`, `/versions/{n}` | its saved versions, newest first (version, origin, author, time, bytes), and the text of one; admin only |
| `GET /api/v1/rules/config/versions`, `/versions/{n}` | the same for the rule file; viewer |
| `POST /api/v1/alerting/test` | `{"receiver", "integration", "index", "config"?}`: one test message (`VigilTest`, severity `info`) through that integration only; answers `{"ok", "error"?, "ms"}`, 404 for an integration the configuration does not have, 429 within ten seconds of the last test of it. With `config` (unsaved YAML) that configuration is used and nothing is counted; admin only |
| `POST /api/v1/alerting/route` | `{"labels": {…}, "config"?}`: which contacts an alert with these labels reaches (`matches`: receiver, route, group_by, waits, integrations) and whether a silence covers it now (`silenced`); sends nothing; admin only |
| `/alertmanager/api/v2/…` | Alertmanager's own API: silences, alert groups, receivers, status |
| `GET /api/v1/briefing` | what the Home page shows: open incidents (those of a host that is down nested under it), incidents resolved in the last 24 hours, what happened since the caller last marked the briefing seen, coverage (agents reporting, rules failing, silences in effect), and `need_verdict`: closed security incidents of the last 7 days without a verdict |
| `POST /api/v1/briefing/seen` | `{"event_id": N}`: the caller has seen everything up to that event (`since.latest` of the briefing they were shown); never moves back |
| `GET /api/v1/incidents` | resolved incidents, newest first; `?days=7` (at most 30), `?limit=100` (at most 500) |
| `GET /api/v1/incidents/{id}` | one incident (with `security`, and `verdict`, `verdict_note`, `verdict_by`, `verdict_at` once given), its history (`events`: opened, resolved, reopened, acknowledged, silenced, verdict, …), `entities` (`type`, `value`) and `related`: incidents sharing an entity that began within 7 days of it (`incident`, `shared`), those sharing the most first |
| `POST /api/v1/incidents/{id}/verdict` | `{"verdict": "real" \| "false_alarm" \| "benign", "note": "…"}` on a security incident (a detection, or a rule labelled `category: security`), open or resolved; replaces an earlier one, recorded in the history; admin only. 400 for other incidents |
| `GET /api/v1/rules/verdicts?days=30` | verdicts per rule on incidents that began in the last 1 to 365 days: `rule`, `source` (`detection` or `rule`), `judged`, `real`, `false_alarm`, `benign`, `unjudged` (closed, no verdict; counted from incidents, kept 30 days), `false_alarm_rate`, `not_real_rate`, `last`; highest false-alarm rate first; viewer |
| `GET /api/v1/entities/{type}?value=…&days=7` | everything about an entity (`ip`, `user`, `host`, `email`, `url`, `file`, `hash`): `incidents` about it (newest first, at most 100), `first_seen`, `last_seen`, and `sources`: per log source (`ssh`, `proxy`, `security`, `logs`) its `query`, `counts` (`lines`, and `ssh_failed`, `ssh_accepted`, `proxy_blocked` where they apply), `first`, `last` and up to 50 latest `lines`; `days` 1 to 30; viewer |
| `POST /api/v1/incidents/{id}/ack` | `{"comment": "…"}`: someone is on it; admin only. Lasts until the incident is resolved |
| `POST /api/v1/incidents` | declare one by hand: `{"title": "…", "severity": "warning"}`; admin only. Answers `{"id": n}`. It stays open until resolved |
| `POST /api/v1/incidents/{id}/owner`, `…/severity`, `…/notes` | `{"owner": "…"}`, `{"severity": "critical"}`, `{"text": "…"}`; admin only. Each is recorded in the history |
| `POST /api/v1/incidents/{id}/resolve` | `{"comment": "…"}`: resolve a declared incident; admin only. Others resolve when their alert ends (404 here) |
| `GET /api/v1/incidents/stats?days=30` | response numbers of the last 1 to 30 days: `total`, `open`, `by_severity`, `by_service`, `acked`, `ack_median_seconds`, `ack_p90_seconds`, `resolved`, `resolve_median_seconds`, `resolve_p90_seconds`, `silenced`, `declared`, `came_back` |
| `GET /api/v1/incidents/{id}/timeline` | the history merged with vigil's configuration changes from an hour before until the end: `time`, `kind` (`event` or `change`), `type`, `detail` |
| `GET /api/v1/ignores` | ignored alerts: `id`, `matchers`, `reason`, `author`, `created`, `active` |
| `POST /api/v1/ignores` | ignore alerts until removed: `{"matchers": ["proxy=backend_archive"], "reason": "…"}`; admin only |
| `DELETE /api/v1/ignores/{id}` | stop ignoring; ends the silence; admin only |
| `GET /api/v1/service-info` | the owner fields of every service: `{"shop-api": {"owner", "runbook", "channel", "apdex_ms", "author", "updated"}}` |
| `PUT /api/v1/service-info/{name}` | set a service's `owner`, `runbook` (an http(s) link), `channel` and `apdex_ms` (its Apdex T, 1 to 7500; 0 or missing is the default, 500); all empty removes them; a PUT replaces all four; admin only. Added to that service's alerts as `service_owner`, `runbook_url`, `chat_channel` |
| `GET /api/v1/apdex` | Apdex of every service over `start` to `end` (Unix seconds; default the last hour, 1 minute to 31 days): `{"services": {"shop-api": {"t_ms", "default_t", "requests", "satisfied", "tolerating", "frustrated", "score", "band", "interpolated"}}}`. `?service=shop-api` gives that service alone with `endpoints`: each request operation's `name`, `kind`, the same counts and score, `rate` (per second), `errors`, `average` (seconds), `time_spent` (seconds) and `impact` (its share of the service's request time, 0 to 1), sorted by impact. `score` is null without requests; `interpolated` is true when T or 4T lies between histogram bounds. See [Services](apm.md#apdex-and-impact) |
| `GET /api/v1/incidents/{id}/postmortem` | the stored draft (`markdown`, `created`, `updated`, `author`, `model`); `?format=md` downloads it; 404 before the first draft |
| `POST /api/v1/incidents/{id}/postmortem` | write a draft (again): `{"ai": true}` asks the AI provider, otherwise the facts are filled into the template; admin only |
| `PUT /api/v1/incidents/{id}/postmortem` | save an edited draft: `{"markdown": "…"}`; admin only |
| `GET`, `PUT /api/v1/postmortem/template` | the Markdown template (must contain `{{timeline}}`; empty puts the default back); PUT admin only |
| `GET`, `POST /ack/{token}` | the acknowledge page of an alert's `ack_url` (no sign-in; the signed token is the credential) |
| `GET /api/v1/ai` | whether AI is set up and paused, the model, what may be sent, the monthly budget and what was spent |
| `PUT /api/v1/ai/paused` | `{"paused": true}`: stop sending anything; admin only |
| `GET /api/v1/incidents/{id}/explain` | the evidence that would be sent, without sending it; admin only |
| `POST /api/v1/incidents/{id}/explain` | send it and return the explanation; admin only. 409 when not set up, paused or over budget |
| `GET /api/v1/incidents/{id}/explanations` | the last ten explanations of an incident, with the evidence as sent |
| `POST /api/v1/explanations/{id}/verdict` | `{"verdict": "right" \| "partly" \| "wrong" \| "unhelpful", "note": "…"}` |
| `GET /api/v1/views` | your drafts of views from a prompt; admin only, as are all `views` routes |
| `POST /api/v1/views` | `{"ask": "…"}`: a new draft from one request; 409 when AI is not set up, paused or over budget, 429 while one of yours is being made |
| `GET /api/v1/views/{id}` | a draft: the dashboard, how each query did, what the last request changed, the requests so far |
| `POST /api/v1/views/{id}/turns` | `{"ask": "…", "revision": n}`: change it; 409 when `revision` is not the draft's current one |
| `POST /api/v1/views/{id}/save` | `{"title": "…"}`: run the queries again and save as a dashboard; returns its `id`; 409 while a query fails |
| `DELETE /api/v1/views/{id}` | discard a draft |
| `GET /api/v1/views/catalog` | the catalog sent with every request, its size and version |
| `POST /api/v1/loglines/context` | `{"line": {…}}`, a line as the log query answered it (needs `_time`, `agent`, `_stream_id`): lines like it, the lines around it, what happened on the host, open incidents, notes |
| `POST /api/v1/loglines/explain/preview` | the same body: the evidence that would be sent, and an earlier explanation of lines like it if there is one; admin only |
| `POST /api/v1/loglines/explain` | send it and return the explanation (`"again": true` for a new one instead of the earlier); admin only. 409 without `data: [logs]` |

```bash
curl -X PUT -H "Authorization: Bearer $T" --data-binary @rules.yaml https://vigil/api/v1/rules/config
```

## Did a change help?

| | |
|---|---|
| `GET /api/v1/verify?service=checkout&at=1793550000&window=15m` | compares the `window` (5m to 2h, default 15m) before the moment `at` (Unix seconds) with the same time after it, on the service's requests, share of failed requests and 95th percentile. With `slo=<name>` in place of `service`, on the SLO's share of bad events |

The answer has a `verdict` (`better`, `worse`, `mixed`, `no change`, `not
enough data`), each signal with its value before and after and why it
counts as worse or better, and `limits`: what the comparison cannot tell.
Failures count as worse when their share grew by at least a percentage
point and at least doubled; latency when the 95th percentile grew by at
least 50 ms and by half; requests that stop count as worse. With fewer
than 20 requests on either side, or less than five minutes since the
change, the verdict is `not enough data`. When less than the window has
passed, both sides shrink to what has. Viewers and read-only tokens may
ask. It is advice: nothing acts on it by itself.

## Comparing releases

| | |
|---|---|
| `GET /api/v1/services/shop-api/releases?from=1793500000&to=1793550000&a=1.4.2&b=1.5.0` | the service's versions (`service.version`) seen between `from` and `to` (Unix seconds; default the last 24 hours, 5 minutes to 31 days), and version `b` compared with `a`, for the whole service and each endpoint |

Without `a` and `b`, `b` is the newest version and `a` the one before it.
`versions` are ordered by when each was first seen (`first_seen`,
`last_seen`, `before_window` when it was already running at `from`,
`requests`, `errors`); `unversioned` counts requests from spans without a
version. `total` and each of `endpoints` have `a` and `b` (`requests`,
`rate` per second of the time that version was seen, `error_pct`, `p50`,
`p95` in seconds; `null` when that version had no requests there), the
verdicts `errors`, `p50` and `p95`, and a `verdict`: `worse`, `better`,
`mixed`, `no change`, `not enough data` (fewer than `min_requests`, 20, on
either side), `new` or `gone`. The answer's own `verdict` is the whole
service's, made `worse` or `mixed` when an endpoint got worse. How a change
counts as beyond noise is in [Services](apm.md#releases). Viewers and
read-only tokens may ask; versions are picked from the answer and never
written into a query.

## Markers

| | |
|---|---|
| `GET /api/v1/markers?service=<name>` | what happened to the work of a service in `from`..`to` (Unix seconds, an hour by default, at most 31 days): Portun Chat's item, investigation and run events whose `item_service` is that service, and vigil's own profile changes; oldest first, at most 500 (`more` says when there were more) |
| `…?work_item=<KEY>` | the events of one Portun item |
| `…?incident=<id>` | the events of the Portun item whose investigation read this vigil incident's evidence (`work_item` says which) |

Each marker has `time`, `kind` (`item`, `investigation`, `task`, `config`),
`title` (made by vigil from the event's bounded fields), `work_item` and
`service`. Answers are kept 20 seconds, so the charts of one page share one
query. Viewers and read-only tokens may ask.

## What model calls cost

| | |
|---|---|
| `GET /api/v1/costs/spans?trace=<id>` | the model calls stored in one trace: per model, calls, tokens by kind, `cost_usd` at the prices in `costs.tokens` and whether it had a price; the total; `limits` |
| `GET /api/v1/costs/spans?work_item=<key>` | the same over every span carrying `work_item.key` (on the span or the resource); `from`, `to` in Unix seconds, a week by default, at most 31 days |

Viewers and read-only tokens may ask. A model without a price counts its
tokens and no money, and `limits` says so.

## Evidence grants

A grant lets one run of an AI agent (a Portun Chat workroom investigating an
incident, say) read one incident's evidence for a short time, and nothing
else: no queries, no other incident, no change. The evidence is the bundle
Explain would send (`GET /api/v1/incidents/{id}/explain` shows it), masked
again on the way out, with logs only if the server's `ai.data` allows them.
The system that starts runs holds an issuer token, so it never holds a
token that can read anything itself.

| | |
|---|---|
| `POST /api/v1/evidence-grants` | admin or issuer token. `{"incident": 12, "purpose": "workroom run 7", "ttl_minutes": 30}`, or `"labels": {…}` (one alert's labels as Alertmanager's webhook delivers them) in place of `incident`. `ttl_minutes` 1 to 60, default 30; `reads` 1 to 20, default 20; `purpose` is required (at most 120 characters). Returns the grant's `token` (`vge_…`) once. 404 when no incident has those labels, 409 for an incident resolved more than a day ago |
| `GET /api/v1/evidence` | with the grant's token: `{"incident": {…}, "bundle": {"items": […], "withheld": […]}, "expires": …}`. At most as many reads as the grant allows (429 after) |
| `GET /api/v1/evidence-grants` | grants of the last 30 days with their reads; admin only (Users page) |
| `DELETE /api/v1/evidence-grants/{id}` | end a grant at once; admin only |

Every issue, read and revocation is in the server's log. The token goes
in the `Authorization: Bearer` header and is accepted on
`/api/v1/evidence` only.

## Maintenance windows

| | |
|---|---|
| `GET /api/v1/maintenance` | every window (one-off windows that ended over a week ago left out): `name`, `title`, `matchers`, `start` and `end` or `weekly` (`days`, `at`, `duration`, `tz`), `active`, `active_until`, `next`, `next_end` |
| `PUT /api/v1/maintenance/{name}` | create or replace one; admin only. JSON as above; applied at once (a window covering now silences now). 400 with the reason if it does not check out |
| `DELETE /api/v1/maintenance/{name}` | remove one and end its silence; admin only |
| `GET /api/v1/oncall` | `schedules` (each: `name`, `title`, `tz`, `matchers`, `layers`, `now` and `next` (`user`, `start`, `end`, `layer`), `shifts` for the next 14 days, `overrides`), `users` (who can be on call), `me` |
| `PUT /api/v1/oncall/{name}` | create or replace a schedule; admin only. `{"title", "tz": "Europe/Zagreb", "matchers": ["team=shop"], "layers": [{"name", "users": ["ana", "ben"], "rotation": "daily\|weekly\|hours", "hours", "start": "2026-12-07", "handoff": "09:00", "days": ["sat", "sun"]}], "page": "critical\|warning"}`; layers bottom first; `page` (empty: no paging) pages the person on call; `"escalation": {"after": 15, "users": ["ana"], "schedule": "backup", "repeat": 1}` pages more people when nobody acknowledges (needs `page`) |
| `DELETE /api/v1/oncall/{name}` | remove a schedule and its overrides; admin only |
| `POST /api/v1/oncall/{name}/overrides` | `{"user", "start", "end", "note"}`: put someone on call for a while (at most 31 days); without `user`, yourself. Only admins name someone else |
| `DELETE /api/v1/oncall/{name}/overrides/{id}` | remove an override: admins, or the person it names or who made it |
| `GET /api/v1/oncall/contacts` | how people are paged: `{"user": {"email", "telegram"}}`, everyone's for admins, your own otherwise |
| `PUT /api/v1/oncall/contacts/{user}` | `{"email": "…", "telegram": "123456789"}` (a chat id); your own, or anyone's as an admin. Both empty removes them |
| `POST /api/v1/oncall/contacts/test` | a test page to yourself; `{"ok", "result": "email ok; telegram ok"}` |
| `GET /api/v1/oncall/pages` | the last 100 pages: `schedule`, `user` (`""`: nobody on call), `alert`, `severity`, `summary`, `sent`, `result`, `ok` |

## Status page

| | |
|---|---|
| `GET /status` | the page itself (HTML); public when the config says so, otherwise signed-in users |
| `GET /api/v1/status` | the same as JSON: `title`, `overall`, `components` (`name`, `title`, `description`, `state`, `days`: 90 states oldest first, `""` for no data), `notices`, `maintenance` (`title`, `active`, `start`, `end`), `updated`. Public like the page |
| `GET`, `PUT /api/v1/status/config` | the YAML settings (`title`, `public`, `components` with `matchers`); admin only. PUT refuses (400) what does not check out |
| `POST /api/v1/status/notices` | a new notice; admin only. JSON: `title`, `impact` (`none`, `minor` default, `major`), `components`, `state` (default `investigating`), `message` |
| `POST /api/v1/status/notices/{id}/updates` | the next update: `state` (`investigating`, `identified`, `monitoring`, `resolved`, `scheduled`), `message`; admin only |
| `DELETE /api/v1/status/notices/{id}` | remove one; admin only |
| `POST /status/subscribe` | the page's form (`application/x-www-form-urlencoded`: `email`, `components` repeated, none for all); no sign-in; only on a public page with email set up (404 otherwise). Answers an HTML page, the same for every address; 429 after 10 requests an hour from one client |
| `GET`, `POST /status/confirm/{token}` | the link in the confirmation mail: GET shows a button, POST subscribes. 403 for a link that is not valid or older than two days |
| `GET`, `POST /status/unsubscribe/{token}` | the link in every update mail: GET shows a button, POST unsubscribes (also the one-click POST of `List-Unsubscribe-Post`) |
| `GET /api/v1/status/subscribers` | `offered`, `why_not`, `count`, `max`, `queued` (mails waiting), `last_error`, `subscribers` (`id`, `email`, `components`, `since`); admin only |
| `DELETE /api/v1/status/subscribers/{id}` | remove a subscriber and the mail waiting for them; admin only |

## Check-ins

| | |
|---|---|
| `POST /api/v1/checkins/{name}/ping` (or `GET`) | a job's call, with the check-in's own token as `Authorization: Bearer`; no other credential works. Query: `exit_code=N` (0 ok, anything else failed), or `result=ok`, `fail` or `start`. Answers `ok` |
| `GET /api/v1/checkins` | every check-in: `name`, `description`, `interval_seconds`, `grace_seconds`, `severity`, `last_ping`, `last_done`, `last_done_result`, `last_start`, `last_duration_seconds`, `last_exit_code`, `state` (`new`, `ok`, `running`, `late`, `failed`) and `due` (when it counts as late) |
| `GET /api/v1/checkins/{name}` | one check-in and its last 100 calls (`pings`: `time`, `result`, `duration_seconds`, `exit_code`, `from`) |
| `PUT /api/v1/checkins/{name}` | create or change one; admin only. JSON: `interval` and `grace` as durations (`24h`, `30m`; interval 1m to 840h, grace up to 168h, 5m if left out), `severity` (`info`, `warning` default, `critical`), `description`. Every field is set, so send them all when changing one. A new check-in's answer holds its `token`, shown only then |
| `POST /api/v1/checkins/{name}/token` | a new token, replacing the old one; admin only |
| `DELETE /api/v1/checkins/{name}` | remove one and its history; admin only |

## Errors

Issues found by error tracking ([Errors](errors.md)).

| | |
|---|---|
| `GET /api/v1/errors` | issues: `status` (`open` default, `resolved`, `ignored`, `all`), `service`, `q` (words in the title, type or service), `sort` (`last_seen` default, `count`, `first_seen`), `limit` (200, at most 1000). Answers `issues` (each with `id`, `fingerprint`, `origin` (`logs` or `traces`), `type`, `title`, `service_field`, `service`, `lang`, `first_seen`, `last_seen`, `count`, `example`, `example_agent`, `first_release`, `last_release`, `status`, `status_at`, `status_by`, `regressions`, `regressed_at`, `regression`, `query` (LogsQL for its lines) and `hours`, the last 24 hourly counts), `services` and `scan` (`enabled`, `origins`, `last_run`, `lines`, `skipped`, `overflow`, `error`) |
| `GET /api/v1/errors/{id}` | one issue, `hours` (the last 48, `t` and `n`) and `days` (the last 14, UTC) |
| `POST /api/v1/errors/{id}/status` | `{"status": "resolved"}`, `"ignored"` or `"open"`; admin only. A resolved issue seen again opens by itself and raises `ErrorIssueBack` |

## Service level objectives

| | |
|---|---|
| `GET /api/v1/slos` | every SLO: the parsed document, its kind, version, origin and author. With `?status=1`, `{"slos": […], "status": […]}`: per SLO the window (`from`, `to`), `good`, `total`, `achieved` (percent), `budget_left` (1 untouched, below 0 overspent), `burn` by window (`1h`, `6h`, `1d`, `3d`), `counting`, `coverage` and the alerts `firing`; 502 when the metric store does not answer |
| `GET /api/v1/slos/{name}` | one SLO with its document (`doc`), the rule groups made of it, its `status` (as above), its `incidents` in the window and, for span SLOs, the `operations` queries |
| `PUT /api/v1/slos/{name}` | save one (YAML body); admin only. Refused (400) if it does not parse or the metric store refuses its queries; the answer has `version`, `changed` (false for an identical document) and `warnings` |
| `DELETE /api/v1/slos/{name}` | delete one; admin only. Its recorded series stay until the store's retention ends |
| `GET /api/v1/slos/{name}/versions`, `…/versions/{n}` | history |
| `GET /api/v1/slos/report?period=2026-10` | the SLA report of a month (`2026-10`) or quarter (`2026-Q4`), last month without `period`; `&format=csv` for CSV. `final` is false while the period runs; a finished period's report is stored and does not change |
| `GET /api/v1/slos/reports` | the stored reports: `period`, `created` |
| `GET /api/v1/slos/templates` | admin only: SLOs the templates offer for what reported in the last day: `template`, `title`, `value`, `name`, the filled-in `doc`, and `exists` |

See [Service level objectives](slo.md).

## Fleet

| | |
|---|---|
| `GET /api/v1/agents` | agents with labels, facts, profiles, integrations, what was detected, config state |
| `GET /api/v1/agents/{id}/config` | the agent's merged configuration and where each setting comes from |
| `DELETE /api/v1/agents/{id}` | forget an agent |
| `POST` `DELETE /api/v1/agents/{id}/token` | issue (returned once) or revoke its token |
| `POST /api/v1/agents/{id}/container-logs` | `{"container": "name or pattern", "collect": false}`: stop (or, with `true`, resume) collecting a container's logs on that agent, by editing the profile `agent-<id>` |
| `GET /api/v1/fleet/container-logs` | every `docker.container_logs` entry of every profile |
| `POST /api/v1/agents/{id}/log-drops` | `{"unit": "name", "match": "regex"}` (or `container`, `pod`, `app`; an empty `match` is every line): the agent stops sending those lines; written to the profile `agent-<id>` |
| `DELETE /api/v1/agents/{id}/log-drops/{name}` | remove such a rule |
| `GET /api/v1/fleet/log-drops` | every `logs.drop` rule of every profile |
| `GET` `POST /api/v1/fleet/enrollment` | enrolment tokens (admin). `POST {"name": "...", "valid_hours": 24, "max_uses": 0}` returns the token once; 0 means no limit |
| `DELETE /api/v1/fleet/enrollment/{id}` | revoke one |
| `GET /api/v1/server-info` | the server's address, version, and `ca_pin` if it has its own certificate authority |
| `GET /api/v1/fleet/profiles` | profiles with selector, priority, version, how many agents match |
| `GET` `PUT` `DELETE /api/v1/fleet/profiles/{name}` | one profile (YAML body on `PUT`; `?rollout=skip` applies it to everyone at once) |
| `GET /api/v1/fleet/profiles/{name}/versions`, `…/versions/{n}` | history |
| `GET /api/v1/fleet/rollouts` | rollouts in progress: step, agents and their state, why one is paused |
| `POST /api/v1/fleet/rollouts/{profile}/{action}` | `promote`, `complete`, `pause`, `resume` or `abort` |
| `POST /api/v1/fleet/match` | preview: `{"name": "...", "doc": "<profile yaml>"}` → which agents match, and whether saving would be refused |
| `GET /api/v1/fleet/integrations` | the catalog with detection counts |
| `GET` `PUT` `DELETE /api/v1/fleet/integrations/{name}` | one integration |

`vigil apply -f DIR` uses these.

### Identities

Names that may hold a certificate from the server's authority (APM,
"Client certificates from the server"). Admin, except the two agent calls.

| | |
|---|---|
| `GET /api/v1/identities` | every name: kind, agents, epoch, revoked, when a certificate was last issued |
| `PUT /api/v1/identities/{name}` | approve (or approve again after a revocation, at the new epoch): `{"kind": "client"\|"endpoint", "agents": "<regexp of agent ids>", "names": [...]}`; `names` (host names and addresses) only for an endpoint |
| `POST /api/v1/identities/{name}/revoke` | a new epoch: every certificate for it is refused, none is issued |
| `DELETE /api/v1/identities/{name}` | forget it |
| `POST /api/v1/identity/sign` | an agent, with its own token: `{"name", "csr"}` (PEM, ECDSA P-256) → `{"cert", "ca", "kind", "epoch", "not_after"}` |
| `GET /api/v1/identity/state` | an agent: the current epoch of every client name, the approved names of the endpoints it may hold, and the authority's certificate |

## Dashboards, captures, users

| | |
|---|---|
| `GET /api/v1/dashboards` | list |
| `GET` `PUT` `DELETE /api/v1/dashboards/{id}` | one dashboard (JSON) |
| `GET /api/v1/dashboards/{id}/update` | the newer version on offer for a dashboard that comes with vigil; 204 if none |
| `POST /api/v1/dashboards/{id}/update` | `{"action": "apply"}` (with `"copy": true` to keep the current one as `<id>-mine`), `"keep"` or `"restore"` |
| `GET /api/v1/captures` | list, newest first |
| `GET` `DELETE /api/v1/captures/{id}` | one capture (JSON) |
| `GET /api/v1/users` | accounts (admin); `sso: true` for an account that signs in through the identity provider |
| `PUT` `DELETE /api/v1/users/{name}` | create or change (`{"password": "...", "role": "admin"}`), delete. An account from single sign-on cannot be changed (409), only deleted |
| `GET /api/v1/auth/methods` | public: `{"sso": {"label"}}` when single sign-on is set up, else `{"sso": null}` |
| `GET` `PUT /api/v1/sso`; `POST /api/v1/sso/remove`, `/sso/test` | single sign-on settings (admin). `PUT`: `{"settings": {"issuer", "client_id", "label", "scopes", "username_claim", "groups_claim", "admin_groups", "viewer_groups"}, "secret_action": "keep\|write\|choose\|none", "value", "ref": {"path", "field"}, "password"}`; `test` takes the settings and reads the provider's discovery document. [Single sign-on](sso.md) |
| `GET /auth/oidc/login`, `/auth/oidc/callback`; `POST /auth/oidc/backchannel-logout` | the browser's sign-in through the provider, and the provider's logout tokens |
| `POST /api/v1/login`, `/logout`; `GET /api/v1/me`; `POST /api/v1/me/password` | sessions. `/me` answers with who you are, your role and the server's `version`. Signing in needs the header `X-Vigil-CSRF: 1`, like every changing request made with a session |
| `GET /healthz` | `ok`, without signing in |
| `GET /api/v1/secrets` | the secret store (never its secret_id or token), its health, and where each secret vigil uses comes from, with whether it is there (never the value); admin only |
| `POST /api/v1/secrets/store/test` | `{"store": {…}, "credential": "…"}`: log in and report what the login may do, without saving |
| `PUT /api/v1/secrets/store` | the same plus `"password"` (yours, or the admin token): test and save. An empty credential keeps the saved one only for the same address and login |
| `POST /api/v1/secrets/store/remove` | `{"password": "…"}`; 409 while the alerting contacts name secrets in the store |
| `GET /api/v1/secrets/store/list?prefix=` | secret names under the mount |
| `PUT /api/v1/secrets/uses/{name}` | `{"path": "anthropic", "field": "api_key"}`; `name` is `ai_api_key` or `smtp_password` or `telegram_bot_token` |
| `POST /api/v1/secrets/uses/{name}/test` | read it again, and for the AI key ask the provider whether it accepts it |
| `GET /api/v1/email` | the SMTP relay settings and where its password comes from, with whether it is there (never the value); admin only |
| `PUT /api/v1/email` | `{"settings": {"host", "port", "security": "starttls\|tls\|none", "username", "from", "hello"}, "password_action": "keep\|write\|choose\|none", "value": "…", "ref": {"path", "field"}, "password": "…"}`: `write` puts `value` into the secret store at `ref` (default `smtp` / `password`), `choose` uses a secret already there; `password` is yours (or the admin token) |
| `POST /api/v1/email/remove` | `{"password": "…"}`; the password stays in the store |
| `POST /api/v1/email/test` | `{"to": "you@example.com"}`: send a test message; answers `{"ok": true}` or `{"ok": false, "error": "…"}` |
| `GET /api/v1/reports[?dashboard=id]` | scheduled reports, with `next` (the next due time), `last_sent` and `last_error`; admin only, like all of `/api/v1/reports` |
| `POST /api/v1/reports` | `{"kind": "dashboard", "dashboard": "hosts", "last": 86400, "variables": {"agent": "web-01"}, "every": "daily\|weekly\|monthly", "weekday": 1, "hour": 8, "zone": "Europe/Berlin", "to": ["ops@example.com"], "subject": "…"}`, or `"kind": "slo"` with `"period": "last_month\|this_month\|last_quarter"`. `last` is 3600, 10800, 21600, 43200, 86400, 172800, 604800 or 2592000; `weekday` 0 (Sunday) to 6; monthly is on the 1st; up to 20 recipients. Answers `{"id"}` |
| `PUT` `DELETE /api/v1/reports/{id}` | change (the same body, plus `"paused": true` to pause) or remove; a change counts due times from now |
| `POST /api/v1/reports/{id}/send` | send it now; `{"ok": true}` or `{"ok": false, "error": "…"}`. Due times stay as they are |
| `GET /api/v1/reports/{id}/preview[?format=text]` | the mail's HTML (or plain text) as it would be sent now |
| `GET /api/v1/shares[?dashboard=id]` | share links (never their tokens), with `expires`, `expired`, `last_used` and `uses`; admin only, like all of `/api/v1/shares` |
| `POST /api/v1/shares` | `{"dashboard": "hosts", "last": 86400, "variables": {"agent": "web-01"}, "expires_days": 7, "note": "for the shop team"}`, or `"from"`/`"to"` (RFC 3339, at most 90 days apart) instead of `last`; `expires_days` is 1, 7, 30 or 90. Answers `{"id", "token", "path", "url"}`: the token is shown this once |
| `DELETE /api/v1/shares/{id}` | remove a link; it answers 404 from then on |
| `GET /share/{token}` | the shared dashboard as a page, without signing in; 404 for a link that is expired, removed or not one, 429 past 30 views a minute |

## What agents send

For completeness; you do not normally call these yourself. To write a
program that sends this way, see [Sending from your own software](agent-protocol.md).

| | |
|---|---|
| `POST /api/v1/write` | metrics, Prometheus remote-write |
| `POST /api/v1/logs` | log lines |
| `POST /api/v1/events` | security detections |
| `POST /api/v1/captures` | a capture |
| `POST /api/v1/traces` | spans, as a gzip-compressed OTLP trace request |
| `POST /api/v1/agent/config` | the agent says who it is and gets its configuration; an agent whose fact `kind` is not `vigil-agent` gets none (`204`) |
| `POST /api/v1/enroll` | `{"token": "vge_…", "agent_id": "..."}` → `{"token": "vgl_…"}`. Needs no other credential |
| `GET /api/v1/ca` | the certificate of the server's own authority (PEM), public |

All but the last two need an agent token and the header `X-Vigil-Agent: <id>`. The server
stamps everything with that id, so an agent cannot write as another.

`429` means the agent is over the server's [limits](install.md#limits) and
`503` that the server or a store is busy or away; in both cases the batch
was not stored and should be sent again.

A [relay](relay.md) accepts exactly these requests and passes them on,
adding `X-Vigil-Relay: <its id>`.

Because `/api/v1/write` speaks Prometheus remote-write, a Prometheus or
anything else that can remote-write can push into vigil with an agent token.

## Grafana

Add a Prometheus data source pointing at the server's address, with the
header `Authorization: Bearer <admin token>`.
