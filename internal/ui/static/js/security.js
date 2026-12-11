import { html, useState, api, useLoad, Badge, ErrorBox, ago } from './lib.js';
// A cycle (Home shows these pieces, the entity page Home's incident
// dialog); fine, since neither uses the other before the page draws.
import { History } from './home.js';

// Entities and verdicts on security incidents. An entity (an address, a
// user, a host, a file) has its own page with everything vigil knows about
// it; incidents that share one are shown together; a closed security
// incident asks whether it was real, and the verdicts give each rule a
// false-alarm rate.

const TYPE = { ip: 'address', user: 'user', host: 'host', email: 'email', url: 'URL', file: 'file', hash: 'hash' };
const VERDICT = { real: ['bad', 'real'], false_alarm: ['warn', 'false alarm'], benign: ['info', 'benign, expected'] };
const SEVERITY = { critical: 'bad', error: 'bad', warning: 'warn', info: 'info' };

// Log fields vigil writes that hold an entity (internal/entities LogFields);
// a detection's path is a file.
const FIELDS = { ssh_from: 'ip', ssh_user: 'user', client: 'ip', addr: 'ip', user_email: 'email' };
const IP = /^([0-9]{1,3}(\.[0-9]{1,3}){3}|[0-9a-fA-F:]*:[0-9a-fA-F:.]+)$/;

export const entityHref = (type, value) => `#/entity/${type}/${encodeURIComponent(value)}`;

// entityOfField says which entity a log line's field holds, or null.
export function entityOfField(row, key) {
  const v = String(row[key] ?? '');
  if (key === 'path' && row.source === 'security' && v.startsWith('/')) return 'file';
  const t = FIELDS[key];
  if (!t || !v || v === '-') return null;
  if (t === 'ip' && (!IP.test(v) || /^(127\.|::1$|0\.0\.0\.0$)/.test(v))) return null;
  return t;
}

export function EntityChip({ e }) {
  return html`<a class="chip" href=${entityHref(e.type, e.value)} title=${`Everything vigil knows about this ${TYPE[e.type] || e.type}`}>
    ${TYPE[e.type] || e.type} ${e.value}</a>`;
}

// Related lists what an incident is about and the incidents that share it.
export function Related({ entities = [], related = [], onOpen }) {
  if (!entities.length) return null;
  return html`<div style="margin: 10px 0">
    <div class="muted" style="margin-bottom: 4px">About: ${entities.map(e => html`<${EntityChip} e=${e} />`)}</div>
    ${related.length > 0 && html`<h3 style="margin: 12px 0 6px">Related by entity</h3>
      <div class="panel flush"><table><tbody>${related.map(r => html`<tr>
        <td style="width: 1%; white-space: nowrap"><${Badge} kind=${r.incident.state === 'resolved' ? 'ok' : SEVERITY[r.incident.severity] || 'off'}>${r.incident.state}<//></td>
        <td>${onOpen ? html`<a href="#" onClick=${e => { e.preventDefault(); onOpen(r.incident.id); }}>${r.incident.title}</a>` : r.incident.title}
          <div class="muted">${r.incident.resource} · ${ago(r.incident.first_seen)}</div></td>
        <td style="text-align: right">${r.shared.map(e => html`<${EntityChip} e=${e} />`)}</td></tr>`)}</tbody></table></div>`}
  </div>`;
}

// VerdictPanel asks for a verdict on a security incident: insistently once
// it is closed, quietly while it is open.
export function VerdictPanel({ inc, admin, onChange }) {
  const [note, setNote] = useState('');
  const [error, setError] = useState(null);
  if (!inc.security) return null;
  const give = async verdict => {
    setError(null);
    try { await api(`/api/v1/incidents/${inc.id}/verdict`, { method: 'POST', body: { verdict, note: note.trim() } }); setNote(''); onChange(); }
    catch (e) { setError(e.message); }
  };
  const closed = inc.state === 'resolved';
  const [kind, word] = VERDICT[inc.verdict] || [];
  return html`<div class="panel" style=${`margin: 10px 0${closed && !inc.verdict ? '; border-color: var(--warn)' : ''}`}>
    <div class="row" style="gap: 8px; align-items: baseline">
      <strong>Verdict</strong>
      ${inc.verdict ? html`<${Badge} kind=${kind}>${word}<//><span class="muted">by ${inc.verdict_by}, ${ago(inc.verdict_at)}${inc.verdict_note ? ': ' + inc.verdict_note : ''}</span>`
        : html`<span class="muted">${closed ? 'This security incident is closed. Was it real?' : 'Give one now or when it is closed.'}${' '}
          Verdicts count towards the rule's false-alarm rate.</span>`}
    </div>
    ${admin && html`<div class="row" style="margin-top: 8px">
      <input style="flex: 1" value=${note} maxlength="1000" onInput=${e => setNote(e.target.value)} placeholder="Why (optional): what it was, who did it" />
      <button onClick=${() => give('real')}>Real</button>
      <button onClick=${() => give('false_alarm')}>False alarm</button>
      <button onClick=${() => give('benign')} title="It happened and was expected: planned work, a known job">Benign, expected</button>
    </div>`}
    <${ErrorBox} error=${error} />
  </div>`;
}

const pct = v => Math.round(v * 100) + '%';
const COLS = [
  ['rule', 'Rule', r => r.rule],
  ['false_alarm_rate', 'False alarms', r => r.false_alarm_rate],
  ['not_real_rate', 'Not real', r => r.not_real_rate],
  ['judged', 'Judged', r => r.judged],
  ['unjudged', 'No verdict', r => r.unjudged],
  ['last', 'Last verdict', r => r.last || ''],
];

// useVerdictRates loads each rule's verdicts over the last days.
export const useVerdictRates = days => useLoad(() => api('/api/v1/rules/verdicts?days=' + days), [days], 60000);

// VerdictRates is the table of rules by their false-alarm rate, sortable
// by any column, over 30 or 90 days.
export function VerdictRates({ title = 'Verdicts on security rules', empty }) {
  const [days, setDays] = useState(30);
  const [sort, setSort] = useState(['false_alarm_rate', -1]);
  const { data, error } = useVerdictRates(days);
  const rows = data ? [...data.rules] : [];
  const col = COLS.find(c => c[0] === sort[0]);
  rows.sort((a, b) => { const x = col[2](a), y = col[2](b); return (x < y ? -1 : x > y ? 1 : 0) * sort[1]; });
  if (data && rows.length === 0 && !empty) return null;
  const head = ([key, label]) => html`<th class="click" style=${key === 'rule' ? '' : 'text-align: right'}
    onClick=${() => setSort([key, sort[0] === key ? -sort[1] : key === 'rule' ? 1 : -1])}>${label}${sort[0] === key ? (sort[1] < 0 ? ' ↓' : ' ↑') : ''}</th>`;
  return html`<div class="panel flush" style="margin-bottom: 14px">
    <div class="row" style="padding: 10px 14px; border-bottom: 1px solid var(--border)"><strong>${title}</strong>
      <span class="muted">· the share of closed incidents people called a false alarm</span><span class="spacer"></span>
      <select aria-label="Period" value=${days} onChange=${e => setDays(Number(e.target.value))}>
        <option value="30">last 30 days</option><option value="90">last 90 days</option></select></div>
    <${ErrorBox} error=${error} />
    ${!data ? html`<div class="empty">Loading…</div>` : rows.length === 0 ? html`<div class="empty">${empty}</div>` : html`<table>
      <thead><tr>${COLS.map(head)}</tr></thead>
      <tbody>${rows.map(r => html`<tr>
        <td><strong>${r.rule}</strong> <span class="muted">${r.source === 'detection' ? 'runtime' : ''}</span></td>
        <td class="num"><${Badge} kind=${r.judged === 0 ? 'off' : r.false_alarm_rate >= 0.5 ? 'bad' : r.false_alarm_rate > 0 ? 'warn' : 'ok'}>${r.judged ? pct(r.false_alarm_rate) : '–'}<//>
          <span class="muted"> ${r.false_alarm} of ${r.judged}</span></td>
        <td class="num">${r.judged ? pct(r.not_real_rate) : '–'}</td>
        <td class="num">${r.judged}<span class="muted" title="real / false alarm / benign"> (${r.real}/${r.false_alarm}/${r.benign})</span></td>
        <td class="num">${r.unjudged || ''}</td>
        <td class="num muted">${r.last ? ago(r.last) : ''}</td></tr>`)}</tbody></table>`}
  </div>`;
}

// Entity is the page of one entity: #/entity/<type>/<value>.
export function Entity({ route, admin }) {
  const type = route.parts[1] || '', value = decodeURIComponent(route.parts[2] || '');
  const [days, setDays] = useState(7);
  const [open, setOpen] = useState(null);
  const { data, error } = useLoad(() => api(`/api/v1/entities/${encodeURIComponent(type)}?` + new URLSearchParams({ value, days })), [type, value, days]);
  const explore = (q, d) => `#/explore/logs?q=${encodeURIComponent(q)}&last=${d * 86400}`;
  const show = setOpen;
  const { data: ai } = useLoad(() => api('/api/v1/ai').catch(() => null), []);
  const counts = data ? data.sources.reduce((acc, s) => ({ ...acc, ...s.counts }), {}) : {};
  const lines = data ? data.sources.reduce((n, s) => n + (s.counts.lines || 0), 0) : 0;
  const has = name => data.sources.some(s => s.name === name && !s.error);
  return html`
    <div class="head"><h1><span class="muted">${TYPE[type] || type}</span> ${value}</h1><span class="spacer"></span>
      <select aria-label="Period" value=${days} onChange=${e => setDays(Number(e.target.value))}>
        ${[1, 7, 30].map(d => html`<option value=${d}>last ${d === 1 ? 'day' : d + ' days'}</option>`)}</select>
      <a class="btn" href="/docs/security#entities" target="_blank" rel="noopener">Help</a></div>
    <${ErrorBox} error=${error} />
    ${!data ? !error && html`<div class="empty">Loading…</div>` : html`
      <div class="row" style="gap: 24px; flex-wrap: wrap; margin-bottom: 14px">
        <div><strong style="font-size: 20px">${data.incidents.length}</strong> <span class="muted">incidents (30 days)</span></div>
        <div><strong style="font-size: 20px">${lines}</strong> <span class="muted">log lines</span></div>
        ${has('ssh') && html`<div><strong style="font-size: 20px">${counts.ssh_failed || 0}</strong> <span class="muted">failed SSH</span></div>
          <div><strong style="font-size: 20px">${counts.ssh_accepted || 0}</strong> <span class="muted">SSH logins</span></div>`}
        ${has('proxy') && html`<div><strong style="font-size: 20px">${counts.proxy_blocked || 0}</strong> <span class="muted">refused by the proxy (401/403/429)</span></div>`}
        ${has('security') && html`<div><strong style="font-size: 20px">${data.sources.find(s => s.name === 'security').counts.lines || 0}</strong> <span class="muted">runtime detections</span></div>`}
        <span class="spacer"></span>
        ${data.first_seen && html`<div class="muted">first seen ${new Date(data.first_seen).toLocaleString()}<br />last seen ${new Date(data.last_seen).toLocaleString()}</div>`}
      </div>
      <h3 style="margin: 0 0 6px">Incidents</h3>
      <div class="panel flush" style="margin-bottom: 14px">${data.incidents.length === 0 ? html`<div class="empty">No incident about it in the last 30 days.</div>`
        : html`<table><tbody>${data.incidents.map(i => html`<tr>
          <td style="width: 1%; white-space: nowrap"><${Badge} kind=${i.state === 'resolved' ? 'ok' : SEVERITY[i.severity] || 'off'}>${i.state}<//></td>
          <td><a href="#" onClick=${e => { e.preventDefault(); show(i.id); }}>${i.title}</a><div class="muted">${i.resource}</div></td>
          <td>${i.verdict && html`<${Badge} kind=${VERDICT[i.verdict][0]}>${VERDICT[i.verdict][1]}<//>`}</td>
          <td class="muted" style="text-align: right; white-space: nowrap" title=${new Date(i.first_seen).toLocaleString()}>${ago(i.first_seen)}</td></tr>`)}</tbody></table>`}</div>
      ${data.sources.map(s => html`<div class="row" style="margin: 0 0 6px"><h3 style="margin: 0">${s.title}</h3>
          <span class="muted">${s.counts.lines || 0} line${s.counts.lines === 1 ? '' : 's'}</span><span class="spacer"></span>
          <a href=${explore(s.query, days)}>Open in Explore</a></div>
        <div class="panel flush" style="margin-bottom: 14px">
          ${s.error ? html`<div class="error">${s.error}</div>` : s.lines.length === 0 ? html`<div class="empty">Nothing in the last ${days === 1 ? 'day' : days + ' days'}.</div>`
          : html`<table class="fixed"><tbody>${[...s.lines].reverse().map(l => html`<tr>
            <td class="mono" style="width: 160px; white-space: nowrap">${new Date(l._time).toLocaleString()}</td>
            <td style="width: 120px">${l.agent}</td>
            <td class="mono" style="overflow-wrap: anywhere">${l._msg}${l.rule && html` <span class="muted">(${l.rule})</span>`}</td></tr>`)}</tbody></table>`}
        </div>`)}`}
    ${open && html`<${History} key=${open} id=${open} admin=${admin} ai=${ai} onOpen=${setOpen} onClose=${() => setOpen(null)} />`}`;
}

// VerdictsNeeded lists closed security incidents without a verdict (Home).
export function VerdictsNeeded({ list, onOpen }) {
  if (!list || list.length === 0) return null;
  return html`<div class="panel" style="margin-bottom: 14px">
    <div class="row" style="margin-bottom: 8px"><h3 style="margin: 0">Closed security incidents waiting for a verdict</h3><span class="spacer"></span>
      <a href="#/captures">False-alarm rates</a></div>
    <p class="muted" style="margin-top: 0">Was it real? The verdicts tell which rules raise false alarms.</p>
    ${list.map(i => html`<div class="row" style="gap: 8px; margin-bottom: 4px">
      <${Badge} kind=${SEVERITY[i.severity] || 'off'}>${i.severity || 'security'}<//>
      <a href="#" onClick=${e => { e.preventDefault(); onOpen(i.id); }}>${i.title}</a>
      <span class="spacer"></span><span class="muted">closed ${ago(i.resolved_at)}</span></div>`)}
  </div>`;
}
