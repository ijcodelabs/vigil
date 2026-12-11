import { html, useState, api, useLoad, Badge, ErrorBox, fmtNum, fmtUnit } from './lib.js';

// Releases: a service's endpoints in one service.version against another.
// The server does the comparison (GET /api/v1/services/{name}/releases):
// which versions were seen and in what order, each version's numbers from
// its own spans only, and whether a change is beyond noise. This page only
// shows it. Its own component, so the service page's other sections stay
// apart from it.

const VERDICT = { worse: 'bad', mixed: 'warn', better: 'ok', 'no change': 'off', 'not enough data': 'off', new: 'info', gone: 'off' };
const when = iso => new Date(iso).toLocaleString();
const secs = v => (v == null ? '–' : fmtUnit(v, 'seconds'));

// change shows how a value moved, in percent of where it was.
function change(a, b) {
  if (a == null || b == null || !isFinite(a) || !isFinite(b)) return '';
  if (a === 0) return b === 0 ? '' : ' (new)';
  const p = (100 * (b - a)) / a;
  return Math.abs(p) < 0.5 ? '' : ` (${p > 0 ? '+' : ''}${p.toFixed(0)}%)`;
}

// Pair is one measure in both versions, marked when its verdict is not "no change".
function Pair({ a, b, fmt, verdict }) {
  const text = html`${fmt(a)} → ${fmt(b)}<span class="muted">${change(a, b)}</span>`;
  if (verdict === 'worse') return html`<td class="num"><${Badge} kind="bad">${text}<//></td>`;
  if (verdict === 'better') return html`<td class="num"><${Badge} kind="ok">${text}<//></td>`;
  return html`<td class="num">${text}</td>`;
}

function Row({ r, label }) {
  const A = r.a || {}, B = r.b || {};
  const pct = v => (v == null ? '–' : v.toFixed(v > 0 && v < 1 ? 2 : 1) + '%');
  const rate = v => (v == null ? '–' : fmtUnit(v, 'ops/s'));
  return html`<tr>
    <td class="mono">${label || r.name}${r.kind && r.kind !== 'server' && html` <span class="muted">${r.kind}</span>`}</td>
    <td class="num">${fmtNum(Math.round(A.requests || 0))} → ${fmtNum(Math.round(B.requests || 0))}</td>
    <${Pair} a=${A.rate} b=${B.rate} fmt=${rate} />
    <${Pair} a=${A.error_pct} b=${B.error_pct} fmt=${pct} verdict=${r.errors} />
    <${Pair} a=${A.p50} b=${B.p50} fmt=${secs} verdict=${r.p50} />
    <${Pair} a=${A.p95} b=${B.p95} fmt=${secs} verdict=${r.p95} />
    <td title=${r.why || ''}>${r.verdict === 'not enough data'
      ? html`<span class="muted">too few requests</span>`
      : html`<${Badge} kind=${VERDICT[r.verdict] || 'off'}>${r.verdict}<//>`}
      ${r.why && r.verdict !== 'not enough data' && html` <span class="muted">${r.why}</span>`}</td></tr>`;
}

export function Releases({ name, range, win }) {
  const [pick, setPick] = useState({ a: '', b: '' });
  const { data, error } = useLoad(async () => {
    const [from, to] = win();
    const p = new URLSearchParams({ from: Math.floor(from), to: Math.ceil(to) });
    if (pick.a) p.set('a', pick.a);
    if (pick.b) p.set('b', pick.b);
    return api(`/api/v1/services/${encodeURIComponent(name)}/releases?${p}`);
  }, [name, range, pick.a, pick.b], 60000);

  const head = html`<h2 class="section">Releases</h2>`;
  if (error) return html`${head}<${ErrorBox} error=${error} />`;
  if (!data) return html`${head}<div class="panel empty">Loading…</div>`;
  if (data.versions.length === 0) return html`${head}<div class="panel empty">No request in this time carries a version.
    Set <code>service.version</code> in the service's resource attributes (for example
    <code>OTEL_RESOURCE_ATTRIBUTES=service.version=1.4.2</code>) to compare releases. <a href="/docs/apm#releases">How it works</a></div>`;
  const choose = (side, v) => setPick(p => ({ ...p, [side]: v }));
  const choice = side => html`<select aria-label=${side === 'b' ? 'Version to look at' : 'Version to compare with'} value=${data[side] || ''}
    onChange=${e => choose(side, e.target.value)}>
    ${!data[side] && html`<option value="">–</option>`}
    ${data.versions.filter(v => !v.other).slice().reverse().map(v => html`<option value=${v.version}>${v.version}</option>`)}</select>`;
  return html`${head}
    <div class="panel flush"><table>
      <thead><tr><th>Version</th><th>First seen</th><th>Last seen</th><th style="text-align: right">Requests</th><th style="text-align: right">Failed</th><th></th></tr></thead>
      <tbody>${data.versions.slice().reverse().map(v => html`<tr>
        <td class="mono">${v.version}${v.other && html` <span class="muted" title="More versions than the agent counts at a time; these are lumped together">(several)</span>`}</td>
        <td>${v.before_window ? html`<span class="muted" title=${when(v.first_seen)}>before this range</span>` : when(v.first_seen)}</td>
        <td>${when(v.last_seen)}</td>
        <td class="num">${fmtNum(Math.round(v.requests))}</td>
        <td class="num">${v.requests > 0 ? ((100 * v.errors) / v.requests).toFixed(1) + '%' : '–'}</td>
        <td>${v.version === data.b ? html`<${Badge} kind="info">compared<//>` : v.version === data.a ? html`<${Badge} kind="off">baseline<//>` : ''}</td></tr>`)}
      </tbody></table></div>
    ${data.unversioned > 0 && html`<p class="muted">${fmtNum(Math.round(data.unversioned))} requests in this time came without a version and are in none.</p>`}
    ${data.versions.length > 1 && html`
      <div class="row" style="margin: 10px 0">
        <span>Compare</span>${choice('b')}<span>with</span>${choice('a')}
        ${data.verdict && html`<${Badge} kind=${VERDICT[data.verdict] || 'off'}>${data.verdict}<//>`}
        ${(pick.a || pick.b) && html`<button class="small" onClick=${() => setPick({ a: '', b: '' })}>Newest against the one before</button>`}
      </div>
      ${data.total && html`<div class="panel flush"><table>
        <thead><tr><th>Endpoint</th><th style="text-align: right">Requests</th><th style="text-align: right">Per second</th><th style="text-align: right">Failed</th>
          <th style="text-align: right">Median</th><th style="text-align: right">95th percentile</th><th>Change</th></tr></thead>
        <tbody>
          <${Row} r=${data.total} label="All endpoints" />
          ${data.endpoints.map(r => html`<${Row} r=${r} />`)}
        </tbody></table></div>
        <p class="muted">Each version's numbers come only from its own requests, so versions running side by side compare fairly.
          Per second is over the time each version was seen. Marked when the change is beyond noise; endpoints with fewer than
          ${data.min_requests} requests in either version get no verdict. <a href="/docs/apm#releases">How it is judged</a></p>`}`}
    ${data.limits.length > 0 && data.a && html`<details class="muted"><summary>Limits</summary><ul>${data.limits.map(l => html`<li>${l}</li>`)}</ul></details>`}
    ${!data.a && data.limits.length > 0 && html`<p class="muted">${data.limits.join('. ')}.</p>`}`;
}
