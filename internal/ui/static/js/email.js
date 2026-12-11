import { html, useState, api, useLoad, Dialog, ErrorBox, Badge } from './lib.js';
import { ReportsAndLinks } from './reports.js';

// Email: the SMTP relay vigil sends its own mail through (a test now,
// status page subscriptions and on-call pages later). The relay's password
// is kept in the secret store, never in vigil: typed here it is written
// there, or an existing secret is chosen.

const blank = { host: '', port: 587, security: 'starttls', username: '', from: '', hello: '' };
const ports = { starttls: 587, tls: 465, none: 25 };

export function Email() {
  const { data, error, reload } = useLoad(() => api('/api/v1/email'));
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [to, setTo] = useState('');
  const [test, setTest] = useState(null);
  const send = async e => {
    e.preventDefault(); setTest({ busy: true });
    try { setTest(await api('/api/v1/email/test', { method: 'POST', body: { to } })); } catch (err) { setTest({ error: err.message }); }
  };
  if (!data) return html`<div class="head"><h1>Email</h1></div><${ErrorBox} error=${error} />`;
  const st = data.settings, pw = data.password;
  return html`
    <div class="head"><h1>Email</h1><span class="spacer"></span>
      <button class=${st ? '' : 'primary'} onClick=${() => setEditing(true)}>${st ? 'Change…' : 'Set up email…'}</button></div>
    <${ErrorBox} error=${error} />
    <div class="panel">
      <h3 style="margin-top: 0">SMTP relay</h3>
      ${st ? html`<table class="kv"><tbody>
          <tr><td>Relay</td><td><code>${st.host}:${st.port}</code> · ${st.security === 'starttls' ? 'STARTTLS' : st.security === 'tls' ? 'TLS from the start' : html`<strong>not encrypted</strong>`}</td></tr>
          <tr><td>From</td><td><code>${st.from}</code></td></tr>
          <tr><td>Login</td><td>${st.username ? html`<code>${st.username}</code>` : html`<span class="muted">none</span>`}</td></tr>
          <tr><td>Password</td><td>${!pw ? html`<span class="muted">none</span>`
            : html`secret store <code>${data.mount || '?'}/${pw.ref.path}</code> field <code>${pw.ref.field}</code>
              ${pw.status && (pw.status.found ? html` <${Badge} kind="ok">found<//> <span class="muted">${pw.status.version ? `version ${pw.status.version}` : ''}${pw.status.hint ? ` · ${pw.status.hint}` : ''}</span>`
                : html` <${Badge} kind="bad">missing<//> <span class="muted">${pw.status.error}</span>`)}`}</td></tr>
          ${st.hello && html`<tr><td>EHLO name</td><td><code>${st.hello}</code></td></tr>`}
        </tbody></table>
        <form class="row" style="margin-top: 10px; gap: 8px" onSubmit=${send}>
          <input type="email" required placeholder="you@example.com" value=${to} onInput=${e => setTo(e.target.value)} style="max-width: 280px" />
          <button disabled=${test?.busy}>${test?.busy ? 'Sending…' : 'Send a test message'}</button>
          ${test && !test.busy && (test.ok ? html`<${Badge} kind="ok">sent<//> <span class="muted">check the inbox (and the spam folder)</span>`
            : html`<span class="error-text">${test.error}</span>`)}
          <span class="spacer"></span><button type="button" class="small danger" onClick=${() => setRemoving(true)}>Remove…</button>
        </form>`
      : html`<p class="muted" style="margin: 0">Not set up. vigil sends its own mail (status page subscribers, on-call pages) through an SMTP relay you name here.
          Its password is kept in the secret store${data.store ? '' : html` — <a href="#secrets">set one up</a> first if the relay needs a login`}.
          Alerts are not affected: they go through the contacts on the Alerts page.</p>`}
    </div>
    <p class="muted">The relay's password never sits in vigil's database and is never shown again: vigil reads it from the secret store when it sends.
      Every change asks for your password, so a borrowed session cannot point vigil's login at another relay.</p>
    <${ReportsAndLinks} />
    ${editing && html`<${EmailDialog} data=${data} onClose=${() => setEditing(false)} onSaved=${() => { setEditing(false); setTest(null); reload(); }} />`}
    ${removing && html`<${RemoveDialog} onClose=${() => setRemoving(false)} onDone=${() => { setRemoving(false); setTest(null); reload(); }} />`}`;
}

function EmailDialog({ data, onClose, onSaved }) {
  const [f, setF] = useState({ ...blank, ...(data.settings || {}) });
  const [action, setAction] = useState(data.password ? 'keep' : (data.store ? 'write' : 'none'));
  const [value, setValue] = useState('');
  const ref0 = data.password?.ref || data.default_ref;
  const [path, setPath] = useState(ref0.path);
  const [field, setField] = useState(ref0.field);
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const set = k => e => setF({ ...f, [k]: e.target.value });
  const security = s => setF({ ...f, security: s, port: Object.values(ports).includes(Number(f.port)) ? ports[s] : f.port });
  const save = async e => {
    e.preventDefault(); setBusy(true); setError(null);
    try {
      await api('/api/v1/email', { method: 'PUT', body: { settings: { ...f, port: Number(f.port) }, password_action: action, value, ref: { path, field }, password } });
      onSaved();
    } catch (err) { setError(err.message); setBusy(false); }
  };
  const opt = (v, label, disabled) => html`<label style="display: block; margin: 2px 0"><input type="radio" disabled=${disabled} checked=${action === v} onChange=${() => setAction(v)} /> ${label}</label>`;
  return html`<${Dialog} title="Email (SMTP)" wide onClose=${onClose}><form onSubmit=${save}>
    <div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 3"><label>Relay host</label><input required placeholder="smtp.example.com" value=${f.host} onInput=${set('host')} spellcheck="false" /></div>
      <div class="field" style="flex: 1"><label>Port</label><input type="number" min="1" max="65535" required value=${f.port} onInput=${set('port')} /></div>
    </div>
    <div class="field"><label>Encryption</label>
      <label style="display: inline; margin-right: 16px"><input type="radio" checked=${f.security === 'starttls'} onChange=${() => security('starttls')} /> STARTTLS (587)</label>
      <label style="display: inline; margin-right: 16px"><input type="radio" checked=${f.security === 'tls'} onChange=${() => security('tls')} /> TLS (465)</label>
      <label style="display: inline"><input type="radio" checked=${f.security === 'none'} onChange=${() => security('none')} /> None (a relay on your network, no login)</label></div>
    <div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 1"><label>From</label><input required placeholder="vigil <vigil@example.com>" value=${f.from} onInput=${set('from')} spellcheck="false" /></div>
      <div class="field" style="flex: 1"><label>Login <span class="muted">(username, if the relay asks)</span></label><input value=${f.username} onInput=${set('username')} spellcheck="false" autocomplete="off" /></div>
    </div>
    <div class="field"><label>Password</label>
      ${data.password && opt('keep', html`Keep the one chosen (<code>${data.password.ref.path}</code> field <code>${data.password.ref.field}</code>)`)}
      ${opt('write', 'Type it: vigil writes it into the secret store', !data.store)}
      ${opt('choose', 'It is already in the secret store: choose it', !data.store)}
      ${opt('none', 'No password')}
      ${!data.store && html`<div class="muted" style="font-size: 12px">No secret store is set up: <a href="#secrets">Secrets</a> first, to use a password.</div>`}
    </div>
    ${action === 'write' && html`<div class="field"><label>SMTP password</label>
      <input type="password" autocomplete="new-password" required value=${value} onInput=${e => setValue(e.target.value)} spellcheck="false" />
      <div class="muted" style="font-size: 12px">Written to the store; vigil keeps only where it is. The login vigil uses for the store needs write access there.</div></div>`}
    ${(action === 'write' || action === 'choose') && html`<div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 2"><label>Secret <span class="muted">(path under <code>${data.mount}</code>)</span></label><input required value=${path} onInput=${e => setPath(e.target.value)} spellcheck="false" /></div>
      <div class="field" style="flex: 1"><label>Field</label><input required value=${field} onInput=${e => setField(e.target.value)} spellcheck="false" /></div></div>`}
    <details style="margin-bottom: 10px"><summary style="cursor: pointer">More</summary>
      <div class="field"><label>EHLO name <span class="muted">(the name vigil gives the relay; some relays want the host's real name)</span></label>
        <input placeholder="localhost" value=${f.hello} onInput=${set('hello')} spellcheck="false" /></div></details>
    <${ErrorBox} error=${error} />
    <div class="field"><label>Your password <span class="muted">(or the admin token, if you signed in with it)</span></label>
      <input type="password" autocomplete="current-password" value=${password} onInput=${e => setPassword(e.target.value)} /></div>
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button>
      <button class="primary" disabled=${busy || !password}>${busy ? 'Saving…' : 'Save'}</button></div>
  </form><//>`;
}

function RemoveDialog({ onClose, onDone }) {
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const remove = async e => {
    e.preventDefault(); setError(null);
    try { await api('/api/v1/email/remove', { method: 'POST', body: { password } }); onDone(); } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title="Remove the email settings" onClose=${onClose}><form onSubmit=${remove}>
    <p style="margin-top: 0">vigil stops sending email. The password stays in the secret store; remove it there if it is no longer needed.</p>
    <div class="field"><label>Your password <span class="muted">(or the admin token)</span></label>
      <input type="password" autocomplete="current-password" required value=${password} onInput=${e => setPassword(e.target.value)} /></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="danger">Remove</button></div>
  </form><//>`;
}
