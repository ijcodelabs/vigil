import { html, useState, api, useLoad, Dialog, ErrorBox, Badge, ago, until } from './lib.js';

// Scheduled reports (a dashboard or the SLA report by email) and share
// links (a read-only page of one dashboard for someone without an
// account). Admins only: the server refuses everyone else.

// The ranges a report or a link can cover, as the server allows them.
export const REPORT_RANGES = [[3600, 'Last hour'], [10800, 'Last 3 hours'], [21600, 'Last 6 hours'], [43200, 'Last 12 hours'],
  [86400, 'Last 24 hours'], [172800, 'Last 2 days'], [604800, 'Last 7 days'], [2592000, 'Last 30 days']];
const rangeName = s => (REPORT_RANGES.find(([v]) => v === s) || [0, `Last ${Math.round(s / 3600)} hours`])[1];
const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
const PERIODS = [['last_month', 'Last month'], ['this_month', 'This month so far'], ['last_quarter', 'Last quarter']];
const zone = () => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'; } catch { return 'UTC'; } };
const hh = h => String(h).padStart(2, '0') + ':00';

export function when(s) {
  const at = `${hh(s.hour)} ${s.zone}`;
  if (s.every === 'weekly') return `Every ${DAYS[s.weekday || 0]} at ${at}`;
  if (s.every === 'monthly') return `On the 1st of every month at ${at}`;
  return `Every day at ${at}`;
}
const what = s => s.kind === 'slo' ? `SLA report · ${(PERIODS.find(([v]) => v === s.period) || PERIODS[0])[1].toLowerCase()}`
  : `${rangeName(s.last)}${Object.entries(s.variables || {}).filter(([, v]) => v).map(([k, v]) => ` · ${k}: ${v}`).join('')}`;

// Schedules lists schedules (of one dashboard, or of the SLA report, or
// all of them) with Send now, Preview, Pause, Edit and Remove.
export function Schedules({ dashboard, kind, titles, onEdit, reloadKey }) {
  const q = dashboard ? '?dashboard=' + encodeURIComponent(dashboard) : '';
  const { data, error, reload } = useLoad(() => api('/api/v1/reports' + q), [reloadKey]);
  const [sent, setSent] = useState({});
  const [actionError, setActionError] = useState(null);
  const list = (data || []).filter(s => !kind || s.kind === kind);
  const send = async s => {
    setSent({ ...sent, [s.id]: { busy: true } });
    try { setSent({ ...sent, [s.id]: await api(`/api/v1/reports/${s.id}/send`, { method: 'POST' }) }); reload(); }
    catch (e) { setSent({ ...sent, [s.id]: { error: e.message } }); }
  };
  const act = fn => async () => { setActionError(null); try { await fn(); reload(); } catch (e) { setActionError(e.message); } };
  const remove = s => act(() => confirm('Stop sending this report?') && api('/api/v1/reports/' + s.id, { method: 'DELETE' }));
  const pause = s => act(() => api('/api/v1/reports/' + s.id, { method: 'PUT', body: { ...s, paused: !s.paused } }));
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return html`<div class="muted">Loading…</div>`;
  if (!list.length) return html`<div class="muted">No reports are sent yet.</div>`;
  return html`<${ErrorBox} error=${actionError} /><table><thead><tr><th>Report</th><th>When</th><th>To</th><th>Last sent</th><th></th></tr></thead>
    <tbody>${list.map(s => { const st = sent[s.id]; return html`<tr>
      <td>${s.kind === 'dashboard' && !dashboard ? html`<a href=${'#/dashboards/' + s.dashboard}>${(titles && titles[s.dashboard]) || s.dashboard}</a> · ` : ''}
        ${s.subject ? html`<strong>${s.subject}</strong> · ` : ''}<span class="muted">${what(s)}</span></td>
      <td>${when(s)}${s.paused ? html` <${Badge}>paused<//>` : s.next && html`<div class="muted" style="font-size: 12px">next ${new Date(s.next).toLocaleString()}</div>`}</td>
      <td style="font-size: 12.5px">${s.to.join(', ')}</td>
      <td>${s.last_sent ? ago(s.last_sent) : html`<span class="muted">never</span>`}
        ${s.last_error && html`<div class="error-text" style="font-size: 12px" title=${s.last_error}>failed: ${s.last_error.slice(0, 120)}</div>`}
        ${st && !st.busy && (st.ok ? html` <${Badge} kind="ok">sent<//>` : html`<div class="error-text" style="font-size: 12px">${st.error}</div>`)}</td>
      <td style="white-space: nowrap">
        <button class="small" disabled=${st?.busy} onClick=${() => send(s)} title="Send it to the recipients now; the schedule stays as it is">${st?.busy ? 'Sending…' : 'Send now'}</button>
        <a class="btn small" href=${`/api/v1/reports/${s.id}/preview`} target="_blank" rel="noopener" title="The mail as it would be sent now">Preview</a>
        <button class="small" onClick=${pause(s)}>${s.paused ? 'Resume' : 'Pause'}</button>
        ${onEdit && html`<button class="small" onClick=${() => onEdit(s)}>Edit</button>`}
        <button class="small danger" onClick=${remove(s)}>Remove</button></td></tr>`; })}</tbody></table>`;
}

// ScheduleForm makes or changes one schedule.
export function ScheduleForm({ schedule, dashboard, variables, onDone, onCancel }) {
  const [s, setS] = useState(() => schedule ? structuredClone(schedule) : {
    kind: dashboard ? 'dashboard' : 'slo', dashboard: dashboard?.id, last: 86400, period: 'last_month',
    variables: { ...(variables || {}) }, every: dashboard ? 'daily' : 'monthly', weekday: 1, hour: 8, zone: zone(), to: [], subject: '' });
  const [to, setTo] = useState((s.to || []).join(', '));
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const set = (k, v) => setS({ ...s, [k]: v });
  const vars = dashboard?.variables || [];
  const save = async e => {
    e.preventDefault(); setBusy(true); setError(null);
    const body = { ...s, to: to.split(/[,;\n]/).map(a => a.trim()).filter(Boolean), hour: +s.hour, weekday: +s.weekday, last: +s.last };
    try {
      if (s.id) await api('/api/v1/reports/' + s.id, { method: 'PUT', body });
      else await api('/api/v1/reports', { method: 'POST', body });
      onDone();
    } catch (err) { setError(err.message); setBusy(false); }
  };
  return html`<form onSubmit=${save} class="panel" style="margin-top: 10px">
    <h3 style="margin-top: 0">${s.id ? 'Change the report' : 'New report'}</h3>
    ${s.kind === 'dashboard' ? html`<div class="row" style="gap: 12px; align-items: flex-end">
        <div class="field"><label>Covers</label><select value=${s.last} onChange=${e => set('last', +e.target.value)}>
          ${REPORT_RANGES.map(([v, l]) => html`<option value=${v}>${l} before sending</option>`)}</select></div>
        ${vars.map(v => html`<div class="field"><label>${v.name}</label>
          <input placeholder="All" value=${(s.variables || {})[v.name] || ''} onInput=${e => set('variables', { ...(s.variables || {}), [v.name]: e.target.value })} style="width: 160px" /></div>`)}
      </div>`
      : html`<div class="field"><label>Report</label><select value=${s.period} onChange=${e => set('period', e.target.value)}>
          ${PERIODS.map(([v, l]) => html`<option value=${v}>SLA report: ${l.toLowerCase()}</option>`)}</select></div>`}
    <div class="row" style="gap: 12px; align-items: flex-end">
      <div class="field"><label>How often</label><select value=${s.every} onChange=${e => set('every', e.target.value)}>
        <option value="daily">Every day</option><option value="weekly">Every week</option><option value="monthly">Every month, on the 1st</option></select></div>
      ${s.every === 'weekly' && html`<div class="field"><label>On</label><select value=${s.weekday} onChange=${e => set('weekday', +e.target.value)}>
        ${DAYS.map((d, i) => html`<option value=${i}>${d}</option>`)}</select></div>`}
      <div class="field"><label>At</label><select value=${s.hour} onChange=${e => set('hour', +e.target.value)}>
        ${Array.from({ length: 24 }, (_, h) => html`<option value=${h}>${hh(h)}</option>`)}</select></div>
      <div class="field" style="flex: 1"><label>Time zone</label><input required value=${s.zone} onInput=${e => set('zone', e.target.value)} placeholder="Europe/Berlin" spellcheck="false" /></div>
    </div>
    <div class="field"><label>To <span class="muted">(up to 20 addresses, separated by commas; they need no vigil account)</span></label>
      <input required value=${to} onInput=${e => setTo(e.target.value)} placeholder="ops@example.com, lead@example.com" spellcheck="false" /></div>
    <div class="field"><label>Subject <span class="muted">(empty: the ${s.kind === 'slo' ? 'report' : 'dashboard'}'s title)</span></label>
      <input maxlength="200" value=${s.subject || ''} onInput=${e => set('subject', e.target.value)} /></div>
    <p class="muted" style="font-size: 12.5px; margin: 0 0 8px">${s.kind === 'dashboard'
      ? 'The mail lists each panel\'s numbers: for lines over time the series with the highest mean, with their last value, lowest, mean and highest, and their shape as a row of bars (mail programs show no charts). Maps stay in vigil.'
      : 'The mail has the numbers of the SLA report page: objective, achieved, budget used, bad events, worst day and incidents of each SLO.'}
      It links back to vigil for whoever has an account.</p>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onCancel}>Cancel</button><button class="primary" disabled=${busy}>${s.id ? 'Save' : 'Schedule'}</button></div>
  </form>`;
}

// ScheduleDialog is "Email this regularly…": the schedules of one
// dashboard (or of the SLA report) and a form for another.
export function ScheduleDialog({ dashboard, variables, onClose }) {
  const [editing, setEditing] = useState(null); // {} for a new one, or a schedule
  const [n, setN] = useState(0);
  return html`<${Dialog} title=${dashboard ? `Email “${dashboard.title}” regularly` : 'Email the SLA report regularly'} wide onClose=${onClose}>
    <${Schedules} dashboard=${dashboard?.id} kind=${dashboard ? 'dashboard' : 'slo'} reloadKey=${n} onEdit=${s => setEditing(s)} />
    ${editing ? html`<${ScheduleForm} key=${editing.id || 'new'} schedule=${editing.id ? editing : null} dashboard=${dashboard} variables=${variables}
        onCancel=${() => setEditing(null)} onDone=${() => { setEditing(null); setN(n + 1); }} />`
      : html`<div class="actions"><span class="muted" style="font-size: 12.5px">Mail goes through the relay on the <a href="#/email">Email</a> page.</span>
          <span class="spacer"></span><button onClick=${onClose}>Close</button><button class="primary" onClick=${() => setEditing({})}>New report…</button></div>`}
  <//>`;
}

// Shares lists share links (of one dashboard, or all) with Remove.
export function Shares({ dashboard, reloadKey }) {
  const q = dashboard ? '?dashboard=' + encodeURIComponent(dashboard) : '';
  const { data, error, reload } = useLoad(() => api('/api/v1/shares' + q), [reloadKey]);
  const remove = async sh => {
    if (!confirm('Remove this link? Whoever has it can no longer open the dashboard.')) return;
    try { await api('/api/v1/shares/' + sh.id, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return html`<div class="muted">Loading…</div>`;
  if (!data.length) return html`<div class="muted">No share links.</div>`;
  const range = sh => sh.from ? `${new Date(sh.from).toLocaleString()} – ${new Date(sh.to).toLocaleString()}` : rangeName(sh.last);
  return html`<table><thead><tr>${!dashboard && html`<th>Dashboard</th>`}<th>For</th><th>Shows</th><th>Made</th><th>Ends</th><th>Last opened</th><th></th></tr></thead>
    <tbody>${data.map(sh => html`<tr>
      ${!dashboard && html`<td><a href=${'#/dashboards/' + sh.dashboard}>${sh.title || sh.dashboard}</a></td>`}
      <td>${sh.note || html`<span class="muted">–</span>`}</td>
      <td style="font-size: 12.5px">${range(sh)}${Object.entries(sh.variables || {}).map(([k, v]) => ` · ${k}: ${v}`).join('')}</td>
      <td style="font-size: 12.5px">${ago(sh.created)} by ${sh.created_by}</td>
      <td>${sh.expired ? html`<${Badge} kind="off">expired<//>` : until(sh.expires)}</td>
      <td>${sh.last_used ? html`${ago(sh.last_used)} <span class="muted">(${sh.uses} views)</span>` : html`<span class="muted">never</span>`}</td>
      <td><button class="small danger" onClick=${() => remove(sh)}>Remove</button></td></tr>`)}</tbody></table>`;
}

// ShareDialog is "Share link…": the dashboard's links, and a new one with
// the range and variable values shown now.
export function ShareDialog({ dashboard, range, values, onClose }) {
  const [n, setN] = useState(0);
  const fits = range.last && REPORT_RANGES.some(([v]) => v === range.last);
  const [kind, setKind] = useState(fits || !range.from ? 'last' : 'fixed');
  const [last, setLast] = useState(fits ? range.last : 86400);
  const [days, setDays] = useState(7);
  const [note, setNote] = useState('');
  const [made, setMade] = useState(null);
  const [error, setError] = useState(null);
  const [copied, setCopied] = useState(false);
  const vars = Object.fromEntries((dashboard.variables || []).map(v => [v.name, values[v.name] || '']));
  const create = async e => {
    e.preventDefault(); setError(null);
    const body = { dashboard: dashboard.id, note, variables: vars, expires_days: +days };
    if (kind === 'last') body.last = +last;
    else { body.from = new Date(range.from * 1000).toISOString(); body.to = new Date(range.to * 1000).toISOString(); }
    try {
      const r = await api('/api/v1/shares', { method: 'POST', body });
      setMade(r.url || location.origin + r.path); setN(n + 1);
    } catch (err) { setError(err.message); }
  };
  const copy = async () => { try { await navigator.clipboard.writeText(made); setCopied(true); } catch { setCopied(false); } };
  return html`<${Dialog} title=${`Share “${dashboard.title}”`} wide onClose=${onClose}>
    <p class="muted" style="margin-top: 0; font-size: 12.5px">Anyone with the link sees this dashboard, read-only, without an account: the panels' numbers,
      charts and log lines (maps are left out), for the range and variable values chosen here. They cannot change the queries, the values or the range,
      or reach anything else in vigil. <a href="/docs/dashboards#what-a-share-link-exposes" target="_blank" rel="noopener">What a link exposes</a></p>
    ${made ? html`<div class="notice"><strong>The link</strong> (shown once; vigil keeps only a fingerprint of it):
        <div class="row" style="margin-top: 6px"><input readonly value=${made} onFocus=${e => e.target.select()} style="flex: 1; font-family: monospace; font-size: 12px" />
          <button onClick=${copy}>${copied ? 'Copied' : 'Copy'}</button></div></div>`
    : html`<form onSubmit=${create}>
      <div class="row" style="gap: 12px; align-items: flex-end">
        <div class="field"><label>Shows</label><select value=${kind === 'fixed' ? 'fixed' : last} onChange=${e => { if (e.target.value === 'fixed') setKind('fixed'); else { setKind('last'); setLast(+e.target.value); } }}>
          ${REPORT_RANGES.map(([v, l]) => html`<option value=${v}>${l}, up to each visit</option>`)}
          ${range.from && html`<option value="fixed">The range shown now: ${new Date(range.from * 1000).toLocaleString()} – ${new Date(range.to * 1000).toLocaleString()}</option>`}</select></div>
        <div class="field"><label>Works for</label><select value=${days} onChange=${e => setDays(+e.target.value)}>
          <option value="1">1 day</option><option value="7">7 days</option><option value="30">30 days</option><option value="90">90 days</option></select></div>
        <div class="field" style="flex: 1"><label>For <span class="muted">(a note for the list)</span></label>
          <input maxlength="200" value=${note} onInput=${e => setNote(e.target.value)} placeholder="the shop team" /></div>
      </div>
      ${Object.keys(vars).length > 0 && html`<p style="font-size: 12.5px; margin: 0 0 8px">Variables, fixed in the link:
        ${Object.entries(vars).map(([k, v]) => html` <code>${k}: ${v || 'All'}</code>`)}. Choose others on the dashboard first to share those.</p>`}
      <${ErrorBox} error=${error} />
      <div class="actions"><button type="button" onClick=${onClose}>Close</button><button class="primary">Make a link</button></div>
    </form>`}
    <h3>Links to this dashboard</h3>
    <${Shares} dashboard=${dashboard.id} reloadKey=${n} />
    ${made && html`<div class="actions"><button onClick=${() => { setMade(null); setCopied(false); }}>Another link…</button><button class="primary" onClick=${onClose}>Done</button></div>`}
  <//>`;
}

// ReportsAndLinks is the Email page's list of every schedule and link.
export function ReportsAndLinks() {
  const { data: dashes } = useLoad(() => api('/api/v1/dashboards'));
  const titles = Object.fromEntries((dashes || []).map(d => [d.id, d.title]));
  return html`
    <h2 style="margin-top: 24px">Scheduled reports</h2>
    <div class="panel"><${Schedules} titles=${titles} />
      <p class="muted" style="font-size: 12.5px; margin-bottom: 0">Make one from a dashboard (Email…) or from the SLA report page (Email regularly…).</p></div>
    <h2 style="margin-top: 24px">Share links</h2>
    <div class="panel"><${Shares} />
      <p class="muted" style="font-size: 12.5px; margin-bottom: 0">Make one from a dashboard (Share…). A link opens that one dashboard read-only, without an account, until it ends or is removed.</p></div>`;
}
