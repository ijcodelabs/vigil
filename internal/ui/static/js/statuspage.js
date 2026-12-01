import { html, useState, api, useLoad, Badge, ErrorBox, Dialog, YamlEditor, ago } from './lib.js';

// The status page's settings and notices, a tab of the Alerts page. The
// page itself is /status (plain HTML, public only if the config says so).

const KIND = { operational: 'ok', maintenance: 'info', degraded: 'warn', outage: 'bad' };
const STATES = ['investigating', 'identified', 'monitoring', 'resolved', 'scheduled'];

export function StatusPage({ admin }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/status'), [], 30000);
  const [editing, setEditing] = useState(false);
  const [notice, setNotice] = useState(null); // {} new, or a notice to update

  const remove = async n => {
    if (!confirm(`Delete the notice “${n.title}”? It disappears from the status page.`)) return;
    try { await api(`/api/v1/status/notices/${n.id}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  return html`
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">What the people who use your services see: <a href="/status" target="_blank" rel="noopener">/status</a>.</span>
      <span class="spacer"></span>
      ${admin && html`<button onClick=${() => setEditing(true)}>Edit components</button>
        <button class="primary" onClick=${() => setNotice({})}>New notice</button>`}
    </div>
    <${ErrorBox} error=${error} />
    ${data && html`
      <h2 class="section">Components</h2>
      <div class="panel flush">${(data.components || []).length === 0
        ? html`<div class="empty">No components yet.${admin ? ' “Edit components” says which alerts belong to each.' : ''}</div>` : html`<table>
        <thead><tr><th>Component</th><th>Now</th></tr></thead>
        <tbody>${(data.components || []).map(c => html`<tr><td>${c.group && html`<span class="muted">${c.group} · </span>`}${c.title}${c.internal && html` <span class="chip">internal</span>`}${c.description && html`<div class="muted" style="font-size: 12.5px">${c.description}</div>`}</td>
          <td><${Badge} kind=${KIND[c.state]}>${c.state}<//></td></tr>`)}</tbody></table>`}</div>
      <h2 class="section" style="margin-top: 22px">Notices</h2>
      <div class="panel flush">${(data.notices || []).length === 0 ? html`<div class="empty">No notices in the last 7 days.</div>` : html`<table>
        <thead><tr><th>Notice</th><th>State</th><th>Last update</th><th></th></tr></thead>
        <tbody>${(data.notices || []).map(n => { const last = n.updates[n.updates.length - 1]; return html`<tr>
          <td><strong>${n.title}</strong><div class="muted" style="font-size: 12.5px">${last.message}</div></td>
          <td><${Badge} kind=${n.resolved ? 'ok' : 'warn'}>${last.state}<//></td>
          <td>${ago(last.time)}</td>
          <td style="text-align: right; white-space: nowrap">${admin && html`
            <button class="small" onClick=${() => setNotice(n)}>Update</button>
            <button class="small danger" onClick=${() => remove(n)}>Delete</button>`}</td></tr>`; })}</tbody></table>`}</div>`}
    ${editing && html`<${YamlEditor} title="Status page"
      help="Components and which alerts belong to each (matchers, never shown on the page). public: true lets anyone with the link see /status."
      load=${() => api('/api/v1/status/config')}
      save=${text => api('/api/v1/status/config', { method: 'PUT', body: text })}
      onClose=${() => { setEditing(false); reload(); }} />`}
    ${notice && html`<${NoticeForm} notice=${notice} components=${data?.components || []} onClose=${() => { setNotice(null); reload(); }} />`}`;
}

function NoticeForm({ notice, components, onClose }) {
  const isNew = !notice.id;
  const [error, setError] = useState(null);
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    try {
      if (isNew) {
        await api('/api/v1/status/notices', { method: 'POST', body: { title: f.get('title').trim(), impact: f.get('impact'),
          state: f.get('state'), message: f.get('message').trim(), components: f.getAll('components') } });
      } else {
        await api(`/api/v1/status/notices/${notice.id}/updates`, { method: 'POST', body: { state: f.get('state'), message: f.get('message').trim() } });
      }
      onClose();
    } catch (err) { setError(err.message); }
  };
  const states = isNew ? STATES.filter(s => s !== 'resolved') : STATES;
  return html`<${Dialog} title=${isNew ? 'New notice' : `Update: ${notice.title}`} onClose=${onClose}><form onSubmit=${submit}>
    ${isNew && html`
      <div class="field"><label>Title (public)</label><input name="title" required placeholder="Slow payments" /></div>
      <div class="field"><label>Impact</label><select name="impact"><option value="none">none</option>
        <option value="minor" selected>minor</option><option value="major">major</option></select></div>
      ${components.length > 0 && html`<div class="field"><label>Affects</label><div class="row">${components.map(c => html`
        <label style="margin: 0"><input type="checkbox" name="components" value=${c.name} /> ${c.title}</label>`)}</div></div>`}`}
    <div class="field"><label>State</label><select name="state">${states.map(s => html`<option value=${s}>${s}</option>`)}</select></div>
    <div class="field"><label>Message (public)</label><textarea name="message" rows="4" required placeholder="What people see, in plain words"></textarea></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">${isNew ? 'Publish' : 'Add update'}</button></div>
  </form><//>`;
}
