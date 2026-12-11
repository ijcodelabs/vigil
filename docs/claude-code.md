# Claude Code

What Claude Code costs and what it does: spend and tokens by person,
model and subagent, sessions, tools, refused tool calls and API errors.
vigil takes Claude Code's own OpenTelemetry output; nothing is installed
next to it.

This is the first of the AI modules, integrations named `ai_module_<tool>`
that watch AI coding tools. They are switched on and off like any
integration (see [Fleet](fleet.md)).

## Switch it on

On the server, a profile that switches the integration on for the machines
where people run Claude Code. The agents report a running `claude` process
by themselves (`detected_ai_module_claude`):

```yaml
select:
  - detected_ai_module_claude="true"
priority: 15
integrations:
  ai_module_claude: {}
```

This opens the agent's OpenTelemetry endpoint on `127.0.0.1:4318`, starts
the rules and installs the "Claude Code" dashboard.

Then point Claude Code at the agent, in `~/.claude/settings.json` for one
person, or in Claude Code's managed settings for everyone on the machine
(so that it cannot be switched off):

```json
{
  "env": {
    "CLAUDE_CODE_ENABLE_TELEMETRY": "1",
    "OTEL_METRICS_EXPORTER": "otlp",
    "OTEL_LOGS_EXPORTER": "otlp",
    "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
    "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318"
  }
}
```

It has to be one of those two. A project's `.claude/settings.json` or
`.claude/settings.local.json` is only obeyed by Claude Code running
interactively in a terminal: `claude -p` and the sessions of the Claude
desktop app ignore telemetry settings from there, even in a trusted folder.
(Tried with Claude Code 2.1.299 and 2.1.303.)

Sessions of the desktop app report as `claude-code-desktop`, the terminal
as `claude-code`; the dashboard and rules take both. To split spend by
team, give the agent a label (`labels: {team: platform}` in its file or a
profile): every metric and event it passes on carries it.
`OTEL_RESOURCE_ATTRIBUTES` in Claude Code's settings works for the
terminal, but the desktop app sets that variable itself and the app's
value wins.

## What arrives

| | What | Where |
|---|---|---|
| Metrics | `claude_code_cost_usage_total` (USD), `claude_code_token_usage_total` (`type`: input, output, cacheRead, cacheCreation), sessions, active time, lines of code, commits, pull requests; by `model`, `query_source` (main, subagent, auxiliary), `agent_name`, `user_email`, `team` | metric store |
| Events | one log line per API call (`claude_code.api_request`, with cost, tokens, duration), API error, prompt, tool call and decision, finished subagent; with `session_id` and `prompt_id` | log store |
| Traces | optional, beta in Claude Code: each prompt as a trace, subagents nested under the tool call that started them | trace store |

The integration leaves the session and account ids that Claude Code puts on
every metric point out of the metrics (`otlp.metrics.drop_labels`): with
them, every session would be a new series. Sessions are in the events.

Cost is what Claude Code computes at API prices. On a subscription that is
what the same use would cost through the API, not what is billed. Say
which it is with the integration's `billing` parameter, `api` (the
default) or `subscription`; the [AI costs](finops.md) dashboard then counts
it as billed or shows it apart as API-equivalent:

```yaml
integrations:
  ai_module_claude:
    billing: subscription
```

Traces need two more settings in Claude Code and a trace store in vigil
(see [Services and traces](apm.md)):

```json
"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
"OTEL_TRACES_EXPORTER": "otlp"
```

## Content: prompts, commands, tool output

Claude Code sends no content unless told to. Each of these settings adds
some, and each is a decision about what the people who can read vigil may
read:

| Setting | Adds |
|---|---|
| `OTEL_LOG_USER_PROMPTS=1` | the text of prompts (events and traces) |
| `OTEL_LOG_ASSISTANT_RESPONSES=1` | Claude's replies |
| `OTEL_LOG_TOOL_DETAILS=1` | tool inputs: shell commands, file paths, the first part of a subagent's instructions |
| `OTEL_LOG_TOOL_CONTENT=1` | tool output (traces only): what commands printed, what files held |
| `OTEL_LOG_RAW_API_BODIES` | whole API requests, the conversation included |

`OTEL_LOG_TOOL_CONTENT` is the dangerous one: when Claude Code reads a
`.env` file, its contents are the output. The agent masks secrets in
everything it passes on (see [Secrets in what is sent](configs.md)), but
masking recognises common shapes of keys and passwords, not everything a
file may hold. Everyone who can sign in to vigil, viewers included, can
read events and traces.

## Alerts

| Alert | When | Parameter (default) |
|---|---|---|
| ClaudeCodeOverBudget | a person's use cost more than the budget in 24 hours | `daily_budget` (50 USD) |
| ClaudeCodeRunawaySession | one session cost more than this in 15 minutes | `runaway_usd` (5 USD) |
| ClaudeCodeApiErrors | more API errors than this from one machine in 5 minutes | `error_burst` (10) |
| ClaudeCodeWaitingOnYou | a session has waited on its owner this many minutes (see [Live state](#live-state)) | `waiting_minutes` (10) |
| ClaudeCodeSessionCostOutlier | a session that is still going has cost this many times the 95th percentile of whole sessions of the last 30 days (see [Unusual sessions](#unusual-sessions)) | `outlier_factor` (2) |

Parameters are given where the integration is switched on, for example
`ai_module_claude: {daily_budget: "20"}`. The rules run once for the whole
server, so when several profiles give values, the profile with the highest
priority decides.

## The dashboard

Spend, tokens, sessions and people in the shown time; how much input was
read from cache and how much was spent by subagents; spend over time by
model and by main conversation or subagent; tables of spend by person,
subagent and model; the most expensive sessions; tools with their failures
and duration; subagent runs; refused tool calls; the latest API errors.
The `person` picker narrows everything to one person.

## Sessions

The Sessions page (in the menu while an AI module is switched on) lists
the sessions of the shown time: person, machine, prompts, API calls,
tokens, cost, the share spent by subagents, how long it ran and API
errors. Most recent or most expensive first, for everyone or one person,
all sessions or only the unusual ones (see [Unusual sessions](#unusual-sessions)).

A session's page shows its cost split by who spent it (the main
conversation, each subagent, small helper calls such as the session
title) and its prompts in order: what each cost, its API calls, tools and
subagents, and how long it took. Click a prompt for everything that
happened in it, line by line: API calls with model, tokens and cost,
permission decisions, tool calls with their input, replies, finished
subagents and errors. Prompt text, tool input and replies show only when
Claude Code is set to send them (see above). Where traces are kept, a
prompt links to its trace, with subagents nested under the tool call that
started them.

## Unusual sessions

The Sessions page marks sessions that are far above the usual, compared
with every Claude Code session of the last 30 days that made an API call.
A session is **unusual** in a measure when it is above the 95th percentile
of those sessions and at least twice their median; how many times the
median it is shows as "times the usual". The measures are cost, tokens,
API calls, tool calls, prompts and length (first to last API call). The
second condition keeps a tight spread, where every session costs about
the same, from marking its top 5%. With fewer than 20 sessions in the 30
days nothing is called unusual: there is no usual to compare with.

- **Unusual sessions**, above the list: the unusual sessions of the shown
  time, the most unusual first, what each is unusual in (for example
  "cost $12.00, 10× the usual $1.20") and whether it is still going
  (an API call in the last 15 minutes). Click one to open it.
- In the list, an **unusual** badge with the largest multiple (hover for
  the measures), and **Only unusual** to show just those.
- A session's page says in what it is unusual, if it is.

The 30 days come from Claude Code's events in the log store, so they are
only as long as logs are kept: with 14 days of logs, the usual is that of
14 days. The server reads them at most every 10 minutes. API:
`GET /api/v1/sessions/outliers`.

**A session whose cost runs away.** Every minute while a session is
going, the server writes its cost so far as
`vigil_ai_session_cost_usd{tool, agent, session_id, user_email}` and the
95th percentile of the cost of whole sessions of the last 30 days as
`vigil_ai_session_cost_p95_usd{tool}`. `ClaudeCodeSessionCostOutlier`
fires when a session's cost so far is more than `outlier_factor` (default
2) times that percentile; the alert's value is the multiple. It names
the person, the machine and the session, so it can be stopped while it
runs. A rule of your own can compare the same two metrics differently, or
with a fixed budget: `vigil_ai_session_cost_usd{tool="claude_code"} > 20`.
`ClaudeCodeRunawaySession` stays the check on how fast a session spends
(`runaway_usd` in 15 minutes), and needs no history.

## Audit trail: who ran what, where

Claude Code's telemetry counts and prices; it says which command ran in
which folder, and as which account on the machine, only with every content
setting on. Claude Code's hooks see exactly that, one call at a time.
`vigil-agent claude-hook` is a hook that sends one log line per call to the
agent on the same machine:

| Hook | Line says |
|---|---|
| `PostToolUse`, `PostToolUseFailure` | the tool, its command, file, pattern or address, how long it took, the size of its output, the error |
| `PermissionRequest`, `PermissionDenied` | which tool asked, and why it was refused (auto mode) |
| `SubagentStart`, `SubagentStop` | which subagent ran |
| `UserPromptSubmit` | that a prompt came, and its length |
| `SessionStart`, `SessionEnd` | how a session began and ended |
| `Notification`, `Stop` | that Claude Code waits for a permission or an answer, or finished its turn (for [Live state](#live-state)) |

Every line carries the session and prompt, the folder, the operating-system
account, and the subagent a call came from. A tool's output is never sent,
only its size: when Claude Code reads a `.env` file, the hook is given the
file. The agent masks secrets in a command line as in any log line.

Register it in `~/.claude/settings.json`, or in managed settings so that
it cannot be removed:

```json
{
  "hooks": {
    "PostToolUse":        [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "PostToolUseFailure": [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "PermissionRequest":  [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "PermissionDenied":   [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "SubagentStart":      [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "SubagentStop":       [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "UserPromptSubmit":   [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "SessionStart":       [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "Notification":       [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "Stop":               [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook", "async": true}]}],
    "SessionEnd":         [{"hooks": [{"type": "command", "command": "vigil-agent claude-hook"}]}]
  }
}
```

`vigil-agent` is the agent's own binary; give its full path if it is not on
the `PATH` Claude Code sees. `async` lets Claude Code carry on without
waiting (a call takes about 80 ms, at most half a second when the agent
does not answer); `SessionEnd` is not async because Claude Code is about to
exit. The hook prints nothing and always exits 0: for some events Claude
Code would hand its output to the model, and exit code 2 would block a
prompt. A line that cannot be sent is lost.

Options: `-endpoint` (default `http://127.0.0.1:4318`, or
`VIGIL_OTLP_ENDPOINT`) and `-content`, which adds the text of prompts, the
full instructions given to subagents and the message of a notification
(which can quote Claude's question). Telemetry cuts those
instructions off after a couple of hundred characters; with `-content` the
hook has all of them (up to 2,000 characters a value). The same caution as
for Claude Code's content settings applies.

The lines arrive as `service="claude-code-hook"`, as events named
`claude_code.hook.<Hook>`. The dashboard's "Audit" panels show tool calls
by account, denied permissions and the latest shell commands, and a
session's page puts them in line with Claude Code's own events.

## Context cost per tool

Every tool result goes into the conversation and is paid for again on
every later call of the session (mostly as cache reads). The Claude Code
dashboard shows what each kind of tool adds:

- **Context added by tool**: per tool, the calls, how many failed and how
  many returned nothing, and the median, 90th percentile and total size of
  what it returned, in tokens estimated as bytes / 4. Failed and empty
  results are counted apart and left out of the sizes, so a broken tool
  never looks like the cheapest one. From Claude Code's own
  `tool_result` events (`tool_result_size_bytes`); nothing extra to set up.
- **Tool output that was a file read again** and **Files read again in a
  session**: the same file read more than once in one session, and how
  many tokens the extra reads added. From the hook's `PostToolUse` lines,
  which always name the file. A read after the file was changed is counted
  too, so a high number is a hint, not a verdict.

Claude Code does not say when it cut a tool's output short, so cut
results are not counted apart.

## Live state

The Sessions page starts with **Live now**: every session of the last 12
hours on every machine, and whether it is

| State | From the hook's lines |
|---|---|
| **waiting on you** | the newest was a permission request or a question (`PermissionRequest`, or a `Notification` of type `permission_prompt` or `elicitation_dialog`), and nothing came after it |
| **working** | a prompt came, or a permission was answered, and lines keep coming |
| **idle** | the turn ended (`Stop`), or the session started and no prompt came yet |
| **quiet** | working, but nothing came for 10 minutes: a long command, or a terminal closed without `SessionEnd` |
| **ended** | `SessionEnd`; listed for an hour |

It needs the hook with at least `PermissionRequest`, `Notification`, `Stop`
and `UserPromptSubmit` registered (the settings above have them). Claude
Code's telemetry cannot do this: it reports a permission only once it was
decided.

A session that has waited on its owner for more than `waiting_minutes`
(parameter of `ai_module_claude`, default 10) raises
`ClaudeCodeWaitingOnYou` with severity `info`, naming the machine, the
project folder and what it waits for, so it reaches you through your
contacts, for example on Telegram. The server writes
`vigil_ai_session_waiting_seconds{tool, agent, session_id, os_user,
project, waiting_for}` for each waiting session; a rule of your own can use
it too. API: `GET /api/v1/sessions/live`.

## Not yet

- Comparing with the bill (the Claude Code Analytics API).
