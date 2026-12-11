import { html, useState, api, useLoad, Dialog, ErrorBox, Badge } from './lib.js';

// Single sign-on: an OpenID Connect provider people can sign in through.
// Its accounts get their role from the provider's groups at every sign-in;
// vigil's own password accounts stay, and one admin with a password must
// always exist. The client secret is kept in the secret store.

const list = s => (s || []).join(', ');
const split = s => s.split(/[,\s]+/).map(x => x.trim()).filter(Boolean);

export function SSO({ me, onChanged }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/sso'));
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  if (!data) return html`<${ErrorBox} error=${error} />`;
  const st = data.settings, sec = data.secret;
  const done = () => { setEditing(false); setRemoving(false); reload(); onChanged?.(); };
  return html`
    <div class="head" style="margin-top: 28px"><h1 style="font-size: 17px">Single sign-on</h1><span class="spacer"></span>
      <a class="btn" href="/docs/sso" target="_blank" rel="noopener">How to set it up</a>
      <button class=${st ? '' : 'primary'} onClick=${() => setEditing(true)}>${st ? 'Change…' : 'Set up…'}</button></div>
    <${ErrorBox} error=${error} />
    <div class="panel">
      ${st ? html`<table class="kv"><tbody>
          <tr><td>Provider</td><td><code>${st.issuer}</code></td></tr>
          <tr><td>Client</td><td><code>${st.client_id}</code> · secret ${!sec ? html`<span class="muted">none (public client)</span>`
            : html`in the secret store <code>${data.mount || '?'}/${sec.ref.path}</code> field <code>${sec.ref.field}</code>
              ${sec.status && (sec.status.found ? html` <${Badge} kind="ok">found<//>` : html` <${Badge} kind="bad">missing<//> <span class="muted">${sec.status.error}</span>`)}`}</td></tr>
          <tr><td>Button</td><td>Sign in with ${st.label}</td></tr>
          <tr><td>Admins</td><td>${st.admin_groups?.length ? html`members of <code>${list(st.admin_groups)}</code> in <code>${st.groups_claim}</code>` : html`<span class="muted">nobody: every account from the provider is a viewer</span>`}</td></tr>
          <tr><td>Viewers</td><td>${st.viewer_groups?.length ? html`members of <code>${list(st.viewer_groups)}</code>` : html`everyone the provider signs in`}</td></tr>
          <tr><td>User name from</td><td><code>${st.username_claim}</code></td></tr>
        </tbody></table>
        <div class="row" style="margin-top: 10px"><span class="spacer"></span>
          <button class="small danger" onClick=${() => setRemoving(true)}>Switch off…</button></div>`
      : html`<p class="muted" style="margin: 0">Not set up. People can sign in through your identity provider (OpenID Connect)
          instead of with a password kept in vigil; the provider's groups decide who is an admin.</p>`}
      <p class="muted" style="margin: 10px 0 0; font-size: 12.5px">Register vigil at the provider with the redirect URI${' '}
        <code>${data.redirect_uri}</code> and, for sign-out from the provider, the back-channel logout URI <code>${data.logout_uri}</code>.</p>
      ${data.password_admins === 0 && html`<div class="notice" style="margin-top: 10px">Single sign-on needs an admin account with a password of its own first:
        the provider must never be the only way in.</div>`}
    </div>
    ${editing && html`<${SSODialog} data=${data} me=${me} onClose=${() => setEditing(false)} onSaved=${done} />`}
    ${removing && html`<${OffDialog} me=${me} onClose=${() => setRemoving(false)} onDone=${done} />`}`;
}

function SSODialog({ data, me, onClose, onSaved }) {
  const st = data.settings || {};
  const [f, setF] = useState({
    issuer: st.issuer || '', client_id: st.client_id || '', label: st.label || '',
    scopes: (st.scopes || []).filter(x => x !== 'profile' && x !== 'email').join(' '), username_claim: st.username_claim || 'preferred_username',
    groups_claim: st.groups_claim || 'groups', admin_groups: list(st.admin_groups), viewer_groups: list(st.viewer_groups),
  });
  const [action, setAction] = useState(data.secret ? 'keep' : (data.store ? 'write' : 'none'));
  const [value, setValue] = useState('');
  const ref0 = data.secret?.ref || data.default_ref;
  const [path, setPath] = useState(ref0.path);
  const [field, setField] = useState(ref0.field);
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [test, setTest] = useState(null);
  const set = k => e => setF({ ...f, [k]: e.target.value });
  const settings = () => ({ ...f, scopes: split(f.scopes), admin_groups: split(f.admin_groups), viewer_groups: split(f.viewer_groups) });
  const check = async () => {
    setTest({ busy: true });
    try { setTest(await api('/api/v1/sso/test', { method: 'POST', body: settings() })); } catch (err) { setTest({ error: err.message }); }
  };
  const save = async e => {
    e.preventDefault(); setBusy(true); setError(null);
    try {
      await api('/api/v1/sso', { method: 'PUT', body: { settings: settings(), secret_action: action, value, ref: { path, field }, password } });
      onSaved();
    } catch (err) { setError(err.message); setBusy(false); }
  };
  const opt = (v, label, disabled) => html`<label style="display: block; margin: 2px 0"><input type="radio" disabled=${disabled} checked=${action === v} onChange=${() => setAction(v)} /> ${label}</label>`;
  return html`<${Dialog} title="Single sign-on (OpenID Connect)" wide onClose=${onClose}><form onSubmit=${save}>
    <div class="field"><label>Issuer <span class="muted">(the provider's URL, exactly as its discovery document names it)</span></label>
      <div class="row" style="gap: 8px"><input required placeholder="https://id.example.com" value=${f.issuer} onInput=${set('issuer')} spellcheck="false" style="flex: 1" />
        <button type="button" disabled=${!f.issuer || !f.client_id || test?.busy} onClick=${check}>${test?.busy ? 'Checking…' : 'Check'}</button></div>
      ${test && !test.busy && (test.ok ? html`<div style="font-size: 12.5px; margin-top: 4px"><${Badge} kind="ok">found<//> <span class="muted">
          ${test.backchannel_logout ? 'supports back-channel logout' : 'no back-channel logout: sessions end only when they expire (24 h) or are deleted here'}</span></div>`
        : html`<div class="error-text" style="font-size: 12.5px; margin-top: 4px">${test.error}</div>`)}</div>
    <div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 1"><label>Client id</label><input required value=${f.client_id} onInput=${set('client_id')} spellcheck="false" autocomplete="off" /></div>
      <div class="field" style="flex: 1"><label>Button <span class="muted">(“Sign in with …”)</span></label><input placeholder="single sign-on" maxlength="60" value=${f.label} onInput=${set('label')} /></div>
    </div>
    <div class="field"><label>Client secret</label>
      ${data.secret && opt('keep', html`Keep the one chosen (<code>${data.secret.ref.path}</code> field <code>${data.secret.ref.field}</code>)`)}
      ${opt('write', 'Type it: vigil writes it into the secret store', !data.store)}
      ${opt('choose', 'It is already in the secret store: choose it', !data.store)}
      ${opt('none', 'None (a public client; PKCE alone protects the code)')}
      ${!data.store && html`<div class="muted" style="font-size: 12px">No secret store is set up: <a href="#secrets">Secrets</a> first, to use a client secret.</div>`}
    </div>
    ${action === 'write' && html`<div class="field"><label>Secret</label>
      <input type="password" autocomplete="new-password" required value=${value} onInput=${e => setValue(e.target.value)} spellcheck="false" /></div>`}
    ${(action === 'write' || action === 'choose') && html`<div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 2"><label>Secret <span class="muted">(path under <code>${data.mount}</code>)</span></label><input required value=${path} onInput=${e => setPath(e.target.value)} spellcheck="false" /></div>
      <div class="field" style="flex: 1"><label>Field</label><input required value=${field} onInput=${e => setField(e.target.value)} spellcheck="false" /></div></div>`}
    <div class="row" style="gap: 12px; align-items: flex-start">
      <div class="field" style="flex: 1"><label>Admins: members of <span class="muted">(group ids, comma-separated)</span></label>
        <input value=${f.admin_groups} onInput=${set('admin_groups')} spellcheck="false" placeholder="vigil-admins" /></div>
      <div class="field" style="flex: 1"><label>Viewers: members of <span class="muted">(empty: everyone)</span></label>
        <input value=${f.viewer_groups} onInput=${set('viewer_groups')} spellcheck="false" /></div>
    </div>
    <details style="margin-bottom: 10px"><summary style="cursor: pointer">Scopes and claims</summary>
      <div class="field"><label>Extra scopes <span class="muted">(openid, profile and email are always asked for; add the one that sends the groups)</span></label>
        <input value=${f.scopes} onInput=${set('scopes')} spellcheck="false" /></div>
      <div class="row" style="gap: 12px; align-items: flex-start">
        <div class="field" style="flex: 1"><label>Groups claim</label><input value=${f.groups_claim} onInput=${set('groups_claim')} spellcheck="false" /></div>
        <div class="field" style="flex: 1"><label>User name claim</label><input value=${f.username_claim} onInput=${set('username_claim')} spellcheck="false" /></div>
      </div></details>
    <${ErrorBox} error=${error} />
    ${me.sso ? html`<p class="muted" style="font-size: 12.5px">You signed in through single sign-on: a sign-in in the last 10 minutes stands in for your password.</p>`
      : html`<div class="field"><label>Your password <span class="muted">(or the admin token, if you signed in with it)</span></label>
        <input type="password" autocomplete="current-password" value=${password} onInput=${e => setPassword(e.target.value)} /></div>`}
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button>
      <button class="primary" disabled=${busy || (!password && !me.sso)}>${busy ? 'Saving…' : 'Save'}</button></div>
  </form><//>`;
}

function OffDialog({ me, onClose, onDone }) {
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const off = async e => {
    e.preventDefault(); setError(null);
    try { await api('/api/v1/sso/remove', { method: 'POST', body: { password } }); onDone(); } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title="Switch single sign-on off" onClose=${onClose}><form onSubmit=${off}>
    <p style="margin-top: 0">The button leaves the sign-in page and everyone signed in through the provider is signed out.
      Their accounts stay, unable to sign in, until you delete them. The client secret stays in the secret store.</p>
    ${!me.sso && html`<div class="field"><label>Your password <span class="muted">(or the admin token)</span></label>
      <input type="password" autocomplete="current-password" required value=${password} onInput=${e => setPassword(e.target.value)} /></div>`}
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="danger">Switch off</button></div>
  </form><//>`;
}
