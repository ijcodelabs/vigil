import { html, useState, api, useLoad, Badge, ErrorBox, Dialog, ago, until } from './lib.js';

// Check-ins: jobs that call vigil when they finish. A tab of the Alerts
// page; everyone sees them, admins add, change and remove them.

const STATE = { new: ['off', 'waiting for the first call'], ok: ['ok', 'ok'], running: ['info', 'running'],
  late: ['bad', 'late'], failed: ['bad', 'failed'] };

// secs turns seconds into the shortest duration the server reads back: 86400 -> 24h.
export function secs(n) {
  if (n % 3600 === 0) return `${n / 3600}h`;
  if (n % 60 === 0) return `${n / 60}m`;
  return `${n}s`;
}

const took = s => s == null ? '' : s < 60 ? `${s.toFixed(1)} s` : s < 3600 ? `${(s / 60).toFixed(1)} min` : `${(s / 3600).toFixed(1)} h`;

export function Checkins({ admin }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/checkins'), [], 15000);
  const [editing, setEditing] = useState(null); // {} for a new one
  const [token, setToken] = useState(null);     // {name, token} to show once
  const [open, setOpen] = useState(null);

  const remove = async c => {
    if (!confirm(`Delete the check-in “${c.name}”? Its history goes with it, and the job's calls will be refused.`)) return;
    try { await api(`/api/v1/checkins/${c.name}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  const rotate = async c => {
    if (!confirm(`Make a new token for “${c.name}”? The old one stops working at once; the job must be given the new one.`)) return;
    try { setToken({ name: c.name, ...(await api(`/api/v1/checkins/${c.name}/token`, { method: 'POST' })) }); } catch (e) { alert(e.message); }
  };

  return html`
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">A job (a backup, a cron task) calls vigil when it finishes; vigil alerts when a call is late or says it failed.</span>
      <span class="spacer"></span>
      ${admin && html`<button class="primary" onClick=${() => setEditing({})}>New check-in</button>`}
    </div>
    <${ErrorBox} error=${error} />
    <div class="panel flush">${!data ? html`<div class="empty">Loading…</div>` : data.length === 0
      ? html`<div class="empty">No check-ins yet.${admin ? ' Add one for a job that should run on a schedule.' : ''}</div>` : html`<table>
      <thead><tr><th>Check-in</th><th>State</th><th>Last run</th><th>Took</th><th>Runs every</th><th>Late in</th><th></th></tr></thead>
      <tbody>${data.map(c => html`<tr>
        <td><button class="link" onClick=${() => setOpen(open === c.name ? null : c.name)}>${c.name}</button>
          ${c.description && html`<div class="muted" style="font-size: 12.5px">${c.description}</div>`}</td>
        <td><${Badge} kind=${STATE[c.state][0]}>${STATE[c.state][1]}<//>${c.last_exit_code != null && c.last_exit_code !== 0
          && html` <span class="muted">exit ${c.last_exit_code}</span>`}</td>
        <td title=${c.last_done ? new Date(c.last_done).toLocaleString() : ''}>${c.last_done ? ago(c.last_done) : '–'}</td>
        <td>${took(c.last_duration_seconds)}</td>
        <td>${secs(c.interval_seconds)}${c.grace_seconds ? html` <span class="muted">+ ${secs(c.grace_seconds)}</span>` : ''}</td>
        <td title=${new Date(c.due).toLocaleString()}>${c.state === 'late' ? 'now' : until(c.due)}</td>
        <td style="text-align: right; white-space: nowrap">${admin && html`
          <button class="small" onClick=${() => setEditing(c)}>Edit</button>
          <button class="small" onClick=${() => rotate(c)}>New token</button>
          <button class="small danger" onClick=${() => remove(c)}>Delete</button>`}</td>
      </tr>${open === c.name && html`<tr><td colspan="7"><${History} name=${c.name} /></td></tr>`}`)}</tbody></table>`}</div>
    ${editing && html`<${CheckinForm} checkin=${editing} onClose=${made => { setEditing(null); if (made?.token) setToken(made); reload(); }} />`}
    ${token && html`<${TokenDialog} name=${token.name} token=${token.token} onClose=${() => { setToken(null); reload(); }} />`}`;
}

function History({ name }) {
  const { data, error } = useLoad(() => api(`/api/v1/checkins/${name}`), [name]);
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return html`<div class="muted">Loading…</div>`;
  if (!data.pings?.length) return html`<div class="muted">No calls yet.</div>`;
  return html`<table>
    <thead><tr><th>When</th><th>Call</th><th>Took</th><th>Exit code</th><th>From</th></tr></thead>
    <tbody>${data.pings.map(p => html`<tr>
      <td title=${new Date(p.time).toLocaleString()}>${ago(p.time)}</td>
      <td>${p.result === 'fail' ? html`<${Badge} kind="bad">failed<//>` : p.result === 'start' ? 'started' : 'ok'}</td>
      <td>${took(p.duration_seconds)}</td><td>${p.exit_code ?? ''}</td><td class="mono">${p.from}</td>
    </tr>`)}</tbody></table>`;
}

function CheckinForm({ checkin, onClose }) {
  const isNew = !checkin.name;
  const [error, setError] = useState(null);
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    const name = isNew ? f.get('name').trim() : checkin.name;
    try {
      const out = await api(`/api/v1/checkins/${encodeURIComponent(name)}`, { method: 'PUT', body: {
        interval: f.get('interval').trim(), grace: f.get('grace').trim(), severity: f.get('severity'),
        description: f.get('description'),
      } });
      onClose(out.token ? { name, token: out.token } : null);
    } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title=${isNew ? 'New check-in' : `Change ${checkin.name}`} onClose=${() => onClose(null)}><form onSubmit=${submit}>
    ${isNew && html`<div class="field"><label>Name (lowercase letters, digits, . _ -)</label>
      <input name="name" required pattern="[a-z0-9][a-z0-9_.\\-]{0,62}" placeholder="nightly-backup" /></div>`}
    <div class="field"><label>What it is</label><input name="description" defaultValue=${checkin.description || ''} placeholder="Database backup to the NAS" /></div>
    <div class="row">
      <div class="field" style="flex: 1"><label>Runs every</label>
        <input name="interval" required defaultValue=${checkin.interval_seconds ? secs(checkin.interval_seconds) : '24h'} placeholder="24h" /></div>
      <div class="field" style="flex: 1"><label>May be late by</label>
        <input name="grace" defaultValue=${checkin.grace_seconds != null ? secs(checkin.grace_seconds) : '30m'} placeholder="30m" /></div>
      <div class="field" style="flex: 1"><label>Alert severity</label>
        <select name="severity" value=${checkin.severity || 'warning'}>${['info', 'warning', 'critical'].map(s => html`<option value=${s}>${s}</option>`)}</select></div>
    </div>
    <p class="muted" style="font-size: 12.5px">Durations like 15m, 6h, 24h. It counts as late when no run has finished for “runs every” plus “may be late by”.</p>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${() => onClose(null)}>Cancel</button><button class="primary">${isNew ? 'Create' : 'Save'}</button></div>
  </form><//>`;
}

function TokenDialog({ name, token, onClose }) {
  const url = `${location.origin}/api/v1/checkins/${name}/ping`;
  const auth = `-H "Authorization: Bearer ${token}"`;
  return html`<${Dialog} title=${`Token for ${name}`} wide onClose=${onClose}>
    <p>Give this token to the job. It is shown only now; if it is lost, make a new one.</p>
    <div class="secret">${token}</div>
    <p style="margin-top: 16px">At the end of the job (a non-zero exit code counts as failed):</p>
    <pre class="secret">curl -fsS -m 10 --retry 3 ${auth} "${url}?exit_code=$?"</pre>
    <p>Optionally at its start, so vigil knows how long it takes:</p>
    <pre class="secret">curl -fsS -m 10 ${auth} "${url}?result=start"</pre>
    <p class="muted" style="font-size: 12.5px">Keep the token out of shared scripts: read it from a file the job can read, for example <code>$(cat /etc/vigil/${name}.token)</code>.</p>
    <div class="actions"><button class="primary" onClick=${onClose}>Done</button></div>
  <//>`;
}
