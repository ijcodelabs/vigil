import { html, useState, useEffect, api, useLoad, setParams, Badge, ErrorBox, ago } from './lib.js';

// Errors: error lines (and failed spans with an exception) grouped into
// issues by the server's scan (internal/server/errors.go). A list with
// filters, and one issue with its example and counts. Admins resolve,
// ignore and reopen; a resolved issue that comes back opens again as a
// regression and raises an alert.

const STATUS = { open: 'bad', resolved: 'ok', ignored: 'off' };

export function Errors({ route, admin }) {
  const id = route.parts[1];
  if (id) return html`<${IssueView} key=${id} id=${id} admin=${admin} />`;
  return html`<${IssueList} params=${route.params} />`;
}

// Spark draws counts as small bars, scaled to their own largest.
function Spark({ values, width = 120, height = 22, label }) {
  const top = Math.max(1, ...values);
  const w = width / values.length;
  return html`<svg width=${width} height=${height} role="img" aria-label=${label || 'counts'} style="display: block">
    ${values.map((v, i) => v > 0 && html`<rect x=${i * w + 0.5} y=${height - Math.max(1.5, (v / top) * height)} width=${Math.max(1, w - 1)}
      height=${Math.max(1.5, (v / top) * height)} fill="var(--bad)" opacity="0.8"><title>${v}</title></rect>`)}
    <line x1="0" x2=${width} y1=${height - 0.5} y2=${height - 0.5} stroke="var(--border)" /></svg>`;
}

function IssueList({ params }) {
  const [status, setStatus] = useState(params.get('status') || 'open');
  const [service, setService] = useState(params.get('service') || '');
  const [text, setText] = useState(params.get('q') || '');
  const [sort, setSort] = useState(params.get('sort') || 'last_seen');
  useEffect(() => {
    setParams(['errors'], Object.fromEntries(Object.entries({ status: status === 'open' ? '' : status, service, q: text,
      sort: sort === 'last_seen' ? '' : sort }).filter(([, v]) => v)));
  }, [status, service, text, sort]);
  const query = new URLSearchParams({ status, sort, ...(service ? { service } : {}), ...(text ? { q: text } : {}) });
  const { data, error } = useLoad(() => api('/api/v1/errors?' + query), [query.toString()], 30000);
  const scan = data?.scan;
  return html`
    <div class="head"><h1>Errors</h1><span class="spacer"></span>
      <a class="btn" href="/docs/errors" target="_blank" rel="noopener">Help</a></div>
    <div class="row" style="margin-bottom: 14px">
      <select value=${status} onChange=${e => setStatus(e.target.value)} aria-label="Status">
        ${[['open', 'Open'], ['resolved', 'Resolved'], ['ignored', 'Ignored'], ['all', 'All']].map(([v, l]) => html`<option value=${v}>${l}</option>`)}</select>
      <select value=${service} onChange=${e => setService(e.target.value)} aria-label="Service">
        <option value="">Every service</option>
        ${(data?.services || []).map(s => html`<option value=${s}>${s}</option>`)}</select>
      <input type="search" placeholder="Search titles" value=${text} onInput=${e => setText(e.target.value)} style="min-width: 220px" />
      <select value=${sort} onChange=${e => setSort(e.target.value)} aria-label="Sort">
        <option value="last_seen">Last seen</option><option value="count">Most often</option><option value="first_seen">Newest</option></select>
    </div>
    <${ErrorBox} error=${error} />
    ${scan && !scan.enabled && html`<div class="notice">Error tracking is off on this server (<code>error_tracking.enabled: false</code>).</div>`}
    ${scan?.error && html`<${ErrorBox} error=${'The last scan failed: ' + scan.error} />`}
    <div class="panel flush">${!data ? html`<div class="empty">Loading…</div>` : data.issues.length === 0
      ? html`<div class="empty">${status === 'open' && !service && !text
        ? 'No open issues. Lines with level error, fatal or critical (and panics, tracebacks and stack traces without a level) show up here within a few minutes.'
        : 'No issues match.'}</div>` : html`<table>
      <thead><tr><th>Issue</th><th>Service</th><th>Last 24 h</th><th style="text-align: right">Count</th><th>First seen</th><th>Last seen</th></tr></thead>
      <tbody>${data.issues.map(i => html`<tr class="click" onClick=${() => { location.hash = '#/errors/' + i.id; }}>
        <td><strong>${i.title}</strong>
          <div class="row" style="gap: 6px; margin-top: 3px">
            ${i.regression ? html`<${Badge} kind="bad">came back<//>` : i.status !== 'open' && html`<${Badge} kind=${STATUS[i.status]}>${i.status}<//>`}
            ${Date.now() - new Date(i.first_seen) < 86400e3 && html`<${Badge} kind="warn">new<//>`}
            ${i.first_release && html`<span class="muted" style="font-size: 12px">since ${i.first_release}</span>`}
            ${i.origin === 'traces' && html`<span class="muted" style="font-size: 12px">from spans</span>`}</div></td>
        <td>${i.service}</td>
        <td><${Spark} values=${i.hours || []} label="errors per hour, last 24 hours" /></td>
        <td class="num">${i.count.toLocaleString()}</td>
        <td title=${new Date(i.first_seen).toLocaleString()}>${ago(i.first_seen)}</td>
        <td title=${new Date(i.last_seen).toLocaleString()}>${ago(i.last_seen)}</td>
      </tr>`)}</tbody></table>`}</div>
    ${scan && html`<p class="muted" style="font-size: 12.5px">Read every minute from ${scan.origins.join(' and ')}${scan.last_run ? `, last ${ago(scan.last_run)}` : ''}.
      ${scan.skipped > 0 && ` ${scan.skipped.toLocaleString()} lines passed over in bursts since the server started (error_tracking.max_lines).`}
      ${scan.overflow > 0 && ` ${scan.overflow.toLocaleString()} errors not kept: the issue limit is reached.`}</p>`}`;
}

function IssueView({ id, admin }) {
  const { data, error, reload } = useLoad(() => api(`/api/v1/errors/${id}`), [id], 30000);
  const [busy, setBusy] = useState(null);
  const [failed, setFailed] = useState(null);
  const set = async status => {
    setBusy(status); setFailed(null);
    try { await api(`/api/v1/errors/${id}/status`, { method: 'POST', body: { status } }); await reload(); } catch (e) { setFailed(e.message); }
    setBusy(null);
  };
  if (error) return html`<${ErrorBox} error=${error} />`;
  if (!data) return html`<div class="empty">Loading…</div>`;
  const i = data.issue;
  const back = html`<a href="#/errors">← Errors</a>`;
  const explore = i.origin === 'traces'
    ? `#/services/${encodeURIComponent(i.service)}`
    : `#/explore/logs?q=${encodeURIComponent(i.query)}&last=${Math.min(14 * 86400, Math.max(3600, Math.ceil((Date.now() - new Date(i.first_seen)) / 1000) + 600))}`;
  return html`
    <p style="margin: 0 0 8px">${back}</p>
    <div class="head"><h1 style="word-break: break-word">${i.title}</h1></div>
    <div class="row" style="margin-bottom: 14px">
      <${Badge} kind=${STATUS[i.status]}>${i.status}<//>
      ${i.regression && html`<${Badge} kind="bad">came back after it was resolved<//>`}
      <span class="muted">${i.service_field ? `${i.service_field} ` : ''}<strong>${i.service}</strong>${i.lang ? ` · ${i.lang}` : ''}${i.origin === 'traces' ? ' · from spans' : ''}</span>
      <span class="spacer"></span>
      <a class="btn" href=${explore}>${i.origin === 'traces' ? 'The service' : 'Its lines in Explore'}</a>
      ${admin && html`
        ${i.status !== 'resolved' && html`<button class="primary" disabled=${busy} onClick=${() => set('resolved')}
          title="Done: if it is seen again, it opens again and alerts">Resolve</button>`}
        ${i.status !== 'ignored' && html`<button disabled=${busy} onClick=${() => set('ignored')} title="Keep counting, never alert">Ignore</button>`}
        ${i.status !== 'open' && html`<button disabled=${busy} onClick=${() => set('open')}>Reopen</button>`}`}
    </div>
    <${ErrorBox} error=${failed} />
    <div class="panel">
      <table><tbody>
        <tr><th style="width: 160px">Count</th><td>${i.count.toLocaleString()}</td></tr>
        <tr><th>First seen</th><td>${new Date(i.first_seen).toLocaleString()} <span class="muted">(${ago(i.first_seen)})</span>${i.first_release && ` in ${i.first_release}`}</td></tr>
        <tr><th>Last seen</th><td>${new Date(i.last_seen).toLocaleString()} <span class="muted">(${ago(i.last_seen)})</span>${i.last_release && ` in ${i.last_release}`}${i.example_agent && html` <span class="muted">on ${i.example_agent}</span>`}</td></tr>
        ${i.status_at && html`<tr><th>${i.status === 'open' ? 'Opened' : i.status === 'resolved' ? 'Resolved' : 'Ignored'}</th>
          <td>${new Date(i.status_at).toLocaleString()}${i.status_by ? ` by ${i.status_by}` : i.regression ? ' by vigil, when it came back' : ''}</td></tr>`}
        ${i.regressions > 0 && html`<tr><th>Came back</th><td>${i.regressions} time${i.regressions > 1 ? 's' : ''}</td></tr>`}
        ${i.type && html`<tr><th>Type</th><td class="mono">${i.type}</td></tr>`}
        <tr><th>Fingerprint</th><td class="mono">${i.fingerprint}</td></tr>
      </tbody></table>
    </div>
    <div class="row" style="align-items: flex-start; gap: 24px; margin: 14px 0">
      <div><div class="muted" style="font-size: 12.5px; margin-bottom: 4px">Last 48 hours, by hour</div>
        <${Spark} values=${data.hours.map(p => p.n)} width=${336} height=${48} label="errors per hour, last 48 hours" /></div>
      <div><div class="muted" style="font-size: 12.5px; margin-bottom: 4px">Last 14 days, by day</div>
        <${Spark} values=${data.days.map(p => p.n)} width=${196} height=${48} label="errors per day, last 14 days" /></div>
    </div>
    <h2>Last example</h2>
    <pre class="panel mono" style="white-space: pre-wrap; word-break: break-word; max-height: 480px; overflow: auto">${i.example}</pre>`;
}
