import { html, useState, api, useLoad, Badge, ErrorBox, Dialog } from './lib.js';

// Secrets in contacts: every secret field of the alerting configuration
// (bot tokens, webhook URLs, passwords), whether it is written in the text
// or named in the secret store, and a way to move it there. A value is
// never shown: the server only says whether the store has it, its version
// and its last four characters.

export function ContactSecrets({ version, onChanged }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/alerting/secrets'), [version]);
  const [editing, setEditing] = useState(null);
  const fields = data?.fields || [];
  const written = fields.filter(f => !f.ref).length;
  return html`<div class="panel flush"><h2 style="padding: 14px 16px 0">Secrets in contacts</h2>
    <${ErrorBox} error=${error || data?.error} />
    ${!data ? html`<div class="empty">Loading…</div>` : fields.length === 0
      ? html`<div class="empty">No contact has a token, password or secret URL.</div>`
      : html`<div style="overflow-x: auto"><table><thead><tr><th>Contact</th><th>Through</th><th>Field</th><th>Kept in</th><th>State</th><th></th></tr></thead>
        <tbody>${fields.map(f => html`<tr>
          <td><strong>${f.receiver || html`<span class="muted">all (global)</span>`}</strong></td>
          <td>${f.integration}${f.index > 0 ? html` <span class="muted">#${f.index + 1}</span>` : ''}</td>
          <td class="mono" style="font-size: 12px">${f.field}</td>
          <td>${f.ref ? html`secret store <code>${data.mount || '?'}/${f.ref.path}</code> field <code>${f.ref.field}</code>`
            : html`<span class="muted">the configuration (line ${f.line})</span>`}</td>
          <td><${State} f=${f} /></td>
          <td style="white-space: nowrap">${f.ref
            ? html`<button class="small" onClick=${() => setEditing(f)}>Change…</button>`
            : html`<button class="small" onClick=${() => setEditing(f)} title="Writes the value into the secret store and leaves only its name in the configuration">Move to the store…</button>`}</td>
        </tr>`)}</tbody></table></div>`}
    <p class="muted" style="padding: 0 16px">A field written as <code>bot_token_secret: alerts/telegram#bot_token</code>${' '}(any secret field
      with <code>_secret</code> added, then <code>path#field</code>) is read from the secret store: only that name is saved, the value is kept
      in memory and read again every minute. ${written > 0 && html`<strong>${written}</strong> value(s) are written in the configuration and
      in its saved versions; <strong>Move to the store</strong>${' '}takes them out of both.`}</p>
    ${editing && html`<${SecretDialog} f=${editing} data=${data} onClose=${() => setEditing(null)}
      onSaved=${() => { setEditing(null); reload(); onChanged && onChanged(); }} />`}
  </div>`;
}

function State({ f }) {
  if (!f.ref) return html`<span class="muted">as written</span>`;
  if (f.left_out) {
    return html`<${Badge} kind="bad">not in use<//><div class="muted" style="font-size: 12px; white-space: normal">
      not read since vigil started: this integration waits for the store${f.read_error ? html` (${f.read_error})` : ''}</div>`;
  }
  const st = f.status;
  return html`${!st ? html`<span class="muted">no store set up</span>` : st.found
      ? html`<${Badge} kind="ok">found<//> <span class="muted">${st.version ? `version ${st.version}` : ''}${st.hint ? ` · ${st.hint}` : ''}</span>`
      : html`<${Badge} kind="bad">cannot be read<//><div class="muted mono" style="font-size: 12px; white-space: normal">${st.error}</div>`}
    ${f.read_error && st?.found !== false && html`<div class="muted" style="font-size: 12px; white-space: normal">the last reload could not read it; the value read before is in use</div>`}`;
}

function SecretDialog({ f, data, onClose, onSaved }) {
  const [action, setAction] = useState(f.ref ? 'write' : 'move');
  const [value, setValue] = useState('');
  const [path, setPath] = useState(f.suggested.path);
  const [field, setField] = useState(f.suggested.field);
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const save = async e => {
    e.preventDefault(); setBusy(true); setError(null);
    try {
      await api('/api/v1/alerting/secrets', { method: 'PUT', body: { location: f.location, action, value, ref: { path, field }, digest: data.digest, password } });
      onSaved();
    } catch (err) { setError(err.message); setBusy(false); }
  };
  const opt = (v, label) => html`<label style="display: block; margin: 2px 0"><input type="radio" checked=${action === v} onChange=${() => setAction(v)} /> ${label}</label>`;
  const who = f.receiver ? html`<strong>${f.receiver}</strong> · ${f.integration}${f.index > 0 ? ` #${f.index + 1}` : ''}` : html`the global section`;
  return html`<${Dialog} title="A contact's secret" wide onClose=${onClose}><form onSubmit=${save}>
    <p style="margin-top: 0">${who} · <code>${f.field}</code>${f.ref ? html` · now <code>${f.ref.path}#${f.ref.field}</code>` : ''}</p>
    ${!data.store ? html`<p>No secret store is set up: <a href="#secrets">Secrets</a> first.</p>` : html`
    <div class="field">
      ${!f.ref && opt('move', 'Move the value written in the configuration into the secret store')}
      ${opt('write', 'Type a new value: vigil writes it into the secret store')}
      ${opt('choose', 'It is already in the secret store: choose it')}
    </div>
    ${action === 'write' && html`<div class="field"><label>Value</label>
      <input type="password" autocomplete="new-password" required value=${value} onInput=${e => setValue(e.target.value)} spellcheck="false" /></div>`}
    <div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 2"><label>Secret <span class="muted">(path under <code>${data.mount}</code>)</span></label><input required value=${path} onInput=${e => setPath(e.target.value)} spellcheck="false" /></div>
      <div class="field" style="flex: 1"><label>Field</label><input required value=${field} onInput=${e => setField(e.target.value)} spellcheck="false" /></div></div>
    <p class="muted" style="font-size: 12px">${action === 'choose' ? 'The secret must be there and readable, or nothing is saved.'
      : 'Written to the store (other fields of that secret are kept); the login vigil uses for the store needs write access there.'}
      ${!f.ref ? ' The configuration then names the secret instead of holding the value, and the value is taken out of its saved versions too.' : ''}${' '}
      The configuration is saved as a new version and applied at once.</p>
    <${ErrorBox} error=${error} />
    <div class="field"><label>Your password <span class="muted">(or the admin token, if you signed in with it)</span></label>
      <input type="password" autocomplete="current-password" value=${password} onInput=${e => setPassword(e.target.value)} /></div>`}
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button>
      ${data.store && html`<button class="primary" disabled=${busy || !password}>${busy ? 'Saving…' : 'Save'}</button>`}</div>
  </form><//>`;
}
