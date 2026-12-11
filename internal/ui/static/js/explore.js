import { html, useState, useEffect, useRef, api, useLoad, setParams, Tabs, ErrorBox, Dialog, fmtNum, fmtUnit } from './lib.js';
import { Preview, Answer } from './home.js';
import { entityOfField, entityHref } from './security.js';
import uPlot from '../vendor/uPlot.esm.js';
import { QueryTools, remember } from './saved.js';
import { TimeRange, RANGES } from './timerange.js';
import { traceModel, Waterfall } from './services.js';

export { RANGES }; // from timerange.js; dashboards and sessions take it from here
export const REFRESH = [['Off', 0], ['5s', 5], ['10s', 10], ['30s', 30], ['1m', 60]];
export const COLORS = ['#5794f2', '#73bf69', '#f2cc0c', '#ff7383', '#b877d9', '#ff9830', '#4ec9c0', '#e06bb0', '#8ab8ff', '#96d98d', '#ffcb7d', '#c4a2e8'];
const MAX_SERIES = 60;

export function Explore({ route, me, admin }) {
  const tab = ['logs', 'volume', 'file'].includes(route.parts[1]) ? route.parts[1] : 'metrics';
  return html`
    <div class="head"><h1>Explore</h1><span class="spacer"></span>
      <a class="btn" href="/docs/explore" target="_blank" rel="noopener" title="How to use Explore, with examples">Help</a></div>
    <${Tabs} base="explore" current=${tab} tabs=${[['metrics', 'Metrics'], ['logs', 'Logs'], ['volume', 'Log volume'], ['file', 'Open a file']]} />
    ${tab === 'metrics' ? html`<${Metrics} key=${'m' + route.nav} params=${route.params} me=${me} admin=${admin} />`
      : tab === 'volume' ? html`<${Volume} key=${'v' + route.nav} params=${route.params} />`
      : tab === 'file' ? html`<${OtlpFile} />`
      : html`<${Logs} key=${'l' + route.nav} params=${route.params} me=${me} admin=${admin} />`}`;
}

// Volume shows who writes the logs: lines and bytes per source in the time
// range, biggest first. For a container, an admin can switch its logs off
// on that agent from here; what is switched off is listed underneath, since
// it no longer shows up in the table.
function Volume({ params }) {
  const [range, setRange, win] = useRange(params);
  const [rows, setRows] = useState(null);
  const [off, setOff] = useState([]);
  const [rules, setRules] = useState([]);
  const [admin, setAdmin] = useState(false);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(null); // { agent, container, collect }
  const [note, setNote] = useState(null);

  const run = async () => {
    setBusy(true); setError(null);
    const [from, to] = win();
    setParams(['explore', 'volume'], rangeParams(range));
    try {
      const query = `_time:[${new Date(from * 1000).toISOString()}, ${new Date(to * 1000).toISOString()}] * | stats by (agent, source, container, unit, pod, app) count() as lines, sum_len(_msg) as bytes`;
      const [stats, switched, drops, me] = await Promise.all([
        api('/api/v1/logs/stats_query', { method: 'POST', body: new URLSearchParams({ query, time: to }) }),
        api('/api/v1/fleet/container-logs'), api('/api/v1/fleet/log-drops'), api('/api/v1/me')]);
      setRules(drops);
      const by = new Map();
      for (const s of stats.data.result || []) {
        const { __name__: stat, ...labels } = s.metric;
        const key = JSON.stringify(labels);
        if (!by.has(key)) by.set(key, { ...labels, lines: 0, bytes: 0 });
        by.get(key)[stat] = Number(s.value[1]);
      }
      setRows([...by.values()].sort((a, b) => b.bytes - a.bytes));
      setOff(switched.filter(e => !e.collect));
      setAdmin(me.role === 'admin');
    } catch (e) { setError(e.message); }
    setBusy(false);
  };
  useEffect(() => { run(); }, [JSON.stringify(range)]);

  // A container is switched off where its logs are read (docker.container_logs);
  // anything else by a drop rule without a pattern, which drops every line.
  const apply = async () => {
    const { agent, kind, container, collect, rule } = confirm;
    const to = `/api/v1/agents/${encodeURIComponent(agent)}`;
    try {
      if (rule) await api(`${to}/log-drops/${encodeURIComponent(rule)}`, { method: 'DELETE' });
      else if (kind === 'container') await api(`${to}/container-logs`, { method: 'POST', body: { container, collect } });
      else await api(`${to}/log-drops`, { method: 'POST', body: { [kind]: container, match: '' } });
      setNote(collect ? `Lines of ${container} on ${agent} are sent again once the agent has its new settings, within a minute.`
        : `Logs of ${container} on ${agent} stop arriving once the agent has its new settings, within a minute. What is stored stays.`);
      setConfirm(null); run();
    } catch (e) { setError(e.message); setConfirm(null); }
  };

  const total = (rows || []).reduce((a, r) => a + r.bytes, 0);
  const what = r => r.container ? ['container', r.container] : r.pod ? ['pod', r.pod] : r.unit ? ['unit', r.unit] : r.app ? ['app', r.app] : [r.source || 'other', ''];
  const search = r => { const [kind, name] = what(r); return `#/explore/logs?q=${encodeURIComponent(`agent:${JSON.stringify(r.agent)}` + (name ? ` ${kind}:${JSON.stringify(name)}` : ''))}&last=${range.last || 3600}`; };
  return html`
    <div class="panel">
      <${RangeBar} range=${range} setRange=${setRange} onRun=${run} busy=${busy} />
      <${ErrorBox} error=${error} />
      ${note && html`<div class="notice" style="margin-top: 10px">${note}</div>`}
    </div>
    ${rows && html`<div class="panel flush">${rows.length === 0 ? html`<div class="empty">No log lines in this time range.</div>` : html`<table>
      <thead><tr><th>Agent</th><th>From</th><th>Name</th><th style="text-align: right">Lines</th><th style="text-align: right">Size</th>
        <th style="text-align: right">Share</th><th></th></tr></thead>
      <tbody>${rows.slice(0, 200).map(r => { const [kind, name] = what(r); return html`<tr>
        <td>${r.agent}</td><td class="muted">${kind}</td><td class="mono">${name}</td>
        <td class="num mono">${fmtNum(r.lines)}</td><td class="num mono">${fmtUnit(r.bytes, 'bytes')}</td>
        <td class="num mono">${total ? (100 * r.bytes / total).toFixed(1) + '%' : ''}</td>
        <td style="text-align: right; white-space: nowrap"><a href=${search(r)}>show lines</a>
          ${admin && name && html`<button class="link" style="margin-left: 12px" title="Stop collecting the logs of this ${kind} on this agent"
            onClick=${() => setConfirm({ agent: r.agent, kind, container: name, collect: false })}>stop collecting</button>`}</td></tr>`; })}</tbody></table>`}
    </div>`}
    ${rows && html`<p class="muted">Sizes are the text of the lines as stored, in the time range above; ${fmtUnit(total, 'bytes')} in all.
      Stopping a source here writes into the profile of that one agent (<code>agent-NAME</code>). To drop only some of its lines, open one of them under Logs and choose “Stop sending lines like this”.</p>`}
    ${off.length > 0 && html`<h3 style="margin: 18px 0 8px">Switched off</h3><div class="panel flush"><table>
      <thead><tr><th>Container</th><th>By profile</th><th>For agents</th><th></th></tr></thead>
      <tbody>${off.map(e => { const agent = e.profile.startsWith('agent-') && (e.select[0] || '').match(/^agent="(.*)"$/); return html`<tr>
        <td class="mono">${e.container}</td><td><a href="#/fleet/profiles">${e.profile}</a></td><td class="mono">${e.select.join(', ') || 'all'}</td>
        <td style="text-align: right">${admin && agent && html`<button class="link" onClick=${() => setConfirm({ agent: agent[1], kind: 'container', container: e.container, collect: true })}>collect again</button>`}</td></tr>`; })}</tbody></table></div>`}
    ${rules.length > 0 && html`<h3 style="margin: 18px 0 8px">Lines that are dropped</h3><div class="panel flush"><table>
      <thead><tr><th>From</th><th>Lines matching</th><th>By profile</th><th>For agents</th><th></th></tr></thead>
      <tbody>${rules.map(e => { const agent = e.profile.startsWith('agent-') && (e.select[0] || '').match(/^agent="(.*)"$/);
        const src = ['container', 'unit', 'pod', 'app'].filter(k => e[k]).map(k => `${k} ${e[k]}`).join(', '); return html`<tr>
        <td class="mono">${src}</td><td class="mono" style="overflow-wrap: anywhere">${e.match || html`<span class="muted">every line</span>`}</td>
        <td><a href="#/fleet/profiles">${e.profile}</a></td><td class="mono">${(e.select || []).join(', ') || 'all'}</td>
        <td style="text-align: right">${admin && agent && html`<button class="link" onClick=${() => setConfirm({ agent: agent[1], container: src, collect: true, rule: e.name })}>remove</button>`}</td></tr>`; })}</tbody></table></div>`}
    ${confirm && html`<${Dialog} title=${confirm.rule ? 'Remove the rule' : confirm.collect ? 'Collect logs again' : 'Stop collecting logs'} onClose=${() => setConfirm(null)}>
      <p>${confirm.rule ? 'Send the lines of' : confirm.collect ? 'Collect the logs of' : 'Stop collecting the logs of'} ${confirm.kind ? confirm.kind + ' ' : ''}<strong>${confirm.container}</strong> on agent <strong>${confirm.agent}</strong>${confirm.collect ? ' again' : ''}?</p>
      <p class="muted">${confirm.collect ? 'This takes an entry out of' : 'This adds an entry to'} the profile <code>agent-${confirm.agent.toLowerCase()}</code>${confirm.collect ? '.' : ':'}</p>
      ${!confirm.collect && html`<pre class="mono" style="margin: 8px 0">${confirm.kind === 'container'
        ? `config:\n  docker:\n    container_logs:\n      "${confirm.container}": false`
        : `config:\n  logs:\n    drop:\n      - ${confirm.kind}: "${confirm.container}"    # every line`}</pre>`}
      <p class="muted">Metrics are not affected. If your profiles come from files in git, make the same change there, or the next <code>vigil apply -prune</code> removes this profile.</p>
      <div class="actions"><button type="button" onClick=${() => setConfirm(null)}>Cancel</button>
        <button class="primary" onClick=${apply}>${confirm.rule ? 'Remove' : confirm.collect ? 'Collect again' : 'Stop collecting'}</button></div>
    <//>`}`;
}

// A range is either the last N seconds or a fixed window picked by dragging
// on the chart.
export function useRange(params) {
  const init = params.get('from') && params.get('to')
    ? { from: +params.get('from'), to: +params.get('to') }
    : { last: +(params.get('last') || 3600) };
  const [range, setRange] = useState(init);
  const window_ = () => {
    if (range.last) { const to = Date.now() / 1000; return [to - range.last, to]; }
    return [range.from, range.to];
  };
  return [range, setRange, window_];
}
export const rangeParams = r => (r.last ? { last: r.last } : { from: Math.round(r.from), to: Math.round(r.to) });

function RangeBar({ range, setRange, refresh, setRefresh, onRun, busy, children }) {
  return html`<div class="row" style="margin-top: 10px">
    <${TimeRange} range=${range} setRange=${setRange} />
    ${setRefresh && html`<select aria-label="Refresh" value=${refresh} onChange=${e => setRefresh(+e.target.value)} disabled=${!range.last}>
      ${REFRESH.map(([l, s]) => html`<option value=${s}>Refresh: ${l}</option>`)}</select>`}
    ${children}
    <span class="spacer"></span>
    <button class="primary" onClick=${onRun} disabled=${busy}>${busy ? 'Running…' : 'Run query'}</button>
  </div>`;
}

function QueryBox({ value, onChange, onRun, placeholder, label }) {
  const key = e => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); onRun(); } };
  return html`<textarea rows="1" spellcheck="false" placeholder=${placeholder} aria-label=${label} value=${value}
    onInput=${e => onChange(e.target.value)} onKeyDown=${key}></textarea>`;
}

export function seriesName(metric) {
  const { __name__: name = '', ...rest } = metric;
  const labels = Object.entries(rest).sort().map(([k, v]) => `${k}="${v}"`).join(', ');
  return labels ? `${name}{${labels}}` : name || '{}';
}

function Metrics({ params, me, admin }) {
  const [query, setQuery] = useState(params.get('q') || '');
  const [note, setNote] = useState(null);
  const [range, setRange, win] = useRange(params);
  const [refresh, setRefresh] = useState(0);
  const [result, setResult] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [browsing, setBrowsing] = useState(false);
  const [labels, setLabels] = useState(false);
  const ran = useRef('');

  const run = async (q = query) => {
    q = q.trim();
    if (!q) return;
    ran.current = q;
    setBusy(true);
    const [from, to] = win();
    // About 300 points across the window, never finer than 5 seconds.
    const step = Math.max(5, Math.ceil((to - from) / 300));
    setParams(['explore', 'metrics'], { q, ...rangeParams(range) });
    try {
      const r = await api('/api/v1/query_range', { method: 'POST', body: new URLSearchParams({ query: q, start: from, end: to, step }) });
      setResult({ series: r.data.result, from, to, step, query: q });
      setError(null);
      remember(me.user, 'metrics', q);
    } catch (e) { setError(e.message); }
    setBusy(false);
  };
  useEffect(() => { if (ran.current || query) run(ran.current || query); }, [range]);
  useEffect(() => {
    if (!refresh || !range.last) return;
    const t = setInterval(() => ran.current && run(ran.current), refresh * 1000);
    return () => clearInterval(t);
  }, [refresh, range]);

  const shown = result ? result.series.slice(0, MAX_SERIES) : [];
  const save = () => download('/api/v1/otlp/export/metrics', { body: new URLSearchParams({ query: result.query, start: result.from, end: result.to, step: result.step }) }, 'metrics.otlp.json')
    .catch(e => setError(e.message));
  // A label value picked in the labels panel narrows the query, when the
  // query is one selector; anything more is left to the person.
  const pick = (k, v, exclude) => {
    const next = addMatcher(query, k, v, exclude);
    if (next === null) { setNote(`The query is not a single selector; add ${k}${exclude ? '!=' : '='}${JSON.stringify(v)} where it belongs.`); return; }
    setNote(null); setQuery(next); run(next);
  };
  return html`
    <div class="panel">
      <${QueryBox} value=${query} onChange=${setQuery} onRun=${() => run()} label="PromQL query"
        placeholder=${'PromQL, e.g. rate(host_cpu_seconds_total{mode!="idle"}[5m])  ·  Enter runs it'} />
      <${RangeBar} range=${range} setRange=${setRange} refresh=${refresh} setRefresh=${setRefresh} onRun=${() => run()} busy=${busy}>
        <button onClick=${() => setBrowsing(true)} title="List every metric that has data in this time range">Show metrics</button>
        ${result && result.series.length > 0 && html`<button onClick=${() => setLabels(!labels)} aria-pressed=${labels}
          title="Every label of these series, with its most common values">Labels</button>
          <button onClick=${save} title="This result over the time range as an OTLP JSON file (gauges)">Download as OTLP JSON</button>`}
        <${QueryTools} type="metrics" me=${me} admin=${admin} query=${query} onPick=${q => { setQuery(q); run(q); }} onNote=${setNote} />
      <//>
      <${ErrorBox} error=${error} />
    </div>
    ${note && html`<div class="notice">${note}</div>`}
    ${browsing && html`<${MetricBrowser} win=${win} onClose=${() => setBrowsing(false)}
      onPick=${name => { setBrowsing(false); setQuery(name); run(name); }} />`}
    ${result && (result.series.length === 0
      ? html`<div class="panel empty">The query returned no data for this time range.</div>`
      : html`
        ${labels && html`<${SeriesLabels} series=${result.series} onPick=${pick} onClose=${() => setLabels(false)} />`}
        ${result.series.length > MAX_SERIES && html`<div class="notice">Showing the first ${MAX_SERIES} of ${result.series.length} series. Narrow the query to see the rest.</div>`}
        <div class="panel"><${Chart} result=${{ ...result, series: shown }} onZoom=${(from, to) => setRange({ from, to })} /></div>
        <div class="panel flush"><table>
          <thead><tr><th>Series (${result.series.length})</th><th style="text-align: right">Last value</th></tr></thead>
          <tbody>${shown.map((s, i) => html`<tr>
            <td class="mono"><span class="dot" style="background: ${COLORS[i % COLORS.length]}"></span>${seriesName(s.metric)}</td>
            <td class="num mono">${fmtNum(s.values[s.values.length - 1][1])}</td></tr>`)}</tbody>
        </table></div>`)}
    ${!result && !error && html`<div class="panel empty">Enter a PromQL query to graph metrics. Drag across the chart to zoom into a time window.</div>`}`;
}

// MetricBrowser lists every metric that has data in the current time range.
// Picking one graphs it; the labels on its series then show in the table,
// which is the usual way to find out what can be filtered on.
function MetricBrowser({ win, onClose, onPick }) {
  const [names, setNames] = useState(null);
  const [error, setError] = useState(null);
  const [filter, setFilter] = useState('');
  useEffect(() => {
    const [from, to] = win();
    api(`/api/v1/label/__name__/values?start=${Math.floor(from)}&end=${Math.ceil(to)}`)
      .then(r => setNames(r.data || []), e => setError(e.message));
  }, []);
  const needle = filter.trim().toLowerCase();
  const shown = (names || []).filter(n => !needle || n.toLowerCase().includes(needle));
  // Group by the part before the first underscore: host_, container_, kube_, ...
  const groups = {};
  for (const n of shown) (groups[n.split('_')[0]] ||= []).push(n);
  return html`<${Dialog} title="Collected metrics" wide onClose=${onClose}>
    <div class="row" style="margin-bottom: 10px">
      <input style="flex: 1" autofocus placeholder="Filter, e.g. memory, kube_pod, probe" aria-label="Filter metrics" value=${filter} onInput=${e => setFilter(e.target.value)} />
      <span class="muted">${names ? `${shown.length} of ${names.length} metrics with data in this time range` : 'Loading…'}</span>
    </div>
    <${ErrorBox} error=${error} />
    <div class="metric-list">${Object.keys(groups).sort().map(g => html`
      <div class="metric-group"><div class="muted">${g}</div>
        ${groups[g].map(n => html`<button class="link mono" onClick=${() => onPick(n)}>${n}</button>`)}</div>`)}
      ${names && shown.length === 0 && html`<div class="empty">No metric matches.</div>`}</div>
    <div class="actions"><a href="/docs/metrics" target="_blank" rel="noopener">What do these mean?</a><span class="spacer"></span>
      <button class="primary" onClick=${onClose}>Close</button></div>
  <//>`;
}

// Chart draws series over time. result is {series, from, to, step} with
// series in the Prometheus matrix shape; names, if given, label them.
// Options: height, unit, min (bottom of the y axis), fill, legend (false
// hides it), sync (charts sharing a key share their cursor).
// markers: [{time, kind, title}] drawn as vertical lines with a flag to
// hover (its title) and click (onMarker).
const MARKER_COLOR = { item: '--accent', investigation: '--warn', task: '--muted', config: '--ok' };
export function Chart({ result, onZoom, names, height = 300, unit = '', min, fill, legend, sync, markers, onMarker }) {
  const el = useRef(null);
  useEffect(() => {
    const { series, from, to, step } = result;
    // One shared time axis; a series without a sample at a step gets a gap.
    const xs = [];
    const t0 = Math.floor(from / step) * step;
    for (let t = t0; t <= to; t += step) xs.push(t);
    const index = new Map(xs.map((t, i) => [t, i]));
    const data = [xs, ...series.map(s => {
      const ys = new Array(xs.length).fill(null);
      for (const [t, v] of s.values) {
        const i = index.get(Math.round(t / step) * step);
        if (i !== undefined) ys[i] = Number(v);
      }
      return ys;
    })];
    const css = getComputedStyle(document.documentElement);
    const axis = { stroke: css.getPropertyValue('--muted'), grid: { stroke: css.getPropertyValue('--border'), width: 1 }, ticks: { stroke: css.getPropertyValue('--border') } };
    const fmt = v => (unit ? fmtUnit(v, unit) : fmtNum(v));
    const yRange = (u, lo, hi) => {
      if (lo == null || hi == null) return [min ?? 0, 1];
      const [a, b] = uPlot.rangeNum(min != null ? Math.min(min, lo) : lo, hi, 0.1, true);
      return [min != null ? Math.min(min, lo) : a, b === a ? a + 1 : b];
    };
    const plot = new uPlot({
      width: el.current.clientWidth, height,
      scales: { x: { time: true }, y: { range: yRange } },
      axes: [axis, { ...axis, size: 68, values: (_, ticks) => ticks.map(fmt) }],
      series: [{}, ...series.map((s, i) => ({
        label: names ? names[i] : seriesName(s.metric), stroke: COLORS[i % COLORS.length], width: 1.5, spanGaps: false,
        fill: fill ? COLORS[i % COLORS.length] + '2e' : undefined,
        points: { show: false }, value: (_, v) => (v == null ? '–' : fmt(v)),
      }))],
      legend: { show: legend ?? series.length <= 12 },
      cursor: { drag: { x: true, y: false, setScale: false }, ...(sync ? { sync: { key: sync } } : {}) },
      hooks: {
        draw: [u => {
          if (!markers || !markers.length) return;
          const ctx = u.ctx, top = u.bbox.top, bottom = u.bbox.top + u.bbox.height;
          let layer = u.over.querySelector('.markers');
          if (!layer) { layer = document.createElement('div'); layer.className = 'markers'; u.over.appendChild(layer); }
          layer.replaceChildren();
          ctx.save();
          ctx.setLineDash([3, 3]);
          ctx.lineWidth = 1;
          for (const m of markers) {
            const t = new Date(m.time).getTime() / 1000;
            if (t < u.scales.x.min || t > u.scales.x.max) continue;
            const color = css.getPropertyValue(MARKER_COLOR[m.kind] || '--muted');
            const x = u.valToPos(t, 'x', true);
            ctx.strokeStyle = color;
            ctx.beginPath(); ctx.moveTo(x, top); ctx.lineTo(x, bottom); ctx.stroke();
            const flag = document.createElement('button');
            flag.className = 'marker-flag';
            flag.style.left = u.valToPos(t, 'x') + 'px';
            flag.style.background = color;
            flag.title = `${new Date(m.time).toLocaleString()} · ${m.title}`;
            flag.setAttribute('aria-label', m.title);
            if (onMarker) flag.onclick = e => { e.stopPropagation(); onMarker(m); };
            layer.appendChild(flag);
          }
          ctx.restore();
        }],
        setSelect: [u => {
          if (u.select.width < 4) return;
          const a = u.posToVal(u.select.left, 'x'), b = u.posToVal(u.select.left + u.select.width, 'x');
          u.setSelect({ left: 0, width: 0, top: 0, height: 0 }, false);
          onZoom && onZoom(a, b);
        }],
      },
    }, data, el.current);
    const ro = new ResizeObserver(() => plot.setSize({ width: el.current.clientWidth, height }));
    ro.observe(el.current);
    const retheme = () => plot.redraw(false);
    addEventListener('themechange', retheme);
    return () => { ro.disconnect(); removeEventListener('themechange', retheme); plot.destroy(); };
  }, [result, height, unit, min, fill, markers]);
  return html`<div class="chart" ref=${el}></div>`;
}

// Logs

const LIMITS = [100, 500, 1000, 5000];
const HIDDEN = new Set(['_msg', '_time', '_stream', '_stream_id']);

export function parseLines(text) {
  return text.split('\n').filter(Boolean).map(l => { try { return JSON.parse(l); } catch { return null; } }).filter(Boolean);
}

// sourceOf says where a log line came from, as a drop rule would name it.
const sourceOf = r => r.container ? ['container', r.container] : r.pod ? ['pod', r.pod] : r.unit ? ['unit', r.unit] : r.app ? ['app', r.app] : null;

// suggestPattern turns one line into a regular expression for "lines like
// this": the text taken literally, with what changes from line to line
// (numbers, ids) replaced by what it may be.
export function suggestPattern(msg) {
  return String(msg || '').slice(0, 300).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    .replace(/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi, '\u0001')
    .replace(/\b(?=[0-9a-f]*\d)(?=[0-9a-f]*[a-f])[0-9a-f]{8,}\b/gi, '\u0002')
    .replace(/\d+/g, '\\d+')
    .replaceAll('\u0001', '[0-9a-f-]+').replaceAll('\u0002', '[0-9a-f]+');
}

// DropDialog makes a rule that keeps lines like the given one from being
// sent by its agent, and shows first what the rule would have done to the
// last hour of that source.
function DropDialog({ row, onClose, onSaved }) {
  const [kind, name] = sourceOf(row);
  const [pattern, setPattern] = useState(() => suggestPattern(row._msg));
  const [preview, setPreview] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const base = `_time:1h agent:${JSON.stringify(row.agent)} ${kind}:${JSON.stringify(name)}`;
  useEffect(() => {
    let live = true;
    const timer = setTimeout(async () => {
      const match = pattern ? ` _msg:~${JSON.stringify(pattern)}` : '';
      const count = q => api('/api/v1/logs/stats_query', { method: 'POST', body: new URLSearchParams({ query: q + ' | stats count() as n' }) })
        .then(r => Number(((r.data.result || [])[0] || { value: [0, 0] }).value[1]));
      const lines = q => api('/api/v1/logs/query', { method: 'POST', body: new URLSearchParams({ query: q, limit: 3 }) }).then(t => parseLines(t).map(l => l._msg));
      try {
        const [total, dropped, gone, kept] = await Promise.all([count(base), count(base + match), lines(base + match),
          pattern ? lines(`${base} -_msg:~${JSON.stringify(pattern)}`) : Promise.resolve([])]);
        if (live) { setPreview({ total, dropped, gone, kept }); setError(null); }
      } catch (e) { if (live) { setPreview(null); setError(e.message); } }
    }, 400);
    return () => { live = false; clearTimeout(timer); };
  }, [pattern]);
  const save = async e => {
    e.preventDefault(); setBusy(true);
    try {
      await api(`/api/v1/agents/${encodeURIComponent(row.agent)}/log-drops`, { method: 'POST', body: { [kind]: name, match: pattern } });
      onSaved(`Lines like this from ${name} on ${row.agent} stop arriving once the agent has its new settings, within a minute. The rule is in the profile agent-${row.agent.toLowerCase()}; Explore → Log volume lists it.`);
    } catch (err) { setError(err.message); setBusy(false); }
  };
  const share = preview && preview.total ? (100 * preview.dropped / preview.total).toFixed(preview.dropped === preview.total ? 0 : 1) + '%' : '';
  return html`<${Dialog} title="Drop lines like this" wide onClose=${onClose}><form onSubmit=${save}>
    <p>Stop sending lines from ${kind} <strong>${name}</strong> on agent <strong>${row.agent}</strong> whose message matches:</p>
    <textarea rows="3" spellcheck="false" aria-label="Regular expression" value=${pattern} onInput=${e => setPattern(e.target.value)}></textarea>
    <p class="muted" style="font-size: 12.5px">A regular expression, matched anywhere in the message. It was made from the line you opened; shorten it to what all unwanted lines share. Empty means every line of this ${kind}.</p>
    <${ErrorBox} error=${error} />
    ${preview && html`<div class="panel" style="margin: 10px 0">
      <p style="margin-top: 0">In the last hour this ${kind} sent <strong>${fmtNum(preview.total)}</strong> lines.
        The rule would have dropped <strong>${fmtNum(preview.dropped)}</strong>${share && ` (${share})`} and kept <strong>${fmtNum(preview.total - preview.dropped)}</strong>.</p>
      ${preview.gone.length > 0 && html`<div class="muted" style="font-size: 12.5px">Dropped, for example:</div>
        ${preview.gone.map(m => html`<div class="mono" style="font-size: 12px; overflow-wrap: anywhere">${m}</div>`)}`}
      ${preview.kept.length > 0 && html`<div class="muted" style="font-size: 12.5px; margin-top: 8px">Kept, for example:</div>
        ${preview.kept.map(m => html`<div class="mono" style="font-size: 12px; overflow-wrap: anywhere">${m}</div>`)}`}
      ${preview.dropped === 0 && html`<div class="error" style="margin: 8px 0 0">Nothing in the last hour matches: the rule would do nothing.</div>`}
    </div>`}
    <p class="muted" style="font-size: 12.5px">Lines already stored stay. The rule is written into the profile of this one agent and can be removed under Explore → Log volume.</p>
    <div class="actions"><button type="button" onClick=${onClose}>Cancel</button><button class="primary" disabled=${busy || !preview}>Drop these lines</button></div>
  </form><//>`;
}

function Logs({ params, me, admin }) {
  const [dropping, setDropping] = useState(null); // the line a drop rule is being made from
  const [explaining, setExplaining] = useState(null); // the line being explained
  const { data: ai } = useLoad(() => api('/api/v1/ai').catch(() => null), []);
  const [note, setNote] = useState(null);
  const [query, setQuery] = useState(params.get('q') || '*');
  const [range, setRange, win] = useRange(params);
  const [limit, setLimit] = useState(500);
  const [rows, setRows] = useState(null);
  const [hits, setHits] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [live, setLive] = useState(false);
  const [lost, setLost] = useState(null); // while reconnecting: the reason
  const [fields, setFields] = useState(false);
  const [asked, setAsked] = useState(null); // the query and window the lines are from
  const tail = useRef(null);

  const stopTail = () => { tail.current?.abort(); tail.current = null; setLive(false); setLost(null); };
  useEffect(() => stopTail, []);

  const run = async (q = query) => {
    q = q.trim() || '*';
    stopTail();
    setBusy(true);
    const [from, to] = win();
    setParams(['explore', 'logs'], { q, ...rangeParams(range) });
    const form = extra => new URLSearchParams({ query: q, start: from, end: to, ...extra });
    try {
      const [text, h] = await Promise.all([
        api('/api/v1/logs/query', { method: 'POST', body: form({ limit }) }),
        api('/api/v1/logs/hits', { method: 'POST', body: form({ step: Math.max(1, Math.ceil((to - from) / 80)) + 's' }) }),
      ]);
      const list = parseLines(text);
      list.sort((a, b) => (a._time < b._time ? 1 : a._time > b._time ? -1 : 0));
      setRows(list);
      setAsked({ q, from, to });
      setHits(mergeHits(h));
      setError(null);
      remember(me.user, 'logs', q);
    } catch (e) { setError(e.message); }
    setBusy(false);
  };
  useEffect(() => { run(); }, [range, limit]);

  // Live tail: the server streams matching lines as they arrive, with an
  // empty line now and then while none do. When the stream ends (the server
  // closes it after an hour, a proxy or the network drops it) the page opens
  // a new one, asking for the lines since the last one it got
  // (start_offset, at most 5 minutes back) and leaving out those it has.
  const startTail = async () => {
    const q = query.trim() || '*';
    const ctl = new AbortController();
    tail.current = ctl;
    setLive(true); setLost(null); setRows([]); setHits(null); setError(null);
    const seen = new Set();
    const key = r => `${r._time}\u0001${r._stream_id || ''}\u0001${r._msg}`;
    let last = 0; // when the last line was got (ms), for the next start_offset
    let wait = 1000;
    // Lines an agent queued while the stream was down come late, with their
    // own (older) times, and the store's tail skips lines that old. So a
    // while after a reconnect the gap is also queried, and what was missed
    // is put in its place.
    const add = fresh => {
      fresh = fresh.filter(r => !seen.has(key(r)));
      if (!fresh.length) return;
      fresh.forEach(r => seen.add(key(r)));
      if (seen.size > 5000) { seen.clear(); fresh.forEach(r => seen.add(key(r))); }
      setRows(old => [...fresh, ...(old || [])].sort((a, b) => Date.parse(b._time) - Date.parse(a._time)).slice(0, 1000));
    };
    const fillGap = (from, to) => setTimeout(async () => {
      if (tail.current !== ctl) return;
      const iso = t => new Date(t).toISOString();
      try {
        const text = await api('/api/v1/logs/query', { method: 'POST', body: new URLSearchParams({ query: `_time:[${iso(from)}, ${iso(to)}] ${q}`, limit: 1000 }) });
        if (tail.current === ctl) add(parseLines(text));
      } catch {} // a best effort: the tail itself goes on
    }, 20000);
    let downSince = 0;
    while (tail.current === ctl) {
      const opened = Date.now();
      let got = false;
      try {
        const form = { query: q };
        if (last) form.start_offset = Math.min(300, Math.ceil((Date.now() - last) / 1000) + 5) + 's';
        const res = await fetch('/api/v1/logs/tail', { method: 'POST', body: new URLSearchParams(form), headers: { 'X-Vigil-CSRF': '1' }, signal: ctl.signal });
        if (!res.ok) {
          const msg = (await res.text()) || `tail failed (${res.status})`;
          if (res.status < 500) { setError(msg); break; } // the query or the sign-in: trying again will not help
          throw new Error(msg);
        }
        setLost(null);
        if (downSince) { fillGap(Math.min(downSince, last || downSince) - 5000, Date.now() + 20000); downSince = 0; }
        const reader = res.body.getReader();
        const dec = new TextDecoder();
        let buf = '';
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          got = true;
          buf += dec.decode(value, { stream: true });
          const cut = buf.lastIndexOf('\n');
          if (cut < 0) continue;
          const fresh = parseLines(buf.slice(0, cut));
          buf = buf.slice(cut + 1);
          if (!fresh.length) continue;
          last = Date.now();
          add(fresh);
        }
        if (!last) last = Date.now();
        if (!downSince) downSince = Date.now();
        setLost('the stream ended');
      } catch (e) {
        if (e.name === 'AbortError') break;
        if (!last) last = opened;
        if (!downSince) downSince = Date.now();
        setLost(e.message);
      }
      // Back off while it keeps failing; a stream that worked a while
      // starts again from a second.
      wait = got || Date.now() - opened > 30000 ? 1000 : Math.min(wait * 2, 30000);
      await new Promise(res => setTimeout(res, wait));
    }
    if (tail.current === ctl) { tail.current = null; setLive(false); setLost(null); }
  };

  // "filter" narrows the query to lines with this value, "exclude" to lines
  // without it. Either one replaces the other for the same value, so a
  // click can be taken back with the opposite click.
  const addFilter = (k, v, exclude) => {
    const term = `${k}:${JSON.stringify(v)}`;
    const rest = (' ' + query.trim() + ' ').split(` -${term} `).join(' ').split(` ${term} `).join(' ').trim();
    const q = exclude ? `${rest || '*'} -${term}` : `${rest === '*' ? '' : rest + ' '}${term}`.trim();
    setQuery(q); run(q);
  };

  return html`
    <div class="panel">
      <${QueryBox} value=${query} onChange=${setQuery} onRun=${() => run()} label="LogsQL query"
        placeholder="LogsQL, e.g. error app:nginx  ·  Enter runs it" />
      <${RangeBar} range=${range} setRange=${setRange} onRun=${() => run()} busy=${busy}>
        <select aria-label="Line limit" value=${limit} onChange=${e => setLimit(+e.target.value)}>
          ${LIMITS.map(n => html`<option value=${n}>Up to ${n} lines</option>`)}</select>
        ${live ? html`<button onClick=${stopTail}>■ Stop live tail</button>` : html`<button onClick=${startTail}>▶ Live tail</button>`}
        <button onClick=${() => setFields(!fields)} aria-pressed=${fields} disabled=${live}
          title="Every field of the lines this query matches in the time range: how many lines carry it, its type and most common values">Fields</button>
        ${rows && rows.length > 0 && html`<button title="The lines shown as an OTLP JSON file (ExportLogsServiceRequest)"
          onClick=${() => saveLines(rows).catch(e => setError(e.message))}>Download as OTLP JSON</button>`}
        <${QueryTools} type="logs" me=${me} admin=${admin} query=${query} onPick=${q => { setQuery(q); run(q); }} onNote=${setNote} />
      <//>
      <${ErrorBox} error=${error} />
    </div>
    ${hits && hits.total > 0 && html`<div class="panel">
      <div class="hits" aria-label="Log volume over time">${hits.values.map((v, i) =>
        html`<div style="height: ${Math.max(2, (100 * v) / hits.max)}%" title="${new Date(hits.times[i]).toLocaleString()}: ${v} lines"></div>`)}</div>
      <div class="row muted" style="font-size: 12px"><span>${new Date(hits.times[0]).toLocaleString()}</span><span class="spacer"></span>
        <span>${fmtNum(hits.total)} lines match</span><span class="spacer"></span><span>${new Date(hits.times[hits.times.length - 1]).toLocaleString()}</span></div>
    </div>`}
    ${fields && asked && !live && html`<${Attributes} kind="logs" title="Fields in these lines" query=${asked.q} from=${asked.from} to=${asked.to}
      onPick=${addFilter} onClose=${() => setFields(false)} />`}
    ${note && html`<div class="notice">${note}</div>`}
    ${dropping && html`<${DropDialog} row=${dropping} onClose=${() => setDropping(null)} onSaved=${n => { setNote(n); setDropping(null); }} />`}
    ${explaining && html`<${ExplainLine} row=${explaining} onClose=${() => setExplaining(null)} />`}
    ${rows && html`<div class="panel flush logs">
      ${live && (lost ? html`<div class="empty" style="padding: 8px">Connection lost (${lost}); reconnecting…</div>`
        : html`<div class="empty" style="padding: 8px">Live: new lines appear at the top.</div>`)}
      ${rows.length === 0 && !live && html`<div class="empty">No log lines match in this time range.</div>`}
      ${rows.map(r => html`<${LogRow} key=${r._stream_id + r._time + r._msg} row=${r} onFilter=${addFilter} onDrop=${admin && setDropping}
        onExplain=${admin && ai?.enabled && setExplaining} />`)}
      ${!live && rows.length >= limit && html`<div class="empty" style="padding: 10px">Showing the newest ${limit} lines. Narrow the query or raise the limit to see more.</div>`}
    </div>`}`;
}

// The hits API answers one series per group; the bar chart wants the total.
function mergeHits(h) {
  const sum = new Map();
  for (const s of h.hits || []) s.timestamps.forEach((t, i) => sum.set(t, (sum.get(t) || 0) + s.values[i]));
  const times = [...sum.keys()].sort();
  const values = times.map(t => sum.get(t));
  return { times, values, max: Math.max(1, ...values), total: values.reduce((a, b) => a + b, 0) };
}

const clock = iso => new Date(iso).toLocaleTimeString(undefined, { hour12: false });
const day = iso => new Date(iso).toLocaleString(undefined, { month: 'short', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false });

// LineContext is what a person would look up by hand about one line: how
// often lines like it come, the lines around it, and what happened on the
// host at that moment. No AI involved.
function LineContext({ row }) {
  const { data: c, error } = useLoad(() => api('/api/v1/loglines/context', { method: 'POST', body: { line: row } }), [row._stream_id, row._time]);
  if (!c) return html`<div class="linectx">${error ? html`<${ErrorBox} error=${error} />` : html`<span class="muted">Looking around…</span>`}</div>`;
  const [field, name] = c.source ? c.source.split(' ') : [];
  const likeQuery = `${field ? `${field}:=${JSON.stringify(name)}` : `_stream_id:${row._stream_id}`} _msg:~${JSON.stringify(c.pattern)}`;
  const at = new Date(c.time).getTime();
  const rel = iso => { const d = Math.round((new Date(iso).getTime() - at) / 1000); return d === 0 ? 'same second' : d > 0 ? `${d}s after` : `${-d}s before`; };
  return html`<div class="linectx">
    ${c.notes.length > 0 && html`<div class="notice" style="margin-bottom: 8px">${c.notes.map(n => html`<div>${n}</div>`)}</div>`}
    <h4>Lines like it${c.source ? ` from ${c.source}` : ''}</h4>
    <p><strong>${fmtNum(c.like.hour)}</strong> in the last hour · <strong>${fmtNum(c.like.day)}</strong> in 24 hours · <strong>${fmtNum(c.like.week)}</strong> in 7 days
      ${c.like.first ? ` · first ${day(c.like.first)}, last ${day(c.like.last)}` : ''}${' · '}<a href=${`#/explore/logs?q=${encodeURIComponent(likeQuery)}&last=604800`} title=${likeQuery}>show them</a></p>
    ${(c.like.agents || []).length > 1 && html`<p class="muted">On ${c.like.agents.slice(0, 6).map(a => `${a.agent} (${fmtNum(a.count)})`).join(', ')}${c.like.agents.length > 6 ? ', …' : ''}</p>`}
    <h4>Around it in the same stream</h4>
    <div class="mono around">${c.before.map(l => html`<div><span class="muted">${clock(l.time)}</span> ${l.msg}</div>`)}
      <div class="this"><span class="muted">${clock(row._time)}</span> ${row._msg}</div>
      ${c.after.map(l => html`<div><span class="muted">${clock(l.time)}</span> ${l.msg}</div>`)}
      ${!c.before.length && !c.after.length && html`<div class="muted">Nothing else in this stream within an hour of it.</div>`}</div>
    <h4>On ${c.agent}, 10 minutes either side</h4>
    ${c.host.length ? html`<ul>${c.host.map(e => html`<li><span class="muted">${clock(e.time)} (${rel(e.time)})</span> ${e.what}</li>`)}</ul>`
      : html`<p class="muted">Nothing vigil records happened: no agent start, container change, restart, out-of-memory kill or profile change.</p>`}
    ${c.incidents.length > 0 && html`<h4>Incidents on ${c.agent} then</h4><ul>${c.incidents.map(i => html`<li>
      <a href="#/home">${i.title}</a> <span class="muted">· ${i.state}, since ${day(i.since)}${i.resolved ? `, resolved ${day(i.resolved)}` : ''}</span></li>`)}</ul>`}
    ${c.errors?.length > 0 && html`<p class="muted">Could not read: ${c.errors.join('; ')}</p>`}
  </div>`;
}

// ExplainLine shows what would be sent about a line before anything is,
// or the explanation already made for lines like it (at no cost).
function ExplainLine({ row, onClose }) {
  const [p, setP] = useState(null);
  const [ex, setEx] = useState(null);
  const [fresh, setFresh] = useState(false); // explain again instead of showing the earlier answer
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const load = async () => {
    try { const r = await api('/api/v1/loglines/explain/preview', { method: 'POST', body: { line: row } }); setP(r); setEx(r.cached); }
    catch (e) { setError(e.message); }
  };
  useEffect(() => { load(); }, []);
  const send = async () => {
    setBusy(true); setError(null);
    try { setEx(await api('/api/v1/loglines/explain', { method: 'POST', body: { line: row, again: fresh } })); setFresh(false); }
    catch (e) { setError(e.message); }
    setBusy(false);
  };
  return html`<${Dialog} title="Explain this line" wide onClose=${onClose}>
    <div class="mono" style="font-size: 12px; overflow-wrap: anywhere; margin-bottom: 10px">${row._msg}</div>
    <${ErrorBox} error=${error} />
    ${!p && !error && html`<p class="muted">Gathering its context…</p>`}
    ${p && !p.logs_allowed && html`<div class="error">Explaining a line sends that line, and this server does not send log excerpts.
      An admin can allow them with <code>data: [logs]</code> under <code>ai</code> in the server config. The Context of the line needs no AI.</div>`}
    ${p && p.logs_allowed && (ex && !fresh
      ? html`${ex.cached && html`<p class="muted" style="margin-top: 0">Explained earlier for lines like this on this host today; shown again at no cost.</p>`}
          <${Answer} ex=${ex} onVerdict=${load} />
          <div class="actions"><button onClick=${() => setFresh(true)}>Explain again…</button><button class="primary" onClick=${onClose}>Close</button></div>`
      : html`<${Preview} p=${p} busy=${busy} onSend=${send} onCancel=${onClose} />`)}
  <//>`;
}

function LogRow({ row, onFilter, onDrop, onExplain, imported }) {
  const [open, setOpen] = useState(false);
  const [context, setContext] = useState(false);
  const known = row.agent && row._stream_id; // the context needs both
  const level = String(row.level || '').toLowerCase();
  const cls = /^(err|crit|alert|emerg|fatal)/.test(level) ? 'lvl-error' : /^warn/.test(level) ? 'lvl-warn' : '';
  const src = row.container || row.unit || row.app || row.pod || (row.path || '').split('/').pop() || row.source || '';
  const t = new Date(row._time);
  return html`<div class="log ${cls} ${open ? 'open' : ''}" onClick=${() => !getSelection().toString() && setOpen(!open)}>
    <div class="t" title=${row._time}>${t.toLocaleDateString(undefined, { month: 'short', day: '2-digit' })} ${t.toLocaleTimeString(undefined, { hour12: false })}.${String(t.getMilliseconds()).padStart(3, '0')}</div>
    <div><div class="m">${row._msg}</div><div class="src">${row.agent}${src && ' · ' + src}${row.level ? ' · ' + row.level : ''}</div></div>
    ${open && html`<div class="logfields" onClick=${e => e.stopPropagation()}><table>
      ${Object.entries(row).filter(([k]) => !HIDDEN.has(k)).sort().map(([k, v]) => html`<tr>
        <td>${k}</td><td>${k === 'trace_id' && /^[0-9a-f]{16,32}$/.test(v)
          ? html`<a href=${`#/services/~trace/${v}?t=${Math.round(t.getTime() / 1000)}`} title="Open the trace this line belongs to">${v}</a>`
          : entityOfField(row, k) ? html`<a href=${entityHref(entityOfField(row, k), v)} title="Everything vigil knows about it: incidents, SSH, proxy and runtime events">${v}</a>` : v}</td>
        <td style="white-space: nowrap"><button class="link" title="Show only lines with this value" onClick=${() => onFilter(k, v)}>filter</button>
          <button class="link" style="margin-left: 10px" title="Hide lines with this value" onClick=${() => onFilter(k, v, true)}>exclude</button></td></tr>`)}
    </table>
    <div class="row" style="margin-top: 6px; gap: 16px; justify-content: flex-start">
      ${known && html`<button class="link" title="How often lines like this come, the lines around it, and what happened on the host then"
        onClick=${() => setContext(!context)}>${context ? 'Hide context' : 'Context'}</button>`}
      ${known && onExplain && html`<button class="link" title="Ask the language model what this line means, from its context"
        onClick=${() => onExplain(row)}>Explain…</button>`}
      ${!imported && html`<button class="link" title="This line as an OTLP JSON file (ExportLogsServiceRequest), for an incident or a developer"
        onClick=${() => saveLines([row]).catch(e => alert(e.message))}>Download as OTLP JSON</button>`}
      ${onDrop && row.agent && sourceOf(row) && html`<button class="link" title="Make a rule so the agent no longer sends lines like this one"
        onClick=${() => onDrop(row)}>Stop sending lines like this…</button>`}</div>
    ${context && html`<${LineContext} row=${row} />`}</div>`}
  </div>`;
}

// OTLP JSON in and out

// download asks the server for a file and saves it under the name the
// server gives. A POST needs the CSRF header, so a plain link will not do.
export async function download(path, { method = 'POST', body } = {}, fallback = 'download.json') {
  const headers = { 'X-Vigil-CSRF': '1' };
  if (body !== undefined && !(body instanceof URLSearchParams)) { headers['Content-Type'] = 'application/json'; body = JSON.stringify(body); }
  const res = await fetch(path, { method, headers, body, credentials: 'same-origin' });
  if (!res.ok) throw new Error((await res.text()).trim() || `download failed (${res.status})`);
  const name = (/filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') || '') || [])[1] || fallback;
  const url = URL.createObjectURL(await res.blob());
  const a = document.createElement('a');
  a.href = url; a.download = name;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

const saveLines = rows => download('/api/v1/otlp/export/logs', { body: { lines: rows } }, 'logs.otlp.json');

// addMatcher puts label="value" (or !=) into a query that is one selector,
// metric{...} or {...}; null for anything else.
export function addMatcher(query, k, v, exclude) {
  const m = /^\s*([A-Za-z_:][\w:]*)?\s*(?:\{(.*)\})?\s*$/s.exec(query);
  if (!m || (!m[1] && m[2] === undefined)) return null;
  const term = `${k}${exclude ? '!=' : '='}${JSON.stringify(v)}`;
  const other = `${k}${exclude ? '=' : '!='}${JSON.stringify(v)}`;
  const inner = (m[2] || '').split(/,(?=(?:[^"]*"[^"]*")*[^"]*$)/).map(t => t.trim()).filter(t => t && t !== term && t !== other);
  return `${m[1] || ''}{${[...inner, term].join(', ')}}`;
}

// SeriesLabels: the labels of a metric query's series, from the result
// itself, with how many series carry each and its most common values.
function SeriesLabels({ series, onPick, onClose }) {
  const by = new Map();
  for (const s of series) for (const [k, v] of Object.entries(s.metric)) {
    if (k === '__name__') continue;
    if (!by.has(k)) by.set(k, { name: k, n: 0, values: new Map() });
    const e = by.get(k); e.n++; e.values.set(v, (e.values.get(v) || 0) + 1);
  }
  const rows = [...by.values()].sort((a, b) => b.n - a.n || (a.name < b.name ? -1 : 1));
  return html`<div class="panel attrs">
    <div class="row"><strong>Labels of these ${series.length} series</strong><span class="spacer"></span>
      <span class="muted">Click a value to keep only it; Alt-click to leave it out.</span><button class="small" onClick=${onClose}>Close</button></div>
    ${rows.length === 0 ? html`<div class="empty">These series have no labels.</div>` : html`<table>
      <thead><tr><th>Label</th><th style="text-align: right">Series</th><th style="text-align: right">Values</th><th>Most common</th></tr></thead>
      <tbody>${rows.map(r => html`<tr><td class="mono">${r.name}</td><td class="num mono">${fmtNum(r.n)}</td><td class="num mono">${fmtNum(r.values.size)}</td>
        <td>${[...r.values].sort((a, b) => b[1] - a[1]).slice(0, 6).map(([v, n]) => html`<button class="link mono attrval" title="Alt-click to exclude"
          onClick=${e => onPick(r.name, v, e.altKey)}>${v || '""'}</button><span class="muted"> ${n} </span>`)}</td></tr>`)}</tbody></table>`}
  </div>`;
}

// Attributes: which fields the records of a query carry in a time window,
// from the log store or the trace store (kind "logs" or "spans").
export function Attributes({ kind, title, query, from, to, onPick, onClose }) {
  const { data, error } = useLoad(() => api(`/api/v1/attributes/${kind}`, { method: 'POST',
    body: new URLSearchParams({ query: (query || '').trim() || '*', start: Math.floor(from), end: Math.ceil(to) }) }), [kind, query, from, to]);
  const pct = n => (data.total ? ` (${n === data.total ? 100 : (100 * n / data.total).toFixed(n * 1000 < data.total ? 2 : 1)}%)` : '');
  return html`<div class="panel attrs">
    <div class="row"><strong>${title}</strong>${data && html`<span class="muted">${fmtNum(data.total)} ${kind === 'spans' ? 'spans' : 'lines'} in the time range</span>`}
      <span class="spacer"></span>${onPick && html`<span class="muted">Click a value to filter on it; Alt-click to exclude it.</span>`}
      <button class="small" onClick=${onClose}>Close</button></div>
    <${ErrorBox} error=${error} />
    ${!data && !error && html`<div class="empty">Counting…</div>`}
    ${data && (data.attributes.length === 0 ? html`<div class="empty">No fields: nothing matches in this time range.</div>` : html`<table>
      <thead><tr><th>Field</th><th style="text-align: right">Carried by</th><th>Type</th><th>Most common values</th></tr></thead>
      <tbody>${data.attributes.map(a => html`<tr><td class="mono">${a.name}</td><td class="num mono" style="white-space: nowrap">${fmtNum(a.hits)}${pct(a.hits)}</td>
        <td class="muted">${a.type}</td>
        <td>${a.values.map(v => html`${onPick ? html`<button class="link mono attrval" title="Alt-click to exclude"
          onClick=${e => onPick(a.name, v.value, e.altKey)}>${v.value}</button>` : html`<span class="mono attrval">${v.value}</span>`}<span class="muted"> ${fmtNum(v.hits)} </span>`)}</td></tr>`)}</tbody></table>`)}
    ${data && data.more > 0 && html`<p class="muted">${data.more} rarer fields are not listed; narrow the query to see them.</p>`}
    ${data && data.errors.length > 0 && html`<p class="muted">Values could not be counted for: ${data.errors.join('; ')}</p>`}
  </div>`;
}

const MAX_FILE = 10 << 20;

// OtlpFile shows an OTLP JSON file (an export request, or one per line as
// the collector's file exporter writes them) without storing it: log lines
// as under Logs, metrics as a chart, traces as waterfalls.
function OtlpFile() {
  const [file, setFile] = useState(null); // { name, view }
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [over, setOver] = useState(false);
  const [filters, setFilters] = useState([]); // [field, value, exclude]
  const input = useRef(null);

  const open = async f => {
    if (!f) return;
    setError(null); setFilters([]);
    if (f.size > MAX_FILE) { setError(`${f.name} is ${fmtUnit(f.size, 'bytes')}; files up to 10 MB can be opened.`); return; }
    setBusy(true);
    try {
      const view = await api('/api/v1/otlp/import', { method: 'POST', body: await f.text() });
      setFile({ name: f.name, view });
    } catch (e) { setError(`${f.name}: ${e.message}`); setFile(null); }
    setBusy(false);
  };
  const drop = e => { e.preventDefault(); setOver(false); open(e.dataTransfer.files[0]); };
  const filter = (k, v, exclude) => setFilters(old => [...old.filter(([a, b]) => !(a === k && b === v)), [k, v, !!exclude]]);

  const v = file?.view;
  const lines = v ? v.logs.filter(r => filters.every(([k, val, ex]) => (r[k] === val) !== ex)) : [];
  const chart = v && v.metrics.length > 0 && (() => {
    let from = v.from, to = v.to;
    if (to - from < 60) { from -= 30; to += 30; }
    return { series: v.metrics.slice(0, MAX_SERIES), from, to, step: Math.max(1, Math.ceil((to - from) / 300)) };
  })();
  const traces = v ? v.traces.map(t => ({ id: t.traceID, view: traceModel(t) })).filter(t => t.view) : [];
  return html`
    <div class="panel dropzone ${over ? 'over' : ''}" onDragOver=${e => { e.preventDefault(); setOver(true); }} onDragLeave=${() => setOver(false)} onDrop=${drop}>
      <p style="margin-top: 0">Drop an OTLP JSON file here, or <button class="link" onClick=${() => input.current.click()}>choose one</button>:
        logs, metrics or traces, as an OpenTelemetry SDK, a collector's file exporter or vigil's own “Download as OTLP JSON” writes them.</p>
      <input type="file" accept=".json,.jsonl,application/json" ref=${input} style="display: none" onChange=${e => { open(e.target.files[0]); e.target.value = ''; }} />
      <p class="muted" style="margin-bottom: 0">The file is only shown here, nothing of it is stored. Up to 10 MB.</p>
      ${busy && html`<p class="muted">Reading…</p>`}
      <${ErrorBox} error=${error} />
    </div>
    ${v && html`<div class="panel"><strong>${file.name}</strong>: ${fmtNum(v.logs_total)} log lines · ${fmtNum(v.metrics.length)} series · ${fmtNum(v.traces.length)} traces
      ${v.notes.map(n => html`<div class="muted">${n}</div>`)}</div>`}
    ${chart && html`<h2 class="section">Metrics</h2>
      ${v.metrics.length > MAX_SERIES && html`<div class="notice">Showing the first ${MAX_SERIES} of ${v.metrics.length} series.</div>`}
      <div class="panel"><${Chart} result=${chart} /></div>
      <div class="panel flush"><table><thead><tr><th>Series (${v.metrics.length})</th><th style="text-align: right">Points</th><th style="text-align: right">Last value</th></tr></thead>
        <tbody>${chart.series.map((s, i) => html`<tr><td class="mono"><span class="dot" style="background: ${COLORS[i % COLORS.length]}"></span>${seriesName(s.metric)}</td>
          <td class="num mono">${s.values.length}</td><td class="num mono">${fmtNum(s.values[s.values.length - 1][1])}</td></tr>`)}</tbody></table></div>`}
    ${traces.length > 0 && html`<h2 class="section">Traces</h2>${traces.map(t => html`
      <div class="panel"><strong>${t.view.root.service}</strong> ${t.view.root.name} · ${fmtUnit(t.view.total / 1000, 'seconds')} · ${t.view.order.length} spans ·
        ${new Date(t.view.t0).toLocaleString()} · <span class="mono muted">${t.id}</span>
        ${t.view.errors > 0 && html` · <span class="error-text">${t.view.errors} failed</span>`}</div>
      <${Waterfall} view=${t.view} />`)}`}
    ${v && v.logs.length > 0 && html`<h2 class="section">Log lines</h2>
      ${filters.length > 0 && html`<div class="row" style="margin-bottom: 8px; justify-content: flex-start">${filters.map(([k, val, ex]) => html`
        <span class="chip mono">${ex ? 'not ' : ''}${k}=${val} <button class="link" aria-label="Remove this filter" onClick=${() => setFilters(filters.filter(f => f[0] !== k || f[1] !== val))}>×</button></span>`)}
        <span class="muted">${lines.length} of ${v.logs.length} lines</span></div>`}
      <div class="panel flush logs">${lines.map((r, i) => html`<${LogRow} key=${i + r._time} row=${r} onFilter=${filter} imported />`)}
        ${lines.length === 0 && html`<div class="empty">No line matches the filters.</div>`}</div>`}`;
}
