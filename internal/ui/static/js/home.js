import { html, useState, useEffect, api, useLoad, Badge, ErrorBox, Dialog, ago } from './lib.js';
import { ViewPrompt } from './views.js';
import { Related, VerdictPanel, VerdictsNeeded } from './security.js';

// Home: what needs attention, what will soon, and what happened since you
// last looked. It reads one prepared answer from the server
// (/api/v1/briefing), kept up to date in the background, so it opens fast
// and asks the stores nothing; the links lead to the pages that do.

const SEVERITY = { critical: 'bad', error: 'bad', warning: 'warn', info: 'info' };
const KIND = { host_down: 'host down', security: 'security', slo: 'SLO', alert: 'alert', manual: 'declared' };
const n = (count, one, many = one + 's') => `${count} ${count === 1 ? one : many}`;
const usd = v => '$' + (v >= 100 ? v.toFixed(0) : v >= 1 ? v.toFixed(2) : v.toFixed(3));
const q = s => JSON.stringify(String(s));
// act makes a link do something without leaving the page.
const act = fn => e => { e.preventDefault(); fn(); };

// SpendPeriod is the total over the last 30 or 365 days. When the first
// cost in the window is later than its start (the metric store keeps 30
// days by default, or spending began later), it says from when.
function SpendPeriod({ p, at }) {
  const start = new Date(at).getTime() - p.days * 86400e3;
  const since = new Date(p.since);
  const short = since.getTime() > start + 86400e3;
  const label = p.days === 365 ? 'Last year' : `Last ${p.days} days`;
  return html`<div class="muted" style="margin: 12px 0 2px">${label}${short && html`, since ${since.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' })}`}</div>
    <div class="row" style="gap: 24px; flex-wrap: wrap">
      <div><strong style="font-size: 20px">${usd(p.billed)}</strong> <span class="muted">billed</span></div>
      ${p.subscription > 0 && html`<div><strong style="font-size: 20px">${usd(p.subscription)}</strong> <span class="muted">of subscription use at API prices</span></div>`}
    </div>`;
}

function greeting(user) {
  const h = new Date().getHours();
  const part = h < 5 ? 'Good night' : h < 12 ? 'Good morning' : h < 18 ? 'Good afternoon' : 'Good evening';
  return `${part}, ${user}.`;
}

function since(iso) {
  return ago(iso).replace(' ago', '');
}

// Where to look next for an incident: its capture, its logs, its check.
function links(inc) {
  const l = inc.labels || {}, out = [];
  if (inc.annotations?.capture_id) out.push(['Capture', '#/captures/' + inc.annotations.capture_id]);
  if (l.container && l.agent) out.push(['Logs', `#/explore/logs?q=${encodeURIComponent(`agent:=${q(l.agent)} container:=${q(l.container)}`)}&last=3600`]);
  else if (inc.kind === 'security' && l.agent) out.push(['Events', `#/explore/logs?q=${encodeURIComponent(`source:=security agent:=${q(l.agent)} rule:=${q(l.alertname)}`)}&last=86400`]);
  if (l.probe) out.push(['Site checks', '#/dashboards/checks']);
  if (inc.kind === 'slo' && l.slo) out.push(['SLO', '#/slos/' + encodeURIComponent(l.slo)]);
  if (l.agent && inc.kind === 'host_down') out.push(['Fleet', '#/fleet']);
  return out;
}

function IncidentRow({ inc, admin, ai, onAck, onOpen, depth = 0 }) {
  const [open, setOpen] = useState(false);
  const kids = inc.children || [];
  return html`<div class="incident" style=${depth ? 'margin-left: 22px' : ''}>
    <div class="row" style="gap: 8px; align-items: baseline">
      <${Badge} kind=${SEVERITY[inc.severity] || 'off'}>${inc.severity || KIND[inc.kind]}<//>
      <a href="#" onClick=${act(() => onOpen(inc.id))} style="font-weight: 600">${inc.title}</a>
      ${inc.kind !== 'alert' && html`<${Badge} kind="info">${KIND[inc.kind]}<//>`}
      ${inc.silenced && html`<${Badge}>silenced<//>`}
      <span class="spacer"></span>
      <span class="muted" title=${new Date(inc.first_seen).toLocaleString()}>for ${since(inc.first_seen)}</span>
    </div>
    <div class="muted" style="font-size: 13px; margin: 2px 0 0 2px">
      ${inc.resource}${inc.reopened > 0 ? ` · came back ${inc.reopened}×` : ''}
      ${inc.state === 'acknowledged' && html` · <strong>${inc.ack_by}</strong> is on it${inc.ack_comment ? ': ' + inc.ack_comment : ''}`}
      ${inc.owner && html` · led by <strong>${inc.owner}</strong>`}
      ${links(inc).map(([label, href]) => html` · <a href=${href}>${label}</a>`)}
      ${admin && inc.state === 'open' && html` · <a href="#" onClick=${act(() => onAck(inc))}>I'm on it</a>`}
      ${admin && ai?.enabled && html` · <a href="#" onClick=${act(() => onOpen(inc.id, true))}>Explain</a>`}
      ${kids.length > 0 && html` · <a href="#" onClick=${act(() => setOpen(!open))}>${open ? 'hide' : 'show'} ${kids.length} more on it</a>`}
    </div>
    ${open && kids.map(k => html`<${IncidentRow} key=${k.id} inc=${k} admin=${admin} ai=${ai} onAck=${onAck} onOpen=${onOpen} depth=${depth + 1} />`)}
  </div>`;
}

// History is the incident dialog; the entity page opens it too. onOpen
// opens another incident (a related one) in its place.
export function History({ id, onClose, admin, ai, explain, onOpen }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/incidents/' + id), [id]);
  const inc = data?.incident;
  return html`<${Dialog} title=${inc ? inc.title : 'Incident'} wide onClose=${onClose}>
    <${ErrorBox} error=${error} />
    ${inc && html`
      <p class="muted">${inc.resource} · ${inc.state} · first seen ${new Date(inc.first_seen).toLocaleString()}</p>
      <${VerdictPanel} inc=${inc} admin=${admin} onChange=${reload} />
      <${Related} entities=${data.entities} related=${data.related} onOpen=${onOpen} />
      <${Investigation} id=${id} />
      <${Explanations} id=${id} admin=${admin} ai=${ai} start=${explain} />
      <${PortunWork} id=${id} since=${inc.first_seen} />
      ${admin && html`<${Work} inc=${inc} onChange=${reload} />`}
      <${Timeline} id=${id} key=${data.events.length} />
      <${PostmortemDraft} id=${id} admin=${admin} ai=${ai} />
      <details style="margin-top: 10px"><summary class="muted" style="cursor: pointer">Labels and annotations</summary>
        <pre class="secret" style="user-select: text">${JSON.stringify({ labels: inc.labels, annotations: inc.annotations }, null, 2)}</pre></details>`}
    <div class="actions"><span class="spacer"></span><button onClick=${onClose}>Close</button></div>
  <//>`;
}

// Work: what people do on an incident: who leads it, how bad it is, an
// update for the others, and resolving one that was declared by hand.
function Work({ inc, onChange }) {
  const [error, setError] = useState(null);
  const [note, setNote] = useState('');
  const call = async (what, body) => {
    setError(null);
    try { await api(`/api/v1/incidents/${inc.id}/${what}`, { method: 'POST', body }); onChange(); return true; }
    catch (e) { setError(e.message); return false; }
  };
  const done = inc.state === 'resolved';
  return html`<div class="panel" style="margin: 10px 0">
    <div class="row">
      <label style="margin: 0">Led by <input style="width: 140px" defaultValue=${inc.owner || ''} placeholder="nobody"
        onChange=${e => call('owner', { owner: e.target.value })} /></label>
      <label style="margin: 0">Severity <select value=${inc.severity || 'warning'} onChange=${e => call('severity', { severity: e.target.value })}>
        ${['info', 'warning', 'critical'].map(v => html`<option value=${v}>${v}</option>`)}</select></label>
      <span class="spacer"></span>
      ${inc.kind === 'manual' && !done && html`<button onClick=${() => {
        const c = prompt('What fixed it? (optional)'); if (c !== null) call('resolve', { comment: c }); }}>Resolve</button>`}
    </div>
    <div class="row" style="margin-top: 8px">
      <input style="flex: 1" value=${note} maxlength="2000" onInput=${e => setNote(e.target.value)} placeholder="An update for the others: what you found, what you are trying" />
      <button disabled=${!note.trim()} onClick=${async () => { if (await call('notes', { text: note.trim() })) setNote(''); }}>Add update</button>
    </div>
    <${ErrorBox} error=${error} />
  </div>`;
}

// Timeline: the incident's history merged with the changes made around it.
function Timeline({ id }) {
  const { data, error } = useLoad(() => api(`/api/v1/incidents/${id}/timeline`), [id]);
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return null;
  return html`<h3 style="margin: 14px 0 6px">Timeline</h3>
    <div class="panel flush"><table><tbody>${data.map(e => html`<tr>
      <td style="white-space: nowrap">${new Date(e.time).toLocaleString()}</td>
      <td>${e.kind === 'change' ? html`<${Badge} kind="info">change<//>` : e.type}</td>
      <td class=${e.type === 'note' ? '' : 'muted'}>${e.detail}</td></tr>`)}</tbody></table></div>`;
}

// PostmortemDraft: a draft from what vigil recorded, following the
// owner's template, edited here and taken away as Markdown.
function PostmortemDraft({ id, admin, ai }) {
  const { data, error, reload } = useLoad(() => api(`/api/v1/incidents/${id}/postmortem`).catch(e =>
    e.message.includes('no postmortem') ? null : Promise.reject(e)), [id]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState(null);
  const [text, setText] = useState(null);
  const draft = async withAI => {
    if (data && !confirm('Write a new draft? The current text is replaced.')) return;
    setBusy(true); setErr(null);
    try { await api(`/api/v1/incidents/${id}/postmortem`, { method: 'POST', body: { ai: withAI } }); setText(null); reload(); }
    catch (e) { setErr(e.message); } finally { setBusy(false); }
  };
  const save = async () => {
    setErr(null);
    try { await api(`/api/v1/incidents/${id}/postmortem`, { method: 'PUT', body: { markdown: text } }); setText(null); reload(); }
    catch (e) { setErr(e.message); }
  };
  return html`<h3 style="margin: 14px 0 6px">Postmortem</h3>
    <${ErrorBox} error=${error || err} />
    ${admin && html`<div class="row" style="margin-bottom: 8px">
      <button disabled=${busy} onClick=${() => draft(false)}>${data ? 'Redraft' : 'Draft'} from the timeline</button>
      ${ai?.enabled && html`<button disabled=${busy} onClick=${() => draft(true)}>${busy ? 'Writing…' : `${data ? 'Redraft' : 'Draft'} with AI`}</button>`}
      <span class="spacer"></span>
      ${data && html`<a href=${`/api/v1/incidents/${id}/postmortem?format=md`}>Download .md</a>`}
    </div>`}
    ${data ? html`
      <textarea rows="16" spellcheck="true" readonly=${!admin} key=${data.updated} defaultValue=${data.markdown}
        onInput=${e => setText(e.target.value)}></textarea>
      <div class="row" style="margin-top: 6px"><span class="muted" style="font-size: 12.5px">
        ${data.model ? `Drafted with ${data.model}; ` : ''}last saved by ${data.author}, ${ago(data.updated)}</span>
        <span class="spacer"></span>
        ${admin && html`<button class="primary" disabled=${text === null} onClick=${save}>Save</button>`}</div>`
      : html`<p class="muted" style="margin: 0">No postmortem yet.${admin ? ' A draft uses the facts and the timeline above; edit it before you share it.' : ''}</p>`}`;
}

// Response: how quickly incidents were taken on and ended, last 30 days.
const dur = secs => secs == null ? '–' : secs < 90 ? `${Math.round(secs)} s` : secs < 5400 ? `${Math.round(secs / 60)} min` : `${(secs / 3600).toFixed(1)} h`;
function Response() {
  const { data } = useLoad(() => api('/api/v1/incidents/stats?days=30'), [], 300000);
  if (!data || data.total === 0) return null;
  const top = Object.entries(data.by_service).sort((a, b) => b[1] - a[1]).slice(0, 5);
  const stat = (label, v, sub) => html`<div style="min-width: 120px"><div class="muted" style="font-size: 12.5px">${label}</div>
    <div style="font-size: 20px; font-weight: 600">${v}</div>${sub && html`<div class="muted" style="font-size: 12px">${sub}</div>`}</div>`;
  return html`<${Section} title="Response, last 30 days">
    <div class="row" style="gap: 22px; align-items: flex-start">
      ${stat('Incidents', data.total, ['critical', 'warning', 'info'].filter(s => data.by_severity[s]).map(s => `${data.by_severity[s]} ${s}`).join(', '))}
      ${stat('Taken on (median)', data.acked ? dur(data.ack_median_seconds) : '–', data.acked ? `90% within ${dur(data.ack_p90_seconds)} · ${data.acked} of ${data.total}` : 'none acknowledged')}
      ${stat('Ended (median)', data.resolved ? dur(data.resolve_median_seconds) : '–', data.resolved ? `90% within ${dur(data.resolve_p90_seconds)}` : 'none ended yet')}
      ${data.came_back > 0 && stat('Came back', data.came_back, 'reopened at least once')}
      <div style="flex: 1; min-width: 180px"><div class="muted" style="font-size: 12.5px">Most incidents</div>
        ${top.map(([svc, n]) => html`<div style="font-size: 13px">${svc} <span class="muted">${n}</span></div>`)}</div>
    </div><//>`;
}

// Declare opens an incident by hand: something people noticed before any
// alert, or that no alert covers.
function Declare({ onClose }) {
  const [error, setError] = useState(null);
  const submit = async e => {
    e.preventDefault();
    const f = new FormData(e.target);
    try {
      const out = await api('/api/v1/incidents', { method: 'POST', body: { title: f.get('title').trim(), severity: f.get('severity') } });
      onClose(out.id);
    } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title="Declare an incident" onClose=${() => onClose(null)}><form onSubmit=${submit}>
    <div class="field"><label>What is wrong</label><input name="title" required maxlength="200" placeholder="Customers cannot log in" /></div>
    <div class="field"><label>Severity</label><select name="severity">
      <option value="warning">warning</option><option value="critical">critical</option><option value="info">info</option></select></div>
    <p class="muted" style="font-size: 12.5px">It stays open until someone resolves it here; you lead it until you name someone else.</p>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${() => onClose(null)}>Cancel</button><button class="primary">Declare</button></div>
  </form><//>`;
}

// PortunWork: the Portun item an investigation of this incident belongs to, and
// what happened to it, from Portun's events. Shown only when that exact link
// exists; Portun is the record, this is its events as received.
function PortunWork({ id, since }) {
  const { data } = useLoad(async () => {
    const from = Math.floor(new Date(since).getTime() / 1000) - 3600;
    try { return await api(`/api/v1/markers?incident=${id}&from=${from}&to=${Math.ceil(Date.now() / 1000)}`); } catch { return null; }
  }, [id], 30000);
  if (!data || !data.work_item || !data.markers.length) return null;
  return html`<details open style="margin-top: 10px"><summary class="muted" style="cursor: pointer">In Portun: ${data.work_item} (${data.markers.length})</summary>
    <div class="panel flush" style="margin-top: 6px"><table><tbody>${data.markers.map(m => html`<tr>
      <td style="white-space: nowrap">${new Date(m.time).toLocaleString()}</td><td>${m.title}</td></tr>`)}</tbody></table></div></details>`;
}

// Investigation: what vigil looked at by itself when the alert fired (or
// when someone asked): likely causes, what degraded and what changed in
// the hour before. Older incidents and declared ones have none until
// someone runs it; then the causes are worked out on the spot as before.
function Investigation({ id }) {
  const { data, error, reload } = useLoad(() => api(`/api/v1/incidents/${id}/investigation`), [id]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState(null);
  const run = async () => {
    setBusy(true); setErr(null);
    try { await api(`/api/v1/incidents/${id}/investigation`, { method: 'POST' }); await reload(); }
    catch (e) { setErr(e.message); }
    setBusy(false);
  };
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return null;
  const inv = data.investigation;
  const running = busy || data.running;
  const head = html`<div class="row" style="margin-bottom: 6px"><h3 style="margin: 0">Investigation</h3><span class="spacer"></span>
    <button class="small" disabled=${running} onClick=${run}>${running ? 'Looking…' : inv ? 'Run again' : 'Investigate'}</button></div>`;
  if (!inv) return html`<div class="panel" style="margin: 0 0 6px">${head}<${ErrorBox} error=${err} />
      <p class="muted" style="margin: 0 0 6px">Not investigated yet: vigil does it by itself when an alert fires.</p></div>
    <${LikelyCauses} id=${id} />`;
  const findings = (title, list, none) => html`<h4 style="margin: 10px 0 4px">${title}</h4>
    ${list.length === 0 ? html`<p class="muted" style="margin: 0; font-size: 13px">${none}</p>`
      : html`<ul class="findings">${list.map(f => html`<li class=${f.related ? 'related' : ''}>
          ${f.title}${f.at ? html`${' '}<span class="muted">· ${minutesBefore(inv.start, f.at)}</span>` : ''}
          ${f.detail && html`<div class="muted" style="font-size: 12px">${f.detail}</div>`}</li>`)}</ul>`}`;
  return html`<div class="panel" style="margin: 0 0 6px">${head}<${ErrorBox} error=${err} />
    <p style="margin: 0 0 4px"><strong>${inv.summary}</strong></p>
    <p class="muted" style="margin: 0; font-size: 12px">${inv.trigger === 'alert' ? 'By itself when the alert fired' : `Asked for by ${inv.trigger}`},
      ${' '}${new Date(inv.at).toLocaleString()}, ${inv.took_seconds < 1 ? 'in under a second' : `in ${inv.took_seconds} s`}. Bold rows are about this incident's own host or service.</p>
    <h4 style="margin: 10px 0 4px">Likely causes</h4>
    ${inv.causes.length === 0 ? html`<p class="muted" style="margin: 0; font-size: 13px">No known pattern in the evidence (timeouts, refused
        credentials, memory, disks, crashes, certificates).</p>`
      : html`<ol style="margin: 0; padding-left: 20px">${inv.causes.map(c => html`<li style="margin-bottom: 6px">
        <strong>${c.title}</strong> ${c.score >= 3 ? html`<${Badge} kind="warn">measured<//>` : html`<${Badge}>from log lines<//>`}
        <div class="muted" style="font-size: 13px">${c.seen.map(s => html`<div>${s}</div>`)}</div>
        <div style="font-size: 13px"><span class="muted">Check:</span> ${c.check}</div></li>`)}</ol>`}
    ${findings('What degraded in the quarter hour before', inv.degraded, 'Nothing measurably worse than the hour before: error shares, slow requests, checks, hosts, containers.')}
    ${findings('What changed before', inv.changed, 'No new versions, images, fleet profiles, new errors or earlier incidents in the hour before.')}
    ${inv.failed?.length > 0 && html`<p class="muted" style="font-size: 12px; margin: 6px 0 0">Some queries failed: ${inv.failed.join('; ')}</p>`}
    <details style="margin-top: 8px"><summary class="muted" style="cursor: pointer; font-size: 13px">Evidence as gathered then (${inv.evidence.length} items)</summary>
      ${inv.evidence.map(e => html`<details style="margin: 4px 0 0 12px"><summary style="cursor: pointer">${e.title}</summary>
        <pre class="secret" style="user-select: text; max-height: 220px; overflow: auto">${e.text}</pre></details>`)}</details>
  </div>`;
}

function minutesBefore(start, at) {
  const m = Math.round((new Date(start) - new Date(at)) / 60000);
  if (m < 0) return 'after the start';
  return m < 1 ? 'just before' : `${m} min before`;
}

// LikelyCauses: vigil's own patterns over the incident's evidence (a
// timeout, refused credentials, memory running out, …), strongest first,
// each with the one check that settles it. No model is involved.
function LikelyCauses({ id }) {
  const { data, error } = useLoad(() => api(`/api/v1/incidents/${id}/causes`), [id]);
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return null;
  const list = data.causes || [];
  return html`<div class="panel" style="margin: 0 0 6px">
    <h3 style="margin: 0 0 6px">Likely causes</h3>
    ${list.length === 0 ? html`<p class="muted" style="margin: 0">No known pattern in the evidence (timeouts, refused
        credentials, memory, disks, crashes, certificates, recent changes).</p>`
      : html`<ol style="margin: 0; padding-left: 20px">${list.map(c => html`<li style="margin-bottom: 6px">
        <strong>${c.title}</strong> ${c.score >= 3 ? html`<${Badge} kind="warn">measured<//>` : html`<${Badge}>from log lines<//>`}
        <div class="muted" style="font-size: 13px">${c.seen.map(s => html`<div>${s}</div>`)}</div>
        <div style="font-size: 13px"><span class="muted">Check:</span> ${c.check}</div></li>`)}</ol>`}
    <p class="muted" style="font-size: 12px; margin: 4px 0 0">Found by fixed patterns in the evidence vigil gathers for an explanation; the AI explanation is given this list and may disagree.</p>
  </div>`;
}

// Explanations: the latest one, or a preview of what would be sent and a
// button to send it. Nothing leaves the server before that button.
function Explanations({ id, admin, ai, start }) {
  const { data: list, error, reload } = useLoad(() => api(`/api/v1/incidents/${id}/explanations`), [id]);
  const [preview, setPreview] = useState(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState(null);
  const canAsk = admin && ai?.enabled;
  const showPreview = async () => {
    setErr(null);
    try { setPreview(await api(`/api/v1/incidents/${id}/explain`)); } catch (e) { setErr(e.message); }
  };
  useEffect(() => { if (start && canAsk && list && !list.length) showPreview(); }, [list]);
  const send = async () => {
    setBusy(true); setErr(null);
    try { await api(`/api/v1/incidents/${id}/explain`, { method: 'POST' }); setPreview(null); await reload(); }
    catch (e) { setErr(e.message); await reload(); }
    setBusy(false);
  };
  if (!list) return html`<${ErrorBox} error=${error} />`;
  const latest = list[0];
  return html`<div class="panel" style="margin: 0 0 6px">
    <div class="row" style="margin-bottom: 6px"><h3 style="margin: 0">Explanation</h3><span class="spacer"></span>
      ${canAsk && !preview && html`<button class="small" onClick=${showPreview}>${latest ? 'Explain again' : 'Explain'}</button>`}</div>
    <${ErrorBox} error=${err} />
    ${preview ? html`<${Preview} p=${preview} busy=${busy} onSend=${send} onCancel=${() => setPreview(null)} />`
      : latest ? html`<${Answer} ex=${latest} onVerdict=${reload} />`
      : html`<p class="muted" style="margin: 0">${!ai?.enabled ? 'No AI provider is set up on this server (ai in the server config).'
          : admin ? 'Not explained yet.' : 'Not explained yet. An admin can ask for one.'}</p>`}
  </div>`;
}

export function Preview({ p, busy, onSend, onCancel }) {
  const { ai, bundle } = p;
  const left = ai.monthly_budget - ai.spent_this_month;
  return html`
    <p style="margin-top: 0">This is what would be sent to <strong>${ai.provider}</strong> (${ai.model}), masked: ${bundle.items.length} items, ${Math.round(bundle.bytes / 1024)} kB. Sent classes: ${ai.data.join(', ')}.</p>
    ${bundle.items.map(e => html`<details style="margin-bottom: 4px"><summary style="cursor: pointer">
      <code>${e.id}</code> ${e.title} <span class="muted">· ${e.class} · ${e.text.length} chars</span></summary>
      <pre class="secret" style="user-select: text; max-height: 220px; overflow: auto">${e.text}</pre></details>`)}
    ${bundle.withheld?.length > 0 && html`<p class="muted">Not sent: ${bundle.withheld.join('; ')}</p>`}
    <p class="muted">This month: ${ai.spent_this_month.toFixed(2)} of ${ai.monthly_budget.toFixed(2)} spent.</p>
    ${ai.paused && html`<div class="error">AI is paused.</div>`}
    <div class="row" style="gap: 8px"><span class="spacer"></span><button onClick=${onCancel}>Cancel</button>
      <button class="primary" disabled=${busy || ai.paused || left <= 0} onClick=${onSend}>${busy ? 'Waiting for the answer…' : 'Send and explain'}</button></div>`;
}

const CONF = { high: 'ok', medium: 'warn', low: 'off' };
// What an explanation of a log line says about it.
const ASSESS = { harmless: ['ok', 'harmless'], needs_attention: ['bad', 'needs attention'], unknown: ['off', 'unclear'] };

export function Answer({ ex, onVerdict }) {
  const a = ex.answer;
  const [shown, setShown] = useState(null);
  const [picked, setPicked] = useState(null);
  const [note, setNote] = useState('');
  const ev = Object.fromEntries((ex.evidence || []).map(e => [e.id, e]));
  const verdict = async (v, text = '') => {
    await api(`/api/v1/explanations/${ex.id}/verdict`, { method: 'POST', body: { verdict: v, note: text } });
    setPicked(null); onVerdict();
  };
  if (!a) return html`<div class="error">The explanation failed: ${ex.error}</div>`;
  return html`
    <p style="margin-top: 0">${a.assessment && ASSESS[a.assessment] && html`<${Badge} kind=${ASSESS[a.assessment][0]}>${ASSESS[a.assessment][1]}<//> `}<strong>${a.summary}</strong></p>
    <p>Likely cause: ${a.hypothesis} <${Badge} kind=${CONF[a.confidence] || 'off'}>${a.confidence} confidence<//></p>
    ${a.claims.length > 0 && html`<ul style="margin: 6px 0">${a.claims.map(c => html`<li>
      ${c.text} ${c.evidence.map(id => html` <a href="#" onClick=${act(() => setShown(shown === id ? null : id))}><code>${id}</code></a>`)}
      ${c.interpretation && html` <${Badge}>interpretation<//>`}
      ${c.unsupported?.length > 0 && html` <${Badge} kind="bad">cites evidence that was not sent: ${c.unsupported.join(', ')}<//>`}</li>`)}</ul>`}
    ${shown && ev[shown] && html`<div class="panel" style="margin: 6px 0"><strong>${shown}: ${ev[shown].title}</strong>
      <pre class="secret" style="user-select: text; max-height: 220px; overflow: auto">${ev[shown].text}</pre></div>`}
    ${a.unknowns.length > 0 && html`<p style="margin-bottom: 2px"><strong>Unknown</strong></p><ul style="margin-top: 0">${a.unknowns.map(u => html`<li>${u}</li>`)}</ul>`}
    ${a.next_checks.length > 0 && html`<p style="margin-bottom: 2px"><strong>Next checks</strong></p><ul style="margin-top: 0">${a.next_checks.map(u => html`<li>${u}</li>`)}</ul>`}
    <p class="muted" style="font-size: 12px">Written by ${ex.model} for ${ex.user}, ${ago(ex.created)} · ${(ex.latency_ms / 1000).toFixed(1)} s ·
      cost ${ex.cost.toFixed(4)} · from the evidence above only; check before acting.</p>
    <div class="row" style="gap: 6px; flex-wrap: wrap">
      ${ex.verdict ? html`<span class="muted">Marked <strong>${ex.verdict}</strong> by ${ex.verdict_by}${ex.verdict_note ? ': ' + ex.verdict_note : ''}</span>`
        : html`<span class="muted">Was it right?</span>
          ${['right', 'partly', 'wrong', 'unhelpful'].map(v => html`<button class=${'small' + (picked === v ? ' primary' : '')}
            onClick=${() => (v === 'right' ? verdict(v) : setPicked(v))}>${v}</button>`)}`}
    </div>
    ${picked && html`<div class="row" style="gap: 6px; margin-top: 6px">
      <input style="flex: 1" maxlength="1000" value=${note} onInput=${e => setNote(e.target.value)} placeholder="What was it really? (optional)" />
      <button class="small primary" onClick=${() => verdict(picked, note)}>Save</button></div>`}`;
}

function Ack({ inc, onClose }) {
  const [comment, setComment] = useState('');
  const [error, setError] = useState(null);
  const save = async () => {
    try { await api(`/api/v1/incidents/${inc.id}/ack`, { method: 'POST', body: { comment } }); onClose(true); } catch (e) { setError(e.message); }
  };
  return html`<${Dialog} title="I'm on it" onClose=${() => onClose(false)}>
    <p>${inc.title}</p>
    <div class="field"><label>A note for the others (optional)</label>
      <input value=${comment} maxlength="500" onInput=${e => setComment(e.target.value)} placeholder="e.g. restarting it, cleaning up /data" /></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><span class="spacer"></span><button onClick=${() => onClose(false)}>Cancel</button>
      <button class="primary" onClick=${save}>Acknowledge</button></div>
  <//>`;
}

function Section({ title, children, right }) {
  return html`<div class="panel" style="margin-bottom: 14px">
    <div class="row" style="margin-bottom: 8px"><h3 style="margin: 0">${title}</h3><span class="spacer"></span>${right}</div>
    ${children}</div>`;
}

export function Home({ me, admin }) {
  const { data: b, error, reload } = useLoad(() => api('/api/v1/briefing'), [], 30000);
  const [history, setHistory] = useState(null); // {id, explain}
  const { data: ai, reload: reloadAI } = useLoad(() => api('/api/v1/ai'), []);
  const pause = paused => api('/api/v1/ai/paused', { method: 'PUT', body: { paused } }).then(reloadAI);
  const [ack, setAck] = useState(null);
  const [declaring, setDeclaring] = useState(false);
  const [showSilenced, setShowSilenced] = useState(false);
  if (!b) return html`<${ErrorBox} error=${error} />${!error && html`<div class="empty">Loading…</div>`}`;

  const cov = b.coverage, s = b.since;
  const loud = b.open.filter(i => !i.silenced), silenced = b.open.filter(i => i.silenced);
  const seen = () => api('/api/v1/briefing/seen', { method: 'POST', body: { event_id: s.latest } }).then(reload);
  const open = (id, explain = false) => setHistory({ id, explain });
  const row = inc => html`<${IncidentRow} key=${inc.id} inc=${inc} admin=${admin} ai=${ai} onAck=${setAck} onOpen=${open} />`;

  // An account from the identity provider is greeted by the full name the
  // provider sent; its user name may be an email or a made-up id.
  const who = b.user === 'admin-token' ? me.user : b.user;
  return html`
    <div class="row" style="margin-bottom: 6px; align-items: baseline">
      <h2 style="margin: 0">${greeting(who === me.user && me.display ? me.display : who)}</h2><span class="spacer"></span>
      <span class="muted">updated ${ago(b.generated)}</span>
    </div>
    <p style="margin: 0 0 14px">
      ${s.after === 0 ? 'Here is where things stand.'
        : s.opened + s.resolved === 0 ? 'Nothing new since you last looked.'
        : html`Since you last looked: <strong>${s.opened}</strong> opened, <strong>${s.resolved}</strong> resolved.`}
      ${s.latest > s.after && html` <button class="small" onClick=${seen}>Mark as seen</button>`}
    </p>
    <${ErrorBox} error=${error} />
    ${cov.sync?.error && html`<div class="error">Incidents are not being updated: ${cov.sync.error}</div>`}
    <div class="row" style="gap: 8px; flex-wrap: wrap; margin-bottom: 14px">
      <${Badge} kind=${!cov.agents ? 'off' : cov.silent.length ? 'warn' : 'ok'}>${cov.reporting} of ${n(cov.agents, 'agent')} reporting<//>
      ${cov.silent.length > 0 && html`<span class="muted">silent: ${cov.silent.join(', ')}</span>`}
      ${cov.rules_failing.length > 0 && html`<a href="#/alerts"><${Badge} kind="bad">${n(cov.rules_failing.length, 'rule')} cannot be evaluated<//></a>`}
      ${cov.silences > 0 && html`<a href="#/alerts"><${Badge}>${n(cov.silences, 'silence')} in effect<//></a>`}
      ${ai?.enabled && html`<span class="spacer"></span>
        <span class="muted" title=${`${ai.provider} ${ai.model}; sends: ${ai.data.join(', ')}`}>AI ${ai.paused ? 'paused' : 'on'}, ${usd(ai.spent_this_month)} of ${usd(ai.monthly_budget)} this month</span>
        ${admin && html`<button class="small" onClick=${() => pause(!ai.paused)}>${ai.paused ? 'Resume' : 'Pause'}</button>`}`}
    </div>

    ${admin && ai?.enabled && html`<${ViewPrompt} ai=${ai} onSpend=${reloadAI} />`}

    <${Section} title="Needs attention" right=${admin && html`<button class="small" onClick=${() => setDeclaring(true)}>Declare incident</button>`}>
      ${loud.length ? loud.map(row) : html`<div class="empty" style="padding: 18px">
        ✓ Nothing needs attention${cov.silent.length ? ` — but ${n(cov.silent.length, 'agent')} ${cov.silent.length === 1 ? 'is' : 'are'} silent, so this may not be the whole picture` : '.'}</div>`}
      ${silenced.length > 0 && html`<p class="muted" style="margin: 10px 0 0">
        <a href="#" onClick=${act(() => setShowSilenced(!showSilenced))}>${showSilenced ? 'Hide' : 'Show'} ${silenced.length} silenced</a></p>
        ${showSilenced && silenced.map(row)}`}
    <//>

    <${VerdictsNeeded} list=${b.need_verdict} onOpen=${open} />

    <${Response} />

    ${(b.coming.items.length > 0 || b.coming.error) && html`<${Section} title="Coming up">
      ${b.coming.error && html`<p class="muted" style="margin-top: 0" title=${b.coming.error}>Some forecasts could not be made: the metric store did not answer.</p>`}
      ${b.coming.items.map(c => html`<div class="row" style="gap: 8px; margin-bottom: 6px">
        <${Badge} kind=${SEVERITY[c.severity] || 'info'}>${c.severity === 'warning' ? 'soon' : 'later'}<//>
        <span>${c.title}</span><span class="spacer"></span>
        ${c.link && html`<a href=${c.link}>open</a>`}
        ${c.query && html`<a href=${'#/explore/metrics?q=' + encodeURIComponent(c.query) + '&last=604800'}>chart</a>`}</div>`)}
    <//>`}

    ${b.spend && html`<${Section} title="AI spend" right=${html`<a href="#/dashboards/ai-costs">AI costs</a>`}>
      <div class="muted" style="margin-bottom: 2px">Last 24 hours</div>
      <div class="row" style="gap: 24px; flex-wrap: wrap">
        <div><strong style="font-size: 20px">${usd(b.spend.billed)}</strong> <span class="muted">billed${b.spend.usual_billed > 0 ? `, usually ${usd(b.spend.usual_billed)} a day` : ''}</span></div>
        ${b.spend.subscription > 0 && html`<div><strong style="font-size: 20px">${usd(b.spend.subscription)}</strong> <span class="muted">of subscription use at API prices, not billed</span></div>`}
        ${b.spend.unpriced > 0 && html`<${Badge} kind="warn">${b.spend.unpriced} models or GPUs without a price<//>`}
      </div>
      ${(b.spend.periods || []).map(p => html`<${SpendPeriod} p=${p} at=${b.spend.at} />`)}
    <//>`}

    ${b.noisy.length > 0 && html`<${Section} title="Alerts that keep coming back">
      <p class="muted" style="margin-top: 0">Fired at least 5 times this week. Worth a look: a longer <code>for</code> or <code>keep_firing_for</code>,
        a different threshold, a fix, or a silence. The history tells which.</p>
      ${b.noisy.map(n => html`<div style="margin-bottom: 4px">
        <a href="#" onClick=${act(() => open(n.incident))}>${n.alertname}</a> on ${n.resource}:
        <strong>${n.firings}</strong> times${n.median_minutes ? `, usually for ${Math.round(n.median_minutes)} min` : ''}</div>`)}
    <//>`}

    ${b.resolved.length > 0 && html`<${Section} title="Resolved in the last 24 hours">
      ${b.resolved.map(r => html`<div class="row" style="gap: 8px; margin-bottom: 4px">
        <${Badge} kind="ok">resolved<//><a href="#" onClick=${act(() => open(r.id))}>${r.title}</a>
        <span class="spacer"></span><span class="muted">${ago(r.resolved_at)}</span></div>`)}
    <//>`}

    ${history && html`<${History} key=${history.id} id=${history.id} explain=${history.explain} admin=${admin} ai=${ai} onOpen=${open}
      onClose=${() => { setHistory(null); reload(); }} />`}
    ${ack && html`<${Ack} inc=${ack} onClose=${done => { setAck(null); if (done) reload(); }} />`}
    ${declaring && html`<${Declare} onClose=${id => { setDeclaring(false); if (id) { reload(); open(id); } }} />`}`;
}
