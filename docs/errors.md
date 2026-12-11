# Errors

vigil reads the error lines your programs write and groups them into
**issues**: one issue for each fault, however many times it happens and
whatever values its message holds. An issue has a first and last time it
was seen, a count, a small history and its last example. Resolve an issue
once it is fixed: if it is seen again, it opens again and vigil alerts.

Nothing has to be set up. The server looks at the logs it already has.

## What counts as an error

Every minute the server reads the log lines that came in since its last
look:

- lines whose `level` is `error`, `err`, `fatal`, `crit`, `critical`,
  `alert`, `emerg` or `panic`, in any case (the journal's priorities and
  OpenTelemetry's severities both end up as one of these);
- lines without a level that hold a Go panic, a Python traceback or a
  stack trace (`    at ...` lines), such as a container's standard error.

Runtime events (`source=security`) are left out; they have their own
alerts.

A stack trace is only one line in the log store if the agent joined it
into one. For files and containers, a log template's `multiline.start`
does that (see [Agent configuration](configs.md)); OpenTelemetry log
records keep a stack trace in their `exception.stacktrace` attribute,
which vigil reads.

With a trace store (`storage.traces_url`), failed spans that carry an
exception event (`exception.type`, `exception.message`,
`exception.stacktrace`) become issues too. A failed span without an
exception does not; the service's error rate already counts it.

## How errors are grouped

Each error gets a **fingerprint**:

- With a stack trace, the fingerprint is the error's type (`ValueError`,
  `java.lang.IllegalStateException`, `TypeError`, a Go `panic`) and its
  stack frames, with line numbers, memory addresses, numbers and the
  directories files live in taken out. The message does not count: the
  same fault with another id in its message is the same issue, and the
  same code built somewhere else or a line further down is too. Go,
  Python, Java (and other JVM languages) and JavaScript stacks are read.
- Without one, it is the message made into a template: numbers, ids,
  quoted values, paths, URLs and e-mail addresses are replaced, so
  `user 'bob' not found` and `user 'ann' not found` are one issue.

The fingerprint includes where the error came from: the line's `service`,
`app`, `container`, `pod`, `unit` or `identifier`, the first one set (the
agent's name when there is none). The same library error in two services
is two issues.

The release an error was seen in comes from the line's `service.version`,
`version`, `release` or `app_version` field when there is one; the list
shows "since 1.4.0" for the release an issue was first seen in.

Secrets and e-mail addresses are masked in the example, the title and the
query, in the same way as for anything vigil sends to an AI model.

## The Errors page

**Errors** lists the open issues, last seen first. Filter by status
(open, resolved, ignored, all), service or words in the title, and sort
by last seen, by how often or by the newest. Each row has a bar for every
hour of the last day. **new** marks an issue first seen in the last 24
hours; **came back** one that was resolved and seen again.

An issue shows its count, when it was first and last seen (and in which
release), its counts by hour for two days and by day for two weeks, its
fingerprint and its last example as it was logged. **Its lines in
Explore** opens the lines like it: same source, the error's type in the
message, or for a message without one the same pattern as the line's
**Context** uses.

Admins can:

- **Resolve**: it is fixed. If a line written after that is seen, the
  issue opens again, is marked as having come back and raises an alert.
- **Ignore**: it is counted, never alerts and stays out of the open list.
- **Reopen**: back to open, without an alert.

## Alerts

- `ErrorIssueBack`: a resolved issue was seen again. Always on.
- `ErrorIssueNew`: an issue seen for the first time. Off unless
  `error_tracking.alert_new` is true; on a new installation every old
  error is new once.

Both go through the server's Alertmanager like any other alert (routing,
silences, maintenance windows and ignores apply) with the labels
`alertname`, `severity`, `source="errors"`, `service`, `issue` (its
number) and `agent` (where the last example came from), and an `issue`
annotation linking to the issue. Each alert ends by itself after ten
minutes, so a regression is told once.

## Settings

In the server's configuration file, all optional:

```yaml
error_tracking:
  enabled: true        # false turns the scan off
  alert_new: false     # alert on issues seen for the first time
  severity: warning    # of both alerts: info, warning or critical
  max_lines: 5000      # error lines read per minute
  filter: '-app:=noisy-batch'   # LogsQL added to the search for error lines
```

`max_lines` bounds the work of one pass. In a burst of more errors than
that in a minute, the first `max_lines` are counted and the rest of that
minute is passed over; the page says how many lines were passed over since
the server started. The scan keeps its place across restarts, and after a
stop it looks back at most a day.

At most 10,000 issues are kept. Hourly counts are kept for 14 days.

## Not yet

- Source maps for minified JavaScript.
- Errors read from the agents' batches as they arrive (the scan reads the
  log store, a minute behind).
- Merging two issues by hand, or comments on an issue.
