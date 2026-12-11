import { html, useState, api, useLoad, Tabs, Badge, Chips, ErrorBox, Dialog, YamlEditor, ago, until, fmtNum } from './lib.js';
import { Checkins } from './checkins.js';
import { Maintenance } from './maintenance.js';
import { StatusPage } from './statuspage.js';
import { Oncall } from './oncall.js';
import { BacktestDialog } from './backtest.js';
import { Calibration } from './calibration.js';
import { ContactSecrets } from './contactsecrets.js';
import { VerdictRates, useVerdictRates } from './security.js';

const AM = '/alertmanager/api/v2';
const fingerprint = labels => Object.entries(labels).sort().map(([k, v]) => k + '=' + v).join('\u0001');

// anomalyWords says an anomaly block's options the way the alert form offers them.
function anomalyWords(a) {
  const dir = { up: 'higher', down: 'lower' }[a.direction] || 'higher or lower';
  return `${dir} than the last ${a.weeks || 4} weeks by more than ${a.sensitivity || 3} spreads`;
}

export function Alerts({ route, admin }) {
  const tabs = [['active', 'Alerts'], ['rules', 'Rules'], ['calibration', 'Calibration'], ['silences', 'Silences'], ['maintenance', 'Maintenance'], ['checkins', 'Check-ins'], ['oncall', 'On-call'], ['status', 'Status page']];
  if (admin) tabs.push(['contacts', 'Contacts & routing']);
  const tab = tabs.some(t => t[0] === route.parts[1]) ? route.parts[1] : 'active';
  const View = { active: Active, rules: Rules, calibration: Calibration, silences: Silences, maintenance: Maintenance, checkins: Checkins, oncall: Oncall, status: StatusPage, contacts: Contacts }[tab];
  return html`
    <div class="head"><h1>Alerts</h1><span class="spacer"></span>
      <a class="btn" href="/docs/alerts" target="_blank" rel="noopener">Help</a></div>
    <${Tabs} base="alerts" current=${tab} tabs=${tabs} />
    <${View} admin=${admin} />`;
}

function Active({ admin }) {
  const { data, error, reload } = useLoad(async () => {
    const [rules, am] = await Promise.all([api('/api/v1/rules'), api(AM + '/alerts')]);
    const silenced = new Set(am.filter(a => a.status.state === 'suppressed').map(a => fingerprint(a.labels)));
    const out = [], fromRules = new Set();
    for (const g of rules.data.groups) for (const r of g.rules) for (const a of r.alerts || []) {
      fromRules.add(fingerprint(a.labels));
      out.push({ ...a, group: g.name, silenced: silenced.has(fingerprint(a.labels)) });
    }
    // Runtime detections are raised by agents directly, not by a rule here.
    for (const a of am) {
      if (fromRules.has(fingerprint(a.labels))) continue;
      out.push({ labels: a.labels, annotations: a.annotations, state: 'firing', activeAt: a.startsAt,
        silenced: a.status.state === 'suppressed' });
    }
    const rank = a => (a.state === 'firing' ? (a.silenced ? 1 : 0) : 2);
    return out.sort((a, b) => rank(a) - rank(b) || a.labels.alertname.localeCompare(b.labels.alertname));
  }, [], 10000);
  const [silence, setSilence] = useState(null);
  const [ignore, setIgnore] = useState(null);

  return html`
    <${ErrorBox} error=${error} />
    <div class="panel flush">${!data ? html`<div class="empty">Loading…</div>` : data.length === 0
      ? html`<div class="empty">Nothing is firing or pending.</div>`
      : html`<table class="fixed">
        <thead><tr><th style="width: 96px">State</th><th style="width: 38%">Alert</th><th>Labels</th><th style="width: 86px">Since</th>
          <th style="width: 90px; text-align: right">Value</th><th style="width: 92px"></th></tr></thead>
        <tbody>${data.map(a => html`<tr>
          <td>${a.silenced ? html`<${Badge} kind="off">silenced<//>` : a.state === 'firing' ? html`<${Badge} kind="bad">firing<//>` : html`<${Badge} kind="warn">pending<//>`}</td>
          <td><strong>${a.labels.alertname}</strong>
            ${a.labels.severity && html` <span class="muted">${a.labels.severity}</span>`}
            <div class="muted">${a.annotations.summary || a.annotations.description || ''}
              ${a.annotations.capture_id && html` · <a href="#/captures/${a.annotations.capture_id}">open capture</a>`}</div></td>
          <td><${Chips} labels=${a.labels} skip=${['alertname', 'severity']} /></td>
          <td style="white-space: nowrap">${ago(a.activeAt)}</td>
          <td class="num mono">${a.value === undefined ? '' : fmtNum(a.value)}</td>
          <td style="text-align: right; white-space: nowrap">${admin && !a.silenced && html`<button class="small" onClick=${() => setSilence(a.labels)}>Silence</button>
            <button class="small" title="Keep it quiet until you say otherwise" onClick=${() => setIgnore(a.labels)}>Ignore</button>`}</td>
        </tr>`)}</tbody></table>`}</div>
    <p class="muted">Pending alerts have met their condition but not yet for as long as the rule requires. This list refreshes every 10 seconds.</p>
    ${silence && html`<${SilenceForm} labels=${silence} onClose=${() => { setSilence(null); reload(); }} />`}
    ${ignore && html`<${IgnoreForm} labels=${ignore} onClose=${() => { setIgnore(null); reload(); }} />`}`;
}

function Rules({ admin }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/rules'), [], 15000);
  const [editing, setEditing] = useState(false);
  const [backtest, setBacktest] = useState(null); // { rule, interval }
  const groups = data ? data.data.groups : null;
  // Verdicts on security incidents, by rule name, for the false-alarm rate.
  const { data: verdicts } = useVerdictRates(30);
  const verdictOf = name => verdicts?.rules.find(v => v.rule === name && v.judged > 0);
  const state = r => r.health === 'err' ? html`<${Badge} kind="bad">error<//>`
    : r.type === 'recording' ? html`<${Badge} kind="info">recording<//>`
    : r.state === 'firing' ? html`<${Badge} kind="bad">firing<//>`
    : r.state === 'pending' ? html`<${Badge} kind="warn">pending<//>`
    : r.health === 'unknown' ? html`<${Badge} kind="off">not run yet<//>` : html`<${Badge} kind="ok">ok<//>`;

  return html`
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">Prometheus rule-file format. A group with <code>type: logs</code> uses LogsQL.</span><span class="spacer"></span>
      ${admin && html`<button class="primary" onClick=${() => setEditing(true)}>Edit rule file</button>`}
    </div>
    <${ErrorBox} error=${error} />
    <${VerdictRates} />
    ${groups && groups.length === 0 && html`<div class="panel empty">No rules yet.${admin && ' Use “Edit rule file” to add some.'}</div>`}
    ${(groups || []).map(g => html`<div class="panel flush">
      <div style="padding: 10px 14px; border-bottom: 1px solid var(--border)"><strong>${g.name}</strong>
        <span class="muted"> · ${g.type} · every ${g.interval}s${g.name === 'builtin' && ' · comes with vigil; an alert of the same name in the rule file replaces one'}</span></div>
      <table><tbody>${g.rules.map(r => html`<tr>
        <td style="width: 110px">${state(r)}</td>
        <td><strong>${r.name}</strong>${r.duration > 0 && html`<span class="muted"> · for ${r.duration}s</span>`}
          ${r.labels?.category === 'security' && html` <${Badge} kind="info">security<//>`}
          ${verdictOf(r.name) && html` <span class="muted" title="Verdicts on its incidents in the last 30 days">· ${verdictOf(r.name).false_alarm} of ${verdictOf(r.name).judged} false alarms</span>`}
          ${r.anomaly ? html`<div class="muted">Unusual for the hour and weekday (${anomalyWords(r.anomaly)}):</div>
            <div class="mono muted" style="overflow-wrap: anywhere">${r.anomaly.expr}</div>
            <details><summary class="muted" style="cursor: pointer; font-size: 12px">The expression vigil runs</summary>
              <div class="mono muted" style="overflow-wrap: anywhere; font-size: 12px">${r.query}</div></details>`
          : html`<div class="mono muted" style="overflow-wrap: anywhere">${r.query}</div>`}
          ${r.lastError && html`<div class="error">${r.lastError}</div>`}</td>
        <td class="muted" style="white-space: nowrap; text-align: right">${r.health === 'unknown' ? '' : 'checked ' + ago(r.lastEvaluation)}
          ${r.type === 'alerting' && g.type === 'metrics' && html`<div style="margin-top: 4px"><button class="small" title="How often it would have fired over the last days" onClick=${() => setBacktest({ rule: r, interval: g.interval })}>Backtest</button></div>`}</td>
      </tr>`)}</tbody></table></div>`)}
    ${editing && html`<${YamlEditor} title="Rule file"
      help="Saving replaces all rules. Every expression is run once against its store first; if anything is wrong, nothing changes and the reason is shown."
      load=${() => api('/api/v1/rules/config')} save=${text => api('/api/v1/rules/config', { method: 'PUT', body: text })}
      history="/api/v1/rules/config/versions"
      onClose=${saved => { setEditing(false); if (saved) reload(); }} />`}
    ${backtest && html`<${BacktestDialog} rule=${backtest.rule} interval=${backtest.interval} onClose=${() => setBacktest(null)} />`}`;
}

// managedBy tells silences vigil keeps itself (for an ignore or a
// maintenance window) from those made by hand.
const managedBy = s => s.createdBy.startsWith('ignore:') ? 'ignored' : s.createdBy.startsWith('maintenance:') ? 'maintenance' : '';

function Silences({ admin }) {
  const { data, error, reload } = useLoad(() => api(AM + '/silences'), [], 15000);
  const { data: ignores, reload: reloadIgnores } = useLoad(() => api('/api/v1/ignores'), [], 30000);
  const unignore = async i => {
    if (!confirm(`Stop ignoring these alerts? They notify again at once if they fire.\n\n${i.matchers.join('\n')}`)) return;
    try { await api(`/api/v1/ignores/${i.id}`, { method: 'DELETE' }); reloadIgnores(); reload(); } catch (e) { alert(e.message); }
  };
  const [adding, setAdding] = useState(false);
  const [showExpired, setShowExpired] = useState(false);
  const expire = async s => {
    if (!confirm('End this silence now? Matching alerts will notify again.')) return;
    try { await api(`${AM}/silence/${s.id}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  const list = (data || []).filter(s => showExpired || s.status.state !== 'expired')
    .sort((a, b) => (a.status.state === 'expired') - (b.status.state === 'expired') || a.endsAt.localeCompare(b.endsAt));
  const matcher = m => `${m.name}${m.isEqual === false ? '!' : ''}${m.isRegex ? '=~' : '='}${m.value}`;

  return html`
    <div class="row" style="margin-bottom: 14px">
      <label style="margin: 0"><input type="checkbox" checked=${showExpired} onChange=${e => setShowExpired(e.target.checked)} /> Show ended silences</label>
      <span class="spacer"></span>
      ${admin && html`<button class="primary" onClick=${() => setAdding(true)}>New silence</button>`}
    </div>
    <${ErrorBox} error=${error} />
    ${ignores?.length > 0 && html`<h2 class="section" style="margin-top: 0">Ignored alerts</h2>
      <p class="muted" style="margin-top: -4px">Quiet until you stop ignoring them: vigil renews their silence every month.</p>
      <div class="panel flush" style="margin-bottom: 18px"><table>
        <thead><tr><th>Alerts where</th><th>Why</th><th>By</th><th>Since</th><th></th></tr></thead>
        <tbody>${ignores.map(i => html`<tr>
          <td>${i.matchers.map(m => html`<span class="chip">${m}</span>`)}</td><td>${i.reason}</td><td>${i.author}</td>
          <td title=${new Date(i.created).toLocaleString()}>${new Date(i.created).toLocaleDateString()}</td>
          <td style="text-align: right">${admin && html`<button class="small" onClick=${() => unignore(i)}>Stop ignoring</button>`}</td>
        </tr>`)}</tbody></table></div>
      <h2 class="section">Silences</h2>`}
    <div class="panel flush">${list.length === 0 ? html`<div class="empty">${data ? 'No silences.' : 'Loading…'}</div>` : html`<table>
      <thead><tr><th>State</th><th>Matches alerts where</th><th>Reason</th><th>By</th><th>Ends</th><th></th></tr></thead>
      <tbody>${list.map(s => html`<tr>
        <td><${Badge} kind=${s.status.state === 'active' ? 'info' : 'off'}>${s.status.state === 'expired' ? 'ended' : s.status.state}<//>
          ${managedBy(s) && html` <span class="muted" style="font-size: 12px">${managedBy(s)}</span>`}</td>
        <td>${s.matchers.map(m => html`<span class="chip">${matcher(m)}</span>`)}</td>
        <td>${s.comment}</td><td>${s.createdBy}</td>
        <td style="white-space: nowrap" title=${new Date(s.endsAt).toLocaleString()}>${until(s.endsAt)}</td>
        <td style="text-align: right">${admin && s.status.state !== 'expired' && !managedBy(s) && html`<button class="small" onClick=${() => expire(s)}>End now</button>`}</td>
      </tr>`)}</tbody></table>`}</div>
    ${adding && html`<${SilenceForm} labels=${{}} onClose=${() => { setAdding(false); reload(); }} />`}`;
}

const DURATIONS = [['1 hour', 1], ['2 hours', 2], ['4 hours', 4], ['8 hours', 8], ['1 day', 24], ['3 days', 72], ['1 week', 168]];

// IgnoreForm ignores alerts until someone stops it: matchers as for a
// silence (the alert's labels to start from, severity left out so a change
// of severity stays ignored), and why.
function IgnoreForm({ labels, onClose }) {
  const [error, setError] = useState(null);
  const initial = Object.entries(labels).filter(([k]) => k !== 'severity').sort().map(([k, v]) => `${k}=${v}`).join('\n');
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    try {
      await api('/api/v1/ignores', { method: 'POST', body: { matchers: f.get('matchers').split('\n').map(l => l.trim()).filter(Boolean), reason: f.get('reason').trim() } });
      onClose();
    } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title="Ignore alerts" onClose=${onClose}><form onSubmit=${submit}>
    <p class="muted" style="margin-top: 0">For alerts that are wrong on purpose. They stay quiet until you stop ignoring them under
      Alerts → Silences; nobody has to silence them again every week.</p>
    <div class="field"><label>Ignore alerts whose labels match all of these (one per line; widen it, e.g. alertname=~Haproxy.* for every HAProxy alert of a backend)</label>
      <textarea name="matchers" rows="5" spellcheck="false" required defaultValue=${initial}></textarea></div>
    <div class="field"><label>Why</label><input name="reason" required maxlength="300" placeholder="The archive backend is switched off on purpose" /></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">Ignore</button></div>
  </form><//>`;
}

// SilenceForm creates a silence. Matchers are one per line: label=value,
// label!=value, label=~regex or label!~regex.
function SilenceForm({ labels, onClose }) {
  const [error, setError] = useState(null);
  const initial = Object.entries(labels).sort().map(([k, v]) => `${k}=${v}`).join('\n');
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    const matchers = [];
    for (const line of f.get('matchers').split('\n').map(l => l.trim()).filter(Boolean)) {
      const m = line.match(/^([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|!=|=)\s*"?(.*?)"?$/);
      if (!m) return setError(`Cannot read “${line}”. Write one matcher per line, like  alertname=HostDown  or  agent=~web-.*`);
      matchers.push({ name: m[1], value: m[3], isRegex: m[2].includes('~'), isEqual: !m[2].startsWith('!') });
    }
    if (!matchers.length) return setError('Add at least one matcher, otherwise the silence would cover every alert.');
    const now = new Date();
    try {
      const me = await api('/api/v1/me');
      await api(AM + '/silences', { method: 'POST', body: {
        matchers, startsAt: now.toISOString(), endsAt: new Date(now.getTime() + f.get('hours') * 3600e3).toISOString(),
        createdBy: me.user, comment: f.get('comment'),
      } });
      onClose();
    } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title="Silence alerts" onClose=${onClose}><form onSubmit=${submit}>
    <div class="field"><label>Silence alerts whose labels match all of these (one per line)</label>
      <textarea name="matchers" rows="5" spellcheck="false" required>${initial}</textarea></div>
    <div class="field"><label>For how long</label><select name="hours">${DURATIONS.map(([l, h]) => html`<option value=${h} selected=${h === 2}>${l}</option>`)}</select></div>
    <div class="field"><label>Reason</label><input name="comment" required placeholder="Why these alerts can be ignored for now" /></div>
    <${ErrorBox} error=${error} />
    <p class="muted" style="font-size: 12.5px">The contacts of the alerts this covers are told who silenced them, until when, and the comment.</p>
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">Silence</button></div>
  </form><//>`;
}

// TestButton sends one test message through one integration of a contact,
// of the saved configuration or, with config, of the text in the editor.
function TestButton({ target, config, onDone }) {
  const [busy, setBusy] = useState(false);
  const [res, setRes] = useState(null);
  const send = async () => {
    setBusy(true); setRes(null);
    try {
      const r = await api('/api/v1/alerting/test', { method: 'POST', body: JSON.stringify({ ...target, ...(config ? { config } : {}) }) });
      setRes(r);
    } catch (e) { setRes({ ok: false, error: e.message }); }
    setBusy(false);
    if (onDone) onDone();
  };
  return html`<span><button class="small" disabled=${busy} onClick=${send}
      title="Sends a test message (VigilTest, severity info) through this integration only">${busy ? 'Sending…' : 'Send test'}</button>
    ${res && (res.ok
      ? html` <span class="muted" style="font-size: 12px">delivered (${res.ms} ms)</span>`
      : html`<div class="error mono" style="font-size: 12px; white-space: normal; margin-top: 4px">${res.error}</div>`)}</span>`;
}

// parseLabels reads "alertname=X, severity=critical agent=web-1".
function parseLabels(text) {
  const out = {};
  for (const part of text.split(/[,\s]+/).filter(Boolean)) {
    const i = part.indexOf('=');
    if (i <= 0) throw new Error(`"${part}" is not name=value`);
    out[part.slice(0, i)] = part.slice(i + 1).replace(/^"(.*)"$/, '$1');
  }
  if (!Object.keys(out).length) throw new Error('give labels, such as alertname=HostDown severity=critical');
  return out;
}

// RouteCheck: which contacts an alert with these labels would reach, with
// a test button for each of their integrations. Sends nothing by itself.
function RouteCheck({ config }) {
  const [text, setText] = useState('alertname=HostDown severity=critical');
  const [res, setRes] = useState(null);
  const [error, setError] = useState(null);
  const check = async e => {
    e && e.preventDefault();
    setError(null); setRes(null);
    try {
      const labels = parseLabels(text);
      setRes(await api('/api/v1/alerting/route', { method: 'POST', body: JSON.stringify({ labels, ...(config ? { config } : {}) }) }));
    } catch (err) { setError(err.message); }
  };
  return html`<div>
    <form class="row" onSubmit=${check} style="gap: 8px; flex-wrap: wrap">
      <input style="flex: 1; min-width: 220px" class="mono" value=${text} onInput=${e => setText(e.target.value)}
        aria-label="Labels of an alert" placeholder="alertname=HostDown severity=critical agent=web-1" />
      <button type="submit">Who would be told</button>
    </form>
    <${ErrorBox} error=${error} />
    ${res && (res.matches.length === 0
      ? html`<p class="muted">No contact: the routing sends this nowhere.</p>`
      : html`<div style="overflow-x: auto"><table style="margin-top: 8px"><thead><tr><th>Contact</th><th>Route</th><th>Grouped by</th><th>Waits</th><th>Through</th></tr></thead>
        <tbody>${res.matches.map(m => html`<tr>
          <td><strong>${m.receiver}</strong></td>
          <td class="mono" style="font-size: 12px; white-space: normal">${m.route === '{}' ? 'the top route' : m.route.split('/').filter(x => x !== '{}').map(x => x.replace(/^\{(.*)\}$/, '$1')).join(' → ')}
            ${m.time_intervals && m.time_intervals.length > 0 && html`<div class="muted">only in/outside: ${m.time_intervals.join(', ')}</div>`}</td>
          <td>${(m.group_by || []).map(l => html`<span class="chip">${l}</span>`)}</td>
          <td class="muted" style="font-size: 12px">first ${m.group_wait}, then ${m.group_interval}, again after ${m.repeat_interval}</td>
          <td>${m.integrations.length === 0 ? html`<span class="muted">nothing (no integration)</span>` : m.integrations.map(t => html`
            <div style="margin-bottom: 4px">${t.integration}${t.index > 0 ? html` <span class="muted">#${t.index + 1}</span>` : ''}
              <${TestButton} target=${t} config=${config} /></div>`)}</td>
        </tr>`)}</tbody></table></div>`)}
    ${res && res.silenced && html`<p class="muted">A silence in effect now covers these labels: such an alert would not be sent until it ends.</p>`}
    ${res && html`<p class="muted" style="font-size: 12px">Inhibit rules are not considered here: they depend on which other alerts fire.</p>`}
  </div>`;
}

// Deliveries: whether each contact's integrations got their messages
// through since the server started, with the last error.
function Deliveries() {
  const { data, error, reload } = useLoad(() => api('/api/v1/alerting/deliveries'), [], 30000);
  const when = t => (t ? html`<span title=${new Date(t).toLocaleString()}>${ago(t)}</span>` : html`<span class="muted">never</span>`);
  const state = d => (d.last_failure && (!d.last_ok || new Date(d.last_failure) > new Date(d.last_ok)) ? 'failing' : 'ok');
  return html`<div class="panel flush"><h2 style="padding: 14px 16px 0">Delivery</h2>
    <${ErrorBox} error=${error} />
    ${!data ? html`<div class="empty">Loading…</div>` : data.length === 0
      ? html`<div class="empty">No contact is in use yet.</div>`
      : html`<div style="overflow-x: auto"><table><thead><tr><th>Contact</th><th>Through</th><th>State</th><th style="text-align: right">Sent</th>
          <th style="text-align: right">Failed</th><th>Last sent</th><th>Last failure</th><th>Check</th><th>Proved</th><th>Test</th></tr></thead>
        <tbody>${data.map(d => html`<tr>
          <td><strong>${d.receiver}</strong></td>
          <td>${d.integration}${d.index > 0 ? html` <span class="muted">#${d.index + 1}</span>` : ''}</td>
          <td>${d.sent === 0 && d.failed === 0 ? html`<span class="muted">not used yet</span>`
            : html`<${Badge} kind=${state(d) === 'ok' ? 'ok' : 'bad'}>${state(d) === 'ok' ? 'working' : 'failing'}<//>`}</td>
          <td class="num">${fmtNum(d.sent)}</td><td class="num">${fmtNum(d.failed)}</td>
          <td>${when(d.last_ok)}</td>
          <td>${d.last_failure ? html`${when(d.last_failure)}<div class="muted mono" style="font-size: 12px; white-space: normal">${d.last_error}</div>` : html`<span class="muted">none</span>`}</td>
          <td><${CheckCell} c=${d.check} /></td>
          <td><${ProofCell} c=${d.check} /></td>
          <td><${TestButton} target=${{ receiver: d.receiver, integration: d.integration, index: d.index }} onDone=${reload} /></td>
        </tr>`)}</tbody></table></div>`}
    <p class="muted" style="padding: 0 16px">Counted since the server last started; a test counts too. A contact that keeps
      failing raises <code>NotificationsFailing</code>, sent to the contacts that work. <strong>Send test</strong>${' '}reaches
      only that integration, past routing and silences.</p>
    <p class="muted" style="padding: 0 16px"><strong>Check</strong>${' '}runs on a schedule and posts nothing (Telegram is asked whether
      the bot sees the chat, an address is reached); when it fails twice, <code>NotificationCheckFailing</code>${' '}fires.
      <strong>Proved</strong>${' '}is the last message the integration accepted: an alert, a test, or the scheduled check message,
      which goes out (silently on Telegram) only when nothing else got through for a while.</p></div>`;
}

// The scheduled check that posts nothing; "not checked" and "cannot be
// checked" are never shown as working.
function CheckCell({ c }) {
  if (!c) return html`<span class="muted">off</span>`;
  const label = { ok: 'reachable', failing: 'failing', cannot_check: 'no silent check', not_checked: 'not checked yet' }[c.state] || c.state;
  const kind = { ok: 'ok', failing: 'bad' }[c.state] || 'off';
  const title = [c.method, c.last_check && `checked ${ago(c.last_check)}`].filter(Boolean).join(', ');
  return html`<span title=${title}><${Badge} kind=${kind}>${label}<//></span>
    ${c.error && html`<div class="muted mono" style="font-size: 12px; white-space: normal">${c.error}</div>`}`;
}

function ProofCell({ c }) {
  if (!c) return html`<span class="muted">—</span>`;
  const next = c.next_send && new Date(c.next_send) > new Date()
    ? html`<div class="muted" style="font-size: 12px" title=${new Date(c.next_send).toLocaleString()}>next check message in ${until(c.next_send).replace(' left', '')}</div>` : '';
  return html`${c.last_proof ? html`<span title=${new Date(c.last_proof).toLocaleString()}>${ago(c.last_proof)}</span>` : html`<span class="muted">not yet</span>`}
    ${c.send_error ? html`<div class="mono" style="font-size: 12px; white-space: normal; color: var(--bad)">check message failed: ${c.send_error}</div>` : next}`;
}

function Contacts() {
  const { data: receivers, error, reload } = useLoad(() => api(AM + '/receivers'));
  const [editing, setEditing] = useState(false);
  const [version, setVersion] = useState(0); // bumped by a save, so the secrets list reads again
  return html`
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">Who is told about which alert. This is Alertmanager's configuration format.</span><span class="spacer"></span>
      <button class="primary" onClick=${() => setEditing(true)}>Edit contacts & routing</button>
    </div>
    <${ErrorBox} error=${error} />
    <div class="panel"><h2>Contacts in use</h2>
      ${(receivers || []).map(r => html`<span class="chip">${r.name}</span>`)}
      ${receivers && receivers.length === 1 && receivers[0].name === 'none' && html`
        <p class="muted" style="margin-bottom: 0">Only the placeholder contact exists, so no notifications are sent yet.</p>`}
    </div>
    <${Deliveries} />
    <${ContactSecrets} version=${version} onChanged=${reload} />
    <div class="panel"><h2>Who would be told</h2>
      <p class="muted" style="margin-top: 0">The labels of an alert, and the routing in use: which contacts it reaches, how it is grouped, and a test for each.</p>
      <${RouteCheck} /></div>
    ${editing && html`<${YamlEditor} title="Contacts & routing"
      help="Routes, receivers (email, Slack, webhook, PagerDuty, …), inhibit rules and time intervals. Passwords and webhook URLs written in here are stored on the server as written; to read one from the secret store instead, write the field with _secret added and the secret's path#field (bot_token_secret: alerts/telegram#bot_token), or use Move to the store under Secrets in contacts."
      load=${() => api('/api/v1/alerting/config')} save=${text => api('/api/v1/alerting/config', { method: 'PUT', body: text })}
      history="/api/v1/alerting/config/versions"
      tools=${text => html`<details style="margin-top: 10px"><summary class="muted" style="cursor: pointer">Try this text before saving: who would be told, and a test message</summary>
        <div style="margin-top: 8px"><${RouteCheck} config=${text} /></div></details>`}
      onClose=${saved => { setEditing(false); if (saved) { reload(); setVersion(v => v + 1); } }} />`}`;
}
