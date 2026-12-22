# Services and traces (APM)

Applications instrumented with **OpenTelemetry** send their traces, metrics
and logs to the vigil agent on their host. No collector in between, and no
vendor library: the standard OpenTelemetry SDK or auto-instrumentation for
Java, Python, Go, Node.js, .NET, PHP or Ruby is all an application needs.

vigil then shows, per service: how many requests, how many failed, how long
they took, which operations, what the service depends on, and single
requests as a trace through every service they touched.

A service you cannot or do not want to change can be traced from the
kernel instead: the [`obi` module](modules.md#obi-traces-without-code-changes)
makes spans of its requests with no instrumentation at all. Where its time
goes inside, function by function, the [`profiler` module](modules.md#profiler-continuous-profiling)
shows as a flame graph on the service's page.

## Switch it on

In a profile (or the agent's own file):

```yaml
config:
  otlp:
    enabled: true
    # listen: 127.0.0.1:4318        # OTLP over HTTP, protobuf
    # traces:
    #   sample: 1                   # share of traces stored in full, 0 to 1
    #   slower_than: 1s             # always store spans at least this slow
    #   enabled: true               # false: count nothing, store nothing
```

Point the application at the agent:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_SERVICE_NAME=checkout
export OTEL_RESOURCE_ATTRIBUTES=deployment.environment=prod,service.namespace=shop
```

Examples of starting an application with auto-instrumentation:

```bash
java -javaagent:opentelemetry-javaagent.jar -jar app.jar
opentelemetry-instrument python app.py
node --require @opentelemetry/auto-instrumentations-node/register app.js
```

Step by step, with log lines linked to traces: [Python](apm-python.md),
[Go](apm-go.md).

In a container, the agent's endpoint has to be reachable from it: let the
agent listen on an address the containers can reach (`listen: 0.0.0.0:4318`
on a host you firewall, or the Docker bridge address) and use that instead
of `localhost`. On Kubernetes, the node's address
(`http://$(HOST_IP):4318` with `HOST_IP` from `status.hostIP`).

### Tokens and TLS

On loopback the endpoint takes anything sent to it. Once senders on other
hosts or in containers use it, give each one a token, and serve it over
TLS so the tokens do not travel in clear:

```yaml
config:
  otlp:
    enabled: true
    listen: 0.0.0.0:4318
    tokens_file: /etc/vigil/otlp-tokens   # "name token" per line; # comments
    tls:
      cert_file: /etc/vigil/otlp.crt
      key_file: /etc/vigil/otlp.key
```

With `tokens_file` set, a request without one of its tokens is refused
(401), and everything a sender sends is labelled `emitter=<name>` (a stream
label on logs, a label on metrics), which the sender cannot set itself: an
attribute of its own called `emitter` is kept as `attr_emitter` on logs and
`exported_emitter` on metrics. A name may have two tokens while one is
being replaced. The file and the certificate are read again when they
change, without a restart; a file that cannot be read keeps the tokens from
before, and with none from before nobody gets in. Senders set
`OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<token>"` (the space URL-encoded). Spans are not
labelled with the emitter.

### Client certificates from the server

Instead of tokens, or with them, the endpoint can ask senders for a client
certificate from the server's own authority (the server needs
`tls.self_signed: true`). Certificates live 7 days and are renewed at half
their life; nobody copies a key or a certificate around.

1. An admin approves names once, on the server: which agents may hold
   them, and for the endpoint the names it is reached by. In **Fleet →
   Identities**, or from a terminal (with `VIGIL_SERVER`,
   `VIGIL_ADMIN_TOKEN` and `VIGIL_CA_PIN` set, as for `vigil apply`):

   ```bash
   vigil identity approve portun-chat -agents portun-host
   vigil identity approve gateway -agents portun-host -endpoint -names 192.0.2.10
   vigil identity list
   ```

2. The endpoint's agent takes its certificate from the server and checks
   the senders'. When an admin changes the endpoint's names, the agent gets a
   certificate with the new ones within a minute:

   ```yaml
   config:
     otlp:
       enabled: true
       listen: 0.0.0.0:4318
       tls:
         from_server: gateway      # instead of cert_file and key_file
         client_certs: required    # or optional: a certificate or a token
   ```

3. On the sender's host, the agent's **own file** (never a profile) says
   where the sender's files go; the agent writes them, renews them, and
   writes the server's authority for the sender to trust the endpoint:

   ```yaml
   identity:
     clients:
       - name: portun-chat
         cert_file: /srv/portun/otlp/chat.pem
         key_file: /srv/portun/otlp/chat.key
         ca_file: /srv/portun/otlp/ca.pem
         group: 10001              # numeric; the key is then 0640
   ```

   The directory must exist; files are replaced whole and never written
   through a symbolic link. The sender reads them again when they change
   (Portun's emitters do: see Portun).

A certificate's name is the sender's `emitter`, as a token's is. A request
with both must name the same emitter. **Revoking** a name
(Fleet → Identities → Revoke, or `vigil identity revoke NAME`) moves it to a new epoch: every
certificate ever issued for it is refused at its next request, and none is
issued until the name is approved again (`PUT`), at the new epoch. An
endpoint learns the current epochs from the server every minute; while the
server is unreachable it keeps the last ones it got, so a stolen certificate
works until it expires, at most 7 days. Hosts need correct clocks (NTP).

To see the pages before instrumenting anything:

```bash
vigil tracegen            # demo traces of a small shop, to the local agent
```

Against an agent with `tokens_file`, give it a token with `-token` (or
`VIGIL_OTLP_TOKEN`), or `-token-file` naming a file with the token, or the
agent's tokens file itself (its first token is used).

## What you get

**Services** lists every service with its request rate, share of failed
requests, median and 95th-percentile duration and its Apdex over the
chosen time.
"Requests" are what a service was asked to do: its *server* and *consumer*
spans.

**Map** (the second tab) draws the same services by how deep in the
calls they sit: those nobody else calls on the left, what they call next
to them, databases and outside hosts on the right. A line is calls, thicker
for more, yellow or red when over 1% or 5% of them fail; a box is coloured
by its own share of failed requests. Hover for its numbers, click to open
it. A call between two services shows when the client span names the other
one (`peer.service`), or when stored traces show it.

A **service's page** has the same over time, its operations (each route,
query or message it handles or sends), what it depends on (other services,
databases, queues, outside hosts, taken from its client spans) and who
calls it, and its stored traces: filter to failed ones, slow ones, or one
operation.

### Apdex and impact

**Apdex** is one number from 0 to 1 for how satisfied a service's users
are, over its requests (server and consumer spans):

    Apdex = (satisfied + tolerating / 2) / all requests

A request is *satisfied* when it took at most **T**, *tolerating* when it
took at most 4T, and *frustrated* when it was slower or **failed** (a
failed request counts as frustrated however fast it was). The bands:
excellent from 0.94, good from 0.85, fair from 0.70, poor from 0.50,
unacceptable below. The service list has a column, the service page shows
the score with its band and the counts, and every operation in its table
has its own score, with the service's T. Hover a score for its counts.

T is 500 ms unless set: admins set it per service with its owner fields
(**Apdex T**, 1 to 7500 ms). The counts come from the duration histogram
the agents count from every request, whose bounds are fixed (5, 10, 25, 50,
100, 250, 500 ms, 1, 2.5, 5, 10, 30 s). When T or 4T falls between two
bounds, the requests in that bucket are taken as spread evenly over it and
counted in part: the same assumption the percentiles make. The default
500 ms is exact for T but not for 4T (2 s lies between 1 and 2.5 s). T of
**25 ms, 250 ms or 2.5 s** puts both on bounds and is exact.

**Impact** in the operations table is each request operation's share of
the time the service spent on requests: its rate times its average
duration. The table is sorted by it, so the operation that costs users the
most time is on top: a rare slow one can come before a frequent fast one.
Click **Per second** to sort by rate instead, **Impact** to go back.
Operations the service calls itself (client and internal spans) come after
the requests and have no impact or Apdex.

**Did a change help?** on a service's page compares the time before a
moment you give (a deploy, a configuration change) with the same time after
it: requests, share of failures, 95th percentile, and a verdict. The same
answer comes from the API (`GET /api/v1/verify`, see [API](api.md)) for a
script or an agent that just made the change.

### Releases

**Releases** on a service's page compares one version of the service
with another, endpoint by endpoint. The version is the resource attribute
`service.version` the service's SDK sends (for example
`OTEL_RESOURCE_ATTRIBUTES=service.version=1.4.2`); the agent counts every
span under its version, as the label `service_version`.

- **Versions** lists those seen in the chosen time, newest first, with when
  each was first and last seen, its requests and its share of failures.
  No deploy time is needed or assumed: versions are ordered by when their
  first request was seen, not by their names, so `1.10.0` after `1.9.0`
  and a build id work as well as a version number. A version already
  running when the time range starts shows "before this range"; two such
  are ordered by which stopped first.
- **Compare** puts the newest version against the one before it, or any
  two you pick. For the whole service and for each endpoint (its server and
  consumer spans): requests, requests per second, share of failed requests,
  median and 95th percentile, in both versions, with the change.
- Each version's numbers come only from its own spans, so a rolling or
  canary deploy, where both run side by side, compares fairly. Per second
  is over the time each version was seen, not the whole range.
- A change is marked (red for worse, green for better) only when it is
  beyond noise: both versions need at least 20 requests on the endpoint
  ("too few requests" otherwise); failures must move by at least a
  percentage point, at least double (or halve), and the difference must be
  unlikely to be chance (a two-proportion test at about 95%); the median
  must move by at least 25 ms and the 95th percentile by at least 50 ms,
  and either by at least a quarter. Endpoints only one version has show as
  `new` or `gone`. Worse endpoints are listed first.
- Percentiles come from the agent's duration buckets (`le` 5 ms … 30 s),
  so two values inside one bucket are estimates. Different load in the two
  versions' times, or other changes, are not told apart.

Spans without `service.version` are counted as before and belong to no
version. The agent keeps at most 8 versions per service at a time; more
(a build id or commit per instance) are counted as `(other)` and cannot be
compared, until versions not seen for an hour make room. The same
comparison comes from the API (`GET /api/v1/services/{name}/releases`, see
[API](api.md)).

A **trace** is one request as a waterfall: every span as a bar on a common
time axis, nested under the span that started it, coloured by service,
red where it failed. Click a span for what it recorded: attributes, the
error message, an exception's stack trace. "Logs of this trace" shows the
log lines written while handling that request (applications that log
through OpenTelemetry attach the trace id), and a log line with a
`trace_id` links back to its trace from Explore.

### Who owns a service

Under a service's name, admins can set its **owner** (a team or a person),
a **runbook** link, a **chat channel** and its **Apdex T** (above). Every alert whose `service`
label names the service then carries them as the annotations
`service_owner`, `runbook_url` and `chat_channel`, so a message template
can say who to call and what to read first:

```
{{ with .Annotations.service_owner }}Owner: {{ . }}{{ end }}
{{ with .Annotations.runbook_url }}<a href="{{ . }}">Runbook</a>{{ end }}
```

Emptying all four removes them.

## Counting versus storing

Two things happen to every span, and they are separate on purpose:

- **Counted.** The agent counts and times every span into a few metrics.
  The numbers on the Services pages, and alert rules, use these. They are
  exact whatever is stored.
- **Stored.** The span itself is kept so the trace can be looked at. This
  is what takes space, so it can be sampled: `traces.sample: 0.1` stores
  one trace in ten. The choice is made from the trace id, so every service
  keeps or drops the *same* traces and a stored trace is complete. A span
  that **failed** is always stored, and so is one slower than
  `slower_than`, and so is a call to a language model that reports its
  tokens (what it cost stays visible); such a span can then appear without
  the rest of its trace, which the trace page says.

Stored spans go to **VictoriaTraces**, a third store next to the ones for
metrics and logs. The server needs to know where it is:

```yaml
storage:
  metrics_url: http://victoriametrics:8428
  logs_url: http://victorialogs:9428
  traces_url: http://victoriatraces:10428
```

`deploy/docker-compose.yml` runs one. Without `traces_url` the Services
pages still show every number (those are metrics), but there are no traces
to open, and the server drops the spans agents send. How long traces are
kept is VictoriaTraces' `-retentionPeriod` (7 days unless set).

Spans share the agent's and the server's byte allowance for logs
(`limits`). A trace is listed a few seconds after it ends.

## Metrics

| Metric | Meaning | Labels |
|---|---|---|
| `traces_spans_total` | spans seen | `service`, `span_name`, `kind` (server, client, producer, consumer), `status` (ok, error), and `service_version` when the resource has `service.version` |
| `traces_span_duration_seconds_bucket`, `_sum`, `_count` | how long they took | the same, plus `le` |
| `traces_service_calls_total` | calls a service made to something else | `service`, `peer`, `status` |
| `traces_service_call_duration_seconds_sum`, `_count` | how long those took | `service`, `peer`, `status` |

Internal spans (work inside a service that is neither a request nor a call
out) are stored but not counted. A service with more than 200 different
operation names has the rest counted as `(other)`: operation names should
be routes like `GET /orders/{id}`, not addresses with ids in them. The
same holds for versions: `service_version` is the version string only (cut
to 60 characters), at most 8 per service at a time, the rest `(other)`. A
query that sums by `service`, `span_name` or `kind` is unchanged by it.

Rules worth having:

```yaml
groups:
  - name: services
    rules:
      - alert: ServiceErrors
        expr: |
          sum by (service) (rate(traces_spans_total{kind=~"server|consumer",status="error"}[5m]))
            / sum by (service) (rate(traces_spans_total{kind=~"server|consumer"}[5m])) > 0.05
          and sum by (service) (rate(traces_spans_total{kind=~"server|consumer"}[5m])) > 0.2
        for: 5m
        labels: {severity: warning}
        annotations:
          summary: '{{ $value | humanizePercentage }} of requests to {{ $labels.service }} fail'
      - alert: ServiceSlow
        expr: histogram_quantile(0.95, sum by (service, le) (rate(traces_span_duration_seconds_bucket{kind="server"}[5m]))) > 1
        for: 10m
        labels: {severity: warning}
        annotations:
          summary: '95% of requests to {{ $labels.service }} take up to {{ $value | humanizeDuration }}'
```

## Finding traces yourself

The server passes on the trace store's own query APIs to signed-in users.

Spans as rows, filtered with LogsQL (what the trace lists use):

```bash
curl -G -H "Authorization: Bearer $VIGIL_ADMIN_TOKEN" https://vigil.example.com/api/v1/traces/query \
  --data-urlencode 'query="resource_attr:service.name":="checkout" status_code:2 | sort by (_time desc) | limit 20' \
  --data-urlencode 'start=1h'
```

Fields: `name` (the operation), `duration` (nanoseconds), `status_code` (2
is failed), `status_message`, `kind` (2 server, 3 client, 4 producer, 5
consumer, 1 internal), `trace_id`, `span_id`, `parent_span_id`, `agent`
(the vigil agent it came through), the span's attributes as
`span_attr:<name>` and the resource's as `resource_attr:<name>`. Names with
a colon or a dot go in quotes, as above.

The Jaeger query API, for a whole trace and for tools that speak it:

```
/api/v1/traces/jaeger/api/traces/<trace id>
/api/v1/traces/jaeger/api/traces?service=checkout&minDuration=1s&start=…&end=…
/api/v1/traces/jaeger/api/services
/api/v1/traces/jaeger/api/services/<service>/operations
/api/v1/traces/jaeger/api/dependencies
```

Grafana's Jaeger data source works against
`https://vigil.example.com/api/v1/traces/jaeger` with the admin token as a
bearer token.

### What spans carry, and a trace as a file

On a service's page, **Attributes** (next to the trace filters) lists every
attribute the service's stored spans carry in the time range: how many
spans have it, its type and its most common values. The names are the
trace store's: `span_attr:http.route`, `resource_attr:host.name`, `name`,
`status_code`. Use them in a LogsQL query over spans (above) or in an SLO
or alert matcher.

A trace's page has **Download as OTLP JSON**: the whole trace as an OTLP
traces file, for an incident, a postmortem or a developer. Such a file, or
one from any OpenTelemetry tool, opens under **Explore → Open a file** as a
waterfall, without being stored ([Explore](explore.md#otlp-json-in-and-out)).

## Limits of this version

- OTLP over HTTP with protobuf only; no gRPC, no JSON.
- Senders authenticate with a bearer token, not a client certificate.
- What a service depends on comes from attributes on its client spans
  (`peer.service`, `db.system`, `messaging.system`, `server.address`). A
  client span that names nothing is not shown as a dependency.
- Traces need VictoriaTraces; there is no fallback to another store.
- Apdex is interpolated inside a histogram bucket unless T and 4T are
  both bucket bounds (25 ms, 250 ms, 2.5 s); a T set per operation is not
  possible, only per service.
- Sampling is decided when a span arrives, not after the trace is complete,
  so "store every trace in which anything failed" is not possible; the
  failed span itself is stored.
- The map shows a call between two services only if the client span names
  the other one (`peer.service`) or a stored trace shows it; one known only
  by its address (`server.address`) appears as an outside host.
