# Home

The first page after signing in. It says what needs attention now, what
will soon, and what happened since you last looked, without you opening
a dashboard. It reads one answer the server keeps up to date in the
background (`GET /api/v1/briefing`), so it opens at once and puts no load
on the stores; the links lead to the pages that do.

## Response, last 30 days

How the last 30 days went, once there were incidents: how many, by
severity; how long until someone took one on (acknowledged) and until it
ended, as the median and the time 90% stayed within; how many came back;
and the services (or resources) with the most incidents. Declared
incidents count, grouped as "declared by hand". The same numbers come
from `GET /api/v1/incidents/stats?days=N`.

## What it shows

- **Since you last looked:** how many incidents were opened and resolved
  since you last pressed **Mark as seen**. Everyone has their own marker;
  it moves only when you press the button, to what you were shown.
- **Coverage:** how many agents report, which rules cannot be evaluated,
  how many silences are in effect. An empty list means little when half
  the agents are silent, so the page says so.
- **Needs attention:** open incidents, most urgent first: unacknowledged
  before acknowledged, then by severity. Every firing alert is an
  incident (see [Alerts](alerts.md#incidents)). Incidents that belong to
  another are listed under it: everything on a host that is down under the
  host, a HAProxy server under its backend. Silenced incidents are hidden
  behind **Show silenced**. Each line links to where to look next: the
  container's logs, the capture of a detection, the site checks. An admin
  can press **I'm on it**, with a note the others see, or **Explain** (see
  below). When nothing is open the page says so plainly.
- **Coming up:** what will need attention, only where the reason is plain
  and the estimate can be shown:
  - a filesystem that will be **full** within 30 days, as a range ("6 to 9
    days"), with how much it fills a day and a link to the chart. It needs
    three days of data since the last cleanup or resize, the last day and
    the whole week must roughly agree, and filesystems under 1 GB are left
    out. The rate is the median of the slopes between samples, so a burst
    of temporary files barely moves it.
  - **certificates** that expire in 14 to 30 days (within 14 days the
    built-in `CertificateExpiresSoon` alert takes over).
  - **agents held back by their limits** in the last hour; they drop data
    when their spool fills.
  Worked out every ten minutes. "Soon" means within a week.
- **AI spend:** for the last 24 hours, what was billed against a usual
  day of the week before, subscription use at API prices apart, and how
  many models or GPUs have no price; below it the totals of the last 30
  days and the last year. The metric store keeps 30 days by default
  (`-retentionPeriod`), so a total that covers less than its period says
  from which date it counts. With a
  [history store](install.md#long-term-history) the totals read its hourly
  rollups when they reach further back. The longer totals are updated
  every 15 minutes.
  Shown when anything writes the cost metric (see [AI costs](finops.md)).
- **Alerts that keep coming back:** an alert that fired at least five
  times in a week, with how long it usually lasted and a link to its
  history. Whether it needs a longer `for`, a different threshold, a fix
  or a silence is for you to judge; the page suggests none.
- **Resolved in the last 24 hours.**

Clicking an incident shows its history: when it opened, was resolved,
came back, was acknowledged or silenced.

## Investigation

When an alert fires, vigil investigates by itself, at once and with no
language model, and keeps what it found with the incident. The dialog's
**Investigation** shows:

- one line: the likeliest cause, the first thing that degraded and the
  first change to the incident's own service or container (the same line
  goes into alert messages, below; changes elsewhere on the host or in the
  fleet are only in the panel, since many are unrelated);
- the **likely causes** in the incident's evidence (next section);
- **what degraded** in the quarter hour before the start, against the
  hour before that: traced services whose share of failed requests at
  least doubled (to 5% or more) or whose slowest 5% of requests got half
  again slower, checks that started failing, hosts that stopped reporting
  or came under pressure, containers that stopped or restarted, and
  out-of-memory kills;
- **what changed** before: a service version, a container image or a vigil
  agent version first seen in the hour before (not in the six hours before
  that), fleet profiles saved or deleted in the six hours before, errors
  seen for the first time or back after being resolved, and incidents that
  started in the hour before;
- the evidence as it was gathered then, which stays after the stores have
  dropped the data (incidents and their investigations are kept 30 days).

The newest run since the incident started is the one shown and sent, so
after **Run again** the alert's next message carries the new line.
Findings about the incident's own host or service come first, in bold.
Services count only with 20 or more requests in the quarter hour.
**Run again** looks again now, for anyone signed in; an incident from
before this existed, or one declared by hand, has **Investigate** instead.
In an alert storm only the first 30 alerts in ten minutes are investigated
by themselves, four at a time; the others wait for someone to press the
button.

The line is the alert's annotation `investigation`. An investigation
usually takes a few seconds and Alertmanager waits for the route's
`group_wait` (30 s unless changed) before the first message, so the line
is normally in it; put it in the message template like `ack_url`:

```
{{ with .Annotations.investigation }}{{ . }}{{ end }}
```

API: `GET /api/v1/incidents/{id}/investigation` (the latest one of the
incident's current episode, and whether one is running), `POST` to run it
again.

## Likely causes

The same dialog lists up to five **likely causes**, strongest first, each
with what points to it and the one check that would confirm or rule it
out. vigil finds them itself, with fixed patterns and no language model,
in the evidence it would gather for an explanation (below):

- measured signs, which rank highest (**measured**): out-of-memory events
  or a container near its memory limit, exit code 137 or another failure
  code, two or more restarts in the hour, pressure on the host, an expired
  or nearly expired certificate, a check answering 401, 403 or 5xx, slow
  DNS or connects, a configuration change in the six hours before;
- words in the log lines before the start (**from log lines**): timeouts,
  refused connections, names that do not resolve, refused credentials,
  certificate errors, out of memory, full disks, crashes and stack traces,
  rate and file limits. One line is a hint; three or more count more, but
  never as much as a measurement.

The log lines are read on the server for this, also when `ai.data` does
not allow them to be sent. Without any sign the list says so. With a
language model set up, the list is one of the last items of the evidence
an explanation gets, with the investigation's findings after it, so the
model can confirm them, rule causes out or add others. API: `GET /api/v1/incidents/{id}/causes`.

## AI explanations

With a language model set up, an admin can press **Explain** on an
incident (and on a log line in Explore, see
[Explore → A line's context](explore.md#a-lines-context)). vigil gathers the evidence itself, chosen by the kind of
incident; no model decides what to look at:

- the incident, its history and the other open incidents of the host;
- the alert rule behind it; the agent (reporting or not, version, facts);
- configuration changes in the six hours before it started;
- metric summaries of the hour before: for a container its state, exit
  code, restarts, memory and out-of-memory events; for a silent host its
  memory, pressure and the agent's own memory; for a check its answers,
  status and timings; for a HAProxy backend its server states;
- for a runtime detection, the latest matching events **without command
  lines**;
- masked log excerpts from just before the start, only when the server
  allows them (`data: [logs]`).

Before anything is sent the dialog shows exactly what would be: every
item, its class and size, and what was left out and why. **Send and
explain** sends it and shows the answer: what is wrong, the likely cause
with a confidence, the facts it rests on (each citing the evidence items,
which open on a click), what is unknown, and what to check next. A fact
that cites nothing is marked *interpretation*; one that cites evidence
that was never sent is marked in red. Everyone can say whether it was
right, partly right, wrong or unhelpful, with a note; that record is the
only way to know how far to trust these.

Every explanation is stored with the evidence exactly as sent, the model,
the tokens, the cost and the time it took. Whatever was in the bundle was
masked again on the server first: credentials (as the agent masks them)
and e-mail addresses. Captures, command lines and the prompt or tool
content of AI coding tools are never sent.

In the server config:

```yaml
costs:
  tokens:
    - {model: claude-opus-5-5, input: 4.00, output: 20.00, cache_read: 0.20, cache_write: 5.00}
ai:
  provider: anthropic           # the only one so far
  model: claude-opus-5-5        # the default
  effort: low                   # low, medium, high, xhigh, max
  api_key_file: /etc/vigil/anthropic-key   # or leave it out and keep the key in OpenBao: see Secrets
  monthly_budget: 20            # required; in the currency of costs
  data: [logs]                  # optional: also send masked log excerpts
```

(The prices above are an example of the format; check your provider's
current prices.) The model needs a price in `costs.tokens`, because
`monthly_budget` is kept by pricing every call; once it is spent, Explain
refuses until the next month. The key is read from its file on every
call, so a new key needs no restart (or, without `api_key_file`, from
your OpenBao or Vault: see [Secrets](secrets.md)), and nothing in the server's
environment (`ANTHROPIC_API_KEY`, `ANTHROPIC_BASE_URL`, credential
profiles) is used. An admin can **Pause** AI on the Home page; nothing is
sent while paused, from any part of vigil. The budget counts every call
vigil makes to the model, failed ones too (they can use tokens). What the
calls cost also appears in
[AI costs](finops.md) as the source `vigil`.

Give vigil a key of its own, in a workspace with its own spending limit
at the provider, so a leaked key cannot run up a bill beyond that limit.

## Views from a prompt

With a language model set up, admins see a field on the Home page: say
what you want to look at ("load per host and the 500s in the logs of
web-1") and **Build view**. The model writes a dashboard, vigil draws it
here over the last hour, and you change it with more requests ("only the
load, per host", "drop the logs panel") until it is right. **Save as
dashboard** makes it an ordinary dashboard in the list, which anyone can
open and admins can edit; opening it again asks no model.

What keeps it honest:

- The model answers in vigil's own dashboard format and only part of it:
  at most 8 panels of the kinds lines, single number, table and log lines,
  at most 3 queries each and 16 in all, no variables, no maps, range
  selectors up to a day. Anything else is refused; the draft stays as it
  was and the refusal is shown, and told to the model on the next request.
- vigil runs every query once over the last hour, each with 5 seconds to
  answer, before drawing it. A panel whose query fails, is too slow or
  returns more than 500 series is marked instead of drawn. **No data** is
  not a failure: a quiet service has none. **Save** runs the queries again
  and refuses while one fails. Whether a query that runs answers your
  question, only you can tell: **queries** under each panel shows them.
- A host you name is looked up by vigil among its agents (the exact name,
  in any case). The model gets a reference to it, not a list of hosts, and
  vigil writes the name into the query itself, so the model cannot widen
  it to other hosts. A name vigil does not know is not looked up further;
  the model asks you instead.
- **What is sent** shows it: your words, the hosts recognised in them, the
  draft, your earlier requests in it and how its queries did, plus a
  catalog that is the same for everyone (vigil's metric reference, its
  query primers, and the queries of the dashboards that come with vigil and
  its built-in integrations; about 30 KB, cached by the provider). No
  metric values, log lines or lists of hosts.
- Every request counts against the monthly budget, Pause stops it, and
  its cost appears in [AI costs](finops.md) with `tool="view"`. One
  request at a time per admin; **Cancel** stops waiting (what the model
  already used is still counted).

A draft belongs to the admin who made it and is removed after a day
without changes, or when it is saved or discarded. What each request sent
and got back, and where it was saved, is kept for 30 days.

## The interface

The buttons at the bottom of the sidebar:

- **Theme** cycles through dark, light and **tempest** (teal on deep
  navy, for a screen on the wall). Before you pick one, the interface
  follows the system's light or dark setting.
- **Collapse** folds the sidebar to its icons; hover over one for its
  name. The sidebar stays in place while the page scrolls.
- **Password** and **Sign out**; above them your name, role and the
  server's version.

Both choices are kept in the browser (`vigil-theme`, `vigil-sidebar` in
local storage), so each browser remembers its own. On a phone the sidebar
becomes a row of page links that scrolls sideways, and Collapse is
hidden.

## Not here yet

Views with variables or maps, views that answer from data ("summarise
these errors"), explanations made on their own when an incident starts, memory and other
trends, grading of security findings, other model providers, and the same
summary as a message to Telegram or Slack. See
`memory/context/direction.md` in the repository for the plan.
