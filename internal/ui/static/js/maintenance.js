import { html, useState, api, useLoad, Badge, ErrorBox, Dialog, until } from './lib.js';

// Maintenance windows: planned work during which the alerts it covers are
// held back. A tab of the Alerts page; admins add, change and remove them.

const DAYS = [['mon', 'Mon'], ['tue', 'Tue'], ['wed', 'Wed'], ['thu', 'Thu'], ['fri', 'Fri'], ['sat', 'Sat'], ['sun', 'Sun']];
const when = iso => new Date(iso).toLocaleString([], { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
// toLocal turns an ISO time into the value a datetime-local input takes.
const toLocal = iso => { const d = new Date(iso); d.setMinutes(d.getMinutes() - d.getTimezoneOffset()); return d.toISOString().slice(0, 16); };

function schedule(m) {
  if (!m.weekly) return `${when(m.start)} – ${when(m.end)}`;
  const w = m.weekly;
  const days = DAYS.filter(([d]) => w.days.includes(d)).map(([, l]) => l).join(', ');
  return `Every ${days} at ${w.at} for ${w.duration} (${w.tz})`;
}

export function Maintenance({ admin }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/maintenance'), [], 30000);
  const [editing, setEditing] = useState(null);
  const remove = async m => {
    if (!confirm(`Delete the maintenance window “${m.name}”? If it is running, its alerts notify again at once.`)) return;
    try { await api(`/api/v1/maintenance/${m.name}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  return html`
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">Planned work: while a window runs, the alerts it covers are silenced and their contacts are told once.</span>
      <span class="spacer"></span>
      ${admin && html`<button class="primary" onClick=${() => setEditing({})}>New window</button>`}
    </div>
    <${ErrorBox} error=${error} />
    <div class="panel flush">${!data ? html`<div class="empty">Loading…</div>` : data.length === 0
      ? html`<div class="empty">No maintenance windows.</div>` : html`<table>
      <thead><tr><th>Window</th><th>State</th><th>When</th><th>Covers alerts where</th><th></th></tr></thead>
      <tbody>${data.map(m => html`<tr>
        <td><strong>${m.name}</strong><div class="muted" style="font-size: 12.5px">${m.title}</div></td>
        <td>${m.active ? html`<${Badge} kind="info">running<//> <span class="muted">${until(m.active_until)}</span>`
          : m.next ? html`<${Badge} kind="off">planned<//> <span class="muted">starts ${when(m.next)}</span>` : html`<${Badge} kind="off">ended<//>`}</td>
        <td>${schedule(m)}</td>
        <td>${m.matchers.map(x => html`<span class="chip">${x}</span>`)}</td>
        <td style="text-align: right; white-space: nowrap">${admin && html`
          <button class="small" onClick=${() => setEditing(m)}>Edit</button>
          <button class="small danger" onClick=${() => remove(m)}>Delete</button>`}</td>
      </tr>`)}</tbody></table>`}</div>
    ${editing && html`<${MaintenanceForm} window=${editing} onClose=${() => { setEditing(null); reload(); }} />`}`;
}

function MaintenanceForm({ window: m, onClose }) {
  const isNew = !m.name;
  const [weekly, setWeekly] = useState(!!m.weekly);
  const [error, setError] = useState(null);
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    const name = isNew ? f.get('name').trim() : m.name;
    const body = { title: f.get('title').trim(), matchers: f.get('matchers').split('\n').map(l => l.trim()).filter(Boolean) };
    if (weekly) {
      body.weekly = { days: f.getAll('days'), at: f.get('at'), duration: f.get('duration').trim(), tz: f.get('tz').trim() };
    } else {
      body.start = new Date(f.get('start')).toISOString();
      body.end = new Date(f.get('end')).toISOString();
    }
    try { await api(`/api/v1/maintenance/${encodeURIComponent(name)}`, { method: 'PUT', body }); onClose(); }
    catch (err) { setError(err.message); }
  };
  const w = m.weekly || { days: [], at: '03:00', duration: '1h', tz };
  return html`<${Dialog} title=${isNew ? 'New maintenance window' : `Change ${m.name}`} onClose=${onClose}><form onSubmit=${submit}>
    ${isNew && html`<div class="field"><label>Name (lowercase letters, digits, . _ -)</label>
      <input name="name" required pattern="[a-z0-9][a-z0-9_.\\-]{0,62}" placeholder="db-upgrade" /></div>`}
    <div class="field"><label>What the work is (shown in notifications and on the status page)</label>
      <input name="title" required defaultValue=${m.title || ''} placeholder="Database upgrade to 17" /></div>
    <div class="field"><label>Silence alerts whose labels match all of these (one per line)</label>
      <textarea name="matchers" rows="3" spellcheck="false" required placeholder="agent=db-1" defaultValue=${(m.matchers || []).join('\n')}></textarea></div>
    <div class="row" style="margin-bottom: 10px">
      <label style="margin: 0"><input type="radio" name="kind" checked=${!weekly} onChange=${() => setWeekly(false)} /> Once</label>
      <label style="margin: 0"><input type="radio" name="kind" checked=${weekly} onChange=${() => setWeekly(true)} /> Every week</label>
    </div>
    ${weekly ? html`
      <div class="field"><label>On</label><div class="row">${DAYS.map(([d, l]) => html`<label style="margin: 0">
        <input type="checkbox" name="days" value=${d} checked=${w.days.includes(d)} /> ${l}</label>`)}</div></div>
      <div class="row">
        <div class="field" style="flex: 1"><label>At</label><input type="time" name="at" required defaultValue=${w.at} /></div>
        <div class="field" style="flex: 1"><label>For</label><input name="duration" required defaultValue=${w.duration} placeholder="2h" /></div>
        <div class="field" style="flex: 2"><label>Time zone</label><input name="tz" required defaultValue=${w.tz} /></div>
      </div>` : html`
      <div class="row">
        <div class="field" style="flex: 1"><label>From</label><input type="datetime-local" name="start" required defaultValue=${m.start ? toLocal(m.start) : ''} /></div>
        <div class="field" style="flex: 1"><label>Until</label><input type="datetime-local" name="end" required defaultValue=${m.end ? toLocal(m.end) : ''} /></div>
      </div>`}
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">${isNew ? 'Create' : 'Save'}</button></div>
  </form><//>`;
}
