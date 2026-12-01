import { html, useState, api, useLoad, Badge, ErrorBox, Dialog } from './lib.js';

// On-call: rotations of this server's users, overrides, who is on call now
// and next. A tab of the Alerts page. Admins make schedules and can put
// anyone on call; everyone can take a shift over for themselves.

const DAYS = [['mon', 'Mon'], ['tue', 'Tue'], ['wed', 'Wed'], ['thu', 'Thu'], ['fri', 'Fri'], ['sat', 'Sat'], ['sun', 'Sun']];
const when = iso => new Date(iso).toLocaleString([], { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
const toLocal = d => { d = new Date(d); d.setMinutes(d.getMinutes() - d.getTimezoneOffset()); return d.toISOString().slice(0, 16); };
const today = () => toLocal(new Date()).slice(0, 10);

function rotation(l) {
  const every = l.rotation === 'hours' ? `every ${l.hours} h` : l.rotation;
  const days = l.days?.length ? ` · only ${DAYS.filter(([d]) => l.days.includes(d)).map(([, x]) => x).join(', ')}` : '';
  return `${l.users.join(' → ')} · ${every}, handoff ${l.handoff} from ${l.start}${days}`;
}

export function Oncall({ admin }) {
  const { data, error, reload } = useLoad(() => api('/api/v1/oncall'), [], 60000);
  const [editing, setEditing] = useState(null);
  const [overriding, setOverriding] = useState(null);
  const remove = async sc => {
    if (!confirm(`Delete the schedule “${sc.title}”? Its alerts no longer name anyone on call.`)) return;
    try { await api(`/api/v1/oncall/${sc.name}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  const dropOverride = async (sc, o) => {
    if (!confirm(`Remove ${o.user}'s override (${when(o.start)} – ${when(o.end)})?`)) return;
    try { await api(`/api/v1/oncall/${sc.name}/overrides/${o.id}`, { method: 'DELETE' }); reload(); } catch (e) { alert(e.message); }
  };
  const schedules = data?.schedules || [];
  const reach = u => (data?.reachable || {})[u] || [];
  return html`
    ${data && html`<${MyContacts} me=${data.me} admin=${admin} users=${data.users} onSaved=${reload} />`}
    <div class="row" style="margin-bottom: 14px">
      <span class="muted">Who is on call: alerts a schedule covers name that person (annotation <code>oncall</code>), for your message templates.</span>
      <span class="spacer"></span>
      ${admin && html`<button class="primary" onClick=${() => setEditing({})}>New schedule</button>`}
    </div>
    <${ErrorBox} error=${error} />
    ${!data ? html`<div class="panel"><div class="empty">Loading…</div></div>` : schedules.length === 0
      ? html`<div class="panel"><div class="empty">No on-call schedules.${admin ? ' “New schedule” sets up a rotation of this server\'s users.' : ''}</div></div>`
      : schedules.map(sc => html`<div class="panel" style="margin-bottom: 14px">
        <div class="row">
          <h3 style="margin: 0">${sc.title}</h3>
          <span class="muted">${sc.matchers?.length ? sc.matchers.map(m => html`<span class="chip">${m}</span>`) : 'all alerts'}</span>
          ${sc.page ? html`<${Badge} kind="info">pages on ${sc.page === 'critical' ? 'critical' : 'warning and critical'}<//>` : html`<span class="muted" style="font-size: 12.5px">no paging</span>`}
          ${sc.escalation && html`<span class="muted" style="font-size: 12.5px">escalates after ${sc.escalation.after} min to
            ${[...(sc.escalation.users || []), ...(sc.escalation.schedule ? [`on call on ${sc.escalation.schedule}`] : [])].join(', ')}${sc.escalation.repeat ? `, ${sc.escalation.repeat}× more` : ''}</span>`}
          <span class="spacer"></span>
          <button class="small" onClick=${() => setOverriding(sc)}>${admin ? 'Override…' : 'Take over…'}</button>
          ${admin && html`<button class="small" onClick=${() => setEditing(sc)}>Edit</button>
            <button class="small danger" onClick=${() => remove(sc)}>Delete</button>`}
        </div>
        <div class="row" style="margin: 12px 0; gap: 28px; flex-wrap: wrap">
          <div><div class="muted" style="font-size: 12px">On call now</div>
            ${sc.now.user ? html`<strong style="font-size: 17px">${sc.now.user}</strong>
              ${sc.now.user === data.me && html` <${Badge} kind="info">you<//>`}
              <span class="muted"> until ${when(sc.now.end)}${sc.now.layer === 'override' ? ' (override)' : ''}</span>
              ${sc.page && reach(sc.now.user).length === 0 && html`<div class="error-text" style="font-size: 12.5px">${sc.now.user} has no contact method: pages cannot reach them</div>`}`
              : html`<${Badge} kind="bad">nobody<//>`}</div>
          ${sc.next && html`<div><div class="muted" style="font-size: 12px">Next</div>
            <strong>${sc.next.user || 'nobody'}</strong> <span class="muted">from ${when(sc.next.start)}</span></div>`}
          <div class="muted" style="font-size: 12.5px">${sc.tz || 'UTC'}</div>
        </div>
        ${sc.layers.map((l, i) => html`<div class="muted" style="font-size: 12.5px">${l.name || `Layer ${i + 1}`}: ${rotation(l)}</div>`)}
        <details style="margin-top: 10px"><summary style="cursor: pointer">Next 14 days</summary>
          <table style="margin-top: 6px"><tbody>${sc.shifts.map(s => html`<tr>
            <td style="white-space: nowrap">${when(s.start)} – ${when(s.end)}</td>
            <td><strong>${s.user || html`<span class="muted">nobody</span>`}</strong></td>
            <td class="muted">${s.layer}</td></tr>`)}</tbody></table></details>
        ${sc.overrides.length > 0 && html`<div style="margin-top: 10px">
          <div class="muted" style="font-size: 12px">Overrides</div>
          ${sc.overrides.map(o => html`<div class="row" style="font-size: 13px; margin-top: 4px">
            <span><strong>${o.user}</strong> ${when(o.start)} – ${when(o.end)}${o.note && html` <span class="muted">· ${o.note}</span>`}
              <span class="muted"> · by ${o.by}</span></span>
            ${(admin || o.user === data.me || o.by === data.me) && html`<button class="small" onClick=${() => dropOverride(sc, o)}>Remove</button>`}
          </div>`)}</div>`}
      </div>`)}
    ${data && html`<${RecentPages} />`}
    ${editing && html`<${ScheduleForm} schedule=${editing} users=${data?.users || []} schedules=${schedules} onClose=${() => { setEditing(null); reload(); }} />`}
    ${overriding && html`<${OverrideForm} schedule=${overriding} admin=${admin} me=${data?.me} users=${data?.users || []}
      onClose=${() => { setOverriding(null); reload(); }} />`}`;
}

const blankLayer = () => ({ name: '', users: [], rotation: 'weekly', hours: 12, start: today(), handoff: '09:00', days: [] });

function ScheduleForm({ schedule: sc, users, schedules, onClose }) {
  const others = (schedules || []).map(x => x.name).filter(n => n !== sc.name);
  const isNew = !sc.name;
  const [name, setName] = useState(sc.name || '');
  const [title, setTitle] = useState(sc.title || '');
  const [tz, setTz] = useState(sc.tz || Intl.DateTimeFormat().resolvedOptions().timeZone);
  const [matchers, setMatchers] = useState((sc.matchers || []).join('\n'));
  const [page, setPage] = useState(sc.page || '');
  const [esc, setEsc] = useState(sc.escalation ? { users: [], schedule: '', repeat: 0, ...sc.escalation } : null);
  const [layers, setLayers] = useState(sc.layers?.length ? sc.layers.map(l => ({ ...blankLayer(), ...l, days: l.days || [] })) : [blankLayer()]);
  const [error, setError] = useState(null);
  const setLayer = (i, k, v) => setLayers(ls => ls.map((l, j) => j === i ? { ...l, [k]: v } : l));
  const toggle = (list, v) => list.includes(v) ? list.filter(x => x !== v) : [...list, v];
  const submit = async e => {
    e.preventDefault(); setError(null);
    const escalation = page && esc ? { ...esc, after: Number(esc.after) || 15, repeat: Number(esc.repeat) || 0 } : undefined;
    const body = { title: title.trim(), tz: tz.trim(), page, escalation, matchers: matchers.split('\n').map(l => l.trim()).filter(Boolean),
      layers: layers.map(l => ({ ...l, hours: Number(l.hours) || 0 })) };
    try { await api(`/api/v1/oncall/${encodeURIComponent(name.trim())}`, { method: 'PUT', body }); onClose(); }
    catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title=${isNew ? 'New on-call schedule' : `Change ${sc.title}`} wide onClose=${onClose}><form onSubmit=${submit}>
    <div class="row" style="gap: 12px; align-items: flex-start">
      ${isNew && html`<div class="field" style="flex: 1"><label>Name</label>
        <input required pattern="[a-z0-9][a-z0-9_.\\-]{0,62}" placeholder="ops" value=${name} onInput=${e => setName(e.target.value)} /></div>`}
      <div class="field" style="flex: 2"><label>Title</label><input placeholder="Operations" value=${title} onInput=${e => setTitle(e.target.value)} /></div>
      <div class="field" style="flex: 1.5"><label>Time zone</label><input required value=${tz} onInput=${e => setTz(e.target.value)} /></div>
    </div>
    <div class="field"><label>For alerts whose labels match all of these <span class="muted">(one per line; empty: every alert)</span></label>
      <textarea rows="2" spellcheck="false" placeholder="team=shop" value=${matchers} onInput=${e => setMatchers(e.target.value)}></textarea></div>
    <div class="field"><label>Page the person on call</label>
      <select value=${page} onChange=${e => setPage(e.target.value)}>
        <option value="">no: only name them on the alerts</option>
        <option value="critical">for critical alerts</option>
        <option value="warning">for warnings and critical alerts</option></select>
      <div class="muted" style="font-size: 12.5px">Once per alert, by email and Telegram as each person set them; alerts already firing when you switch it on do not page.</div></div>
    ${page && html`<div class="field"><label style="margin: 0"><input type="checkbox" checked=${!!esc}
        onChange=${e => setEsc(e.target.checked ? { after: 15, users: [], schedule: '', repeat: 0 } : null)} /> Escalate when nobody says “I'm on it”</label>
      ${esc && html`<div class="panel" style="margin: 6px 0 0; padding: 10px 12px">
        <div class="row" style="gap: 12px; align-items: flex-end; flex-wrap: wrap">
          <div class="field" style="margin: 0"><label>After (minutes)</label>
            <input type="number" min="1" max="1440" style="width: 90px" value=${esc.after} onInput=${e => setEsc({ ...esc, after: e.target.value })} /></div>
          <div class="field" style="margin: 0"><label>And again</label>
            <select value=${esc.repeat} onChange=${e => setEsc({ ...esc, repeat: Number(e.target.value) })}>
              ${[0, 1, 2, 3, 4, 5].map(n => html`<option value=${n}>${n === 0 ? 'no' : `${n}× more`}</option>`)}</select></div>
          <div class="field" style="margin: 0"><label>Whoever is on call on</label>
            <select value=${esc.schedule} onChange=${e => setEsc({ ...esc, schedule: e.target.value })}>
              <option value="">no schedule</option>
              ${others.map(n => html`<option value=${n}>${n}</option>`)}</select></div>
        </div>
        <div class="field" style="margin: 8px 0 0"><label>And these people</label>
          <div class="row" style="flex-wrap: wrap">${users.map(u => html`<label style="margin: 0">
            <input type="checkbox" checked=${esc.users.includes(u)} onChange=${() => setEsc({ ...esc, users: toggle(esc.users, u) })} /> ${u}</label>`)}</div></div>
        <div class="muted" style="font-size: 12.5px; margin-top: 6px">The acknowledge link also gets an Escalate button that pages them at once.</div>
      </div>`}</div>`}
    ${users.length === 0 && html`<div class="error">This server has no user accounts yet: add them on the Users page first.</div>`}
    ${layers.map((l, i) => html`<div class="panel" style="margin: 0 0 10px; padding: 10px 12px">
      <div class="row"><strong>${i === layers.length - 1 && layers.length > 1 ? 'Top layer' : `Layer ${i + 1}`}</strong>
        <input style="max-width: 200px" placeholder="name (optional)" value=${l.name} onInput=${e => setLayer(i, 'name', e.target.value)} />
        <span class="spacer"></span>
        ${layers.length > 1 && html`<button type="button" class="small danger" onClick=${() => setLayers(ls => ls.filter((_, j) => j !== i))}>Remove</button>`}</div>
      <div class="field" style="margin-top: 8px"><label>People, in turn <span class="muted">(click in the order they take shifts)</span></label>
        <div class="row" style="flex-wrap: wrap">${users.map(u => html`<label style="margin: 0">
          <input type="checkbox" checked=${l.users.includes(u)} onChange=${() => setLayer(i, 'users', toggle(l.users, u))} /> ${u}
          ${l.users.includes(u) && html`<span class="muted">(${l.users.indexOf(u) + 1})</span>`}</label>`)}</div></div>
      <div class="row" style="gap: 12px; align-items: flex-start">
        <div class="field" style="flex: 1"><label>Rotation</label>
          <select value=${l.rotation} onChange=${e => setLayer(i, 'rotation', e.target.value)}>
            <option value="daily">daily</option><option value="weekly">weekly</option><option value="hours">every N hours</option></select></div>
        ${l.rotation === 'hours' && html`<div class="field" style="flex: 0.7"><label>Hours</label>
          <input type="number" min="1" max="672" value=${l.hours} onInput=${e => setLayer(i, 'hours', e.target.value)} /></div>`}
        <div class="field" style="flex: 1"><label>First shift</label><input type="date" required value=${l.start} onInput=${e => setLayer(i, 'start', e.target.value)} /></div>
        <div class="field" style="flex: 0.8"><label>Handoff</label><input type="time" required value=${l.handoff} onInput=${e => setLayer(i, 'handoff', e.target.value)} /></div>
      </div>
      <div class="field" style="margin-bottom: 0"><label>Only shifts starting on <span class="muted">(none: every day)</span></label>
        <div class="row">${DAYS.map(([d, x]) => html`<label style="margin: 0">
          <input type="checkbox" checked=${l.days.includes(d)} onChange=${() => setLayer(i, 'days', toggle(l.days, d))} /> ${x}</label>`)}</div></div>
    </div>`)}
    <div class="row" style="margin-bottom: 10px"><button type="button" class="small" onClick=${() => setLayers(ls => [...ls, blankLayer()])}>Add a layer</button>
      <span class="muted" style="font-size: 12.5px">A higher layer wins where it has someone: a weekend layer over a weekday one.</span></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">${isNew ? 'Create' : 'Save'}</button></div>
  </form><//>`;
}

function OverrideForm({ schedule: sc, admin, me, users, onClose }) {
  const now = new Date();
  const [user, setUser] = useState(admin ? (users.includes(me) ? me : users[0] || '') : me);
  const [start, setStart] = useState(toLocal(now));
  const [end, setEnd] = useState(toLocal(new Date(now.getTime() + 4 * 3600e3)));
  const [note, setNote] = useState('');
  const [error, setError] = useState(null);
  const submit = async e => {
    e.preventDefault(); setError(null);
    try {
      await api(`/api/v1/oncall/${sc.name}/overrides`, { method: 'POST',
        body: { user, start: new Date(start).toISOString(), end: new Date(end).toISOString(), note: note.trim() } });
      onClose();
    } catch (err) { setError(err.message); }
  };
  return html`<${Dialog} title=${admin ? `Override: ${sc.title}` : `Take over: ${sc.title}`} onClose=${onClose}><form onSubmit=${submit}>
    ${admin ? html`<div class="field"><label>Who</label><select value=${user} onChange=${e => setUser(e.target.value)}>
        ${users.map(u => html`<option value=${u}>${u}</option>`)}</select></div>`
      : html`<p class="muted" style="margin-top: 0">You (${me}) are on call for this stretch, whatever the rotation says.</p>`}
    <div class="row">
      <div class="field" style="flex: 1"><label>From</label><input type="datetime-local" required value=${start} onInput=${e => setStart(e.target.value)} /></div>
      <div class="field" style="flex: 1"><label>Until</label><input type="datetime-local" required value=${end} onInput=${e => setEnd(e.target.value)} /></div>
    </div>
    <div class="field"><label>Note <span class="muted">(optional)</span></label><input value=${note} onInput=${e => setNote(e.target.value)} placeholder="swapped with ana" /></div>
    <${ErrorBox} error=${error} />
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary">Save</button></div>
  </form><//>`;
}

// MyContacts: how you are reached when you are paged; admins also set
// other people's.
function MyContacts({ me, admin, users, onSaved }) {
  const { data, reload } = useLoad(() => api('/api/v1/oncall/contacts'));
  const [who, setWho] = useState(me);
  const [form, setForm] = useState(null);
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);
  const cur = form || (data && data[who]) || {};
  const set = k => e => setForm({ ...cur, [k]: e.target.value });
  const save = async e => {
    e.preventDefault(); setMsg(null);
    try { await api(`/api/v1/oncall/contacts/${encodeURIComponent(who)}`, { method: 'PUT', body: { email: cur.email || '', telegram: cur.telegram || '' } });
      setForm(null); setMsg({ ok: 'Saved.' }); reload(); onSaved(); }
    catch (err) { setMsg({ error: err.message }); }
  };
  const test = async () => {
    setBusy(true); setMsg(null);
    try { const r = await api('/api/v1/oncall/contacts/test', { method: 'POST' }); setMsg(r.ok ? { ok: 'Sent: ' + r.result } : { error: r.result }); }
    catch (err) { setMsg({ error: err.message }); }
    setBusy(false);
  };
  const canPick = admin && users.length > 0;
  return html`<div class="panel" style="margin-bottom: 14px">
    <form class="row" style="gap: 10px; flex-wrap: wrap; align-items: flex-end" onSubmit=${save}>
      <div><div class="muted" style="font-size: 12px">How ${who === me ? 'you are' : who + ' is'} paged</div>
        ${canPick ? html`<select value=${who} onChange=${e => { setWho(e.target.value); setForm(null); setMsg(null); }}>
          ${[...new Set([me, ...users])].filter(u => users.includes(u)).map(u => html`<option value=${u}>${u === me ? `${u} (you)` : u}</option>`)}</select>`
          : html`<strong>${me}</strong>`}</div>
      <div style="flex: 1; min-width: 200px"><div class="muted" style="font-size: 12px">Email</div>
        <input type="email" placeholder="you@example.com" value=${cur.email || ''} onInput=${set('email')} /></div>
      <div style="flex: 0.6; min-width: 140px"><div class="muted" style="font-size: 12px">Telegram chat id</div>
        <input inputmode="numeric" placeholder="123456789" value=${cur.telegram || ''} onInput=${set('telegram')} /></div>
      <button>Save</button>
      ${who === me && html`<button type="button" disabled=${busy} onClick=${test}>${busy ? 'Sending…' : 'Send me a test page'}</button>`}
    </form>
    ${msg && html`<div style="margin-top: 8px; font-size: 13px">${msg.ok ? html`<span class="muted">${msg.ok}</span>` : html`<span class="error-text">${msg.error}</span>`}</div>`}
    <div class="muted" style="font-size: 12px; margin-top: 6px">Email goes through the Email settings; Telegram through the bot whose token is under Secrets.
      Your chat id: write to the bot, then open its getUpdates.</div>
  </div>`;
}

function RecentPages() {
  const { data, error } = useLoad(() => api('/api/v1/oncall/pages'), [], 60000);
  if (error) return html`<${ErrorBox} error=${error} />`;
  return html`<h2 class="section" style="margin-top: 22px">Recent pages</h2>
    <div class="panel flush">${!data ? html`<div class="empty">Loading…</div>` : data.length === 0
      ? html`<div class="empty">Nobody has been paged yet.</div>` : html`<table>
      <thead><tr><th>When</th><th>Alert</th><th>Paged</th><th>How it went</th></tr></thead>
      <tbody>${data.slice(0, 30).map(p => html`<tr>
        <td style="white-space: nowrap">${when(p.sent)}</td>
        <td><strong>${p.alert}</strong> <span class="muted">${p.severity}</span>${p.summary && html`<div class="muted" style="font-size: 12.5px">${p.summary}</div>`}</td>
        <td>${p.user || html`<span class="muted">nobody on call</span>`} <span class="muted">(${p.schedule})</span></td>
        <td>${p.ok ? html`<${Badge} kind="ok">delivered<//>` : html`<${Badge} kind="bad">not delivered<//>`} <span class="muted" style="font-size: 12.5px">${p.result}</span></td>
      </tr>`)}</tbody></table>`}</div>`;
}
