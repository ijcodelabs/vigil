import { html, useState, useMemo, api, useLoad, ErrorBox, fmtNum } from './lib.js';

// Continuous profiling: what a service's processes spent their CPU time
// on, from the profiler module's folded stacks (rows of the log store,
// added up over the range by the server).

// flameTree turns stacks (root first) into a tree of {name, value, children}.
export function flameTree(stacks) {
  const root = { name: 'all', value: 0, children: new Map() };
  for (const s of stacks) {
    root.value += s.samples;
    let node = root;
    for (const f of s.frames) {
      let child = node.children.get(f);
      if (!child) { child = { name: f, value: 0, children: new Map() }; node.children.set(f, child); }
      child.value += s.samples;
      node = child;
    }
  }
  return root;
}

// flameRows lays the tree out as rows of bars, depth by depth: each bar's
// start and width are shares of the focused node, children sorted by name
// so the same stack sits in the same place from one load to the next.
// Bars narrower than minShare are left out (they are unreadable).
export function flameRows(focus, path, minShare = 0.002) {
  const rows = [];
  // The focused node's ancestors, full width, so the way back is visible.
  path.forEach((n, i) => { rows[i] = [{ node: n, x: 0, w: 1, ancestor: true }]; });
  const lay = (node, depth, x, total) => {
    (rows[depth] ||= []).push({ node, x, w: node.value / total });
    let cx = x;
    for (const c of [...node.children.values()].sort((a, b) => (a.name < b.name ? -1 : 1))) {
      const w = c.value / total;
      if (w >= minShare) lay(c, depth + 1, cx, total);
      cx += w;
    }
  };
  lay(focus, path.length, 0, focus.value);
  return rows;
}

// A stable colour per frame: warm for code, blue for the kernel, grey for
// native frames named only by their file (a shared library; older rows
// also carry the offset).
function color(name) {
  if (name.endsWith(' [k]')) return 'hsl(210, 55%, 62%)';
  if (/\+0x[0-9a-f]+$|\.so(\.[0-9.]+)?$/.test(name)) return 'hsl(30, 8%, 62%)';
  let h = 0;
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0;
  return `hsl(${10 + (h % 40)}, ${60 + (h % 20)}%, ${55 + (h % 12)}%)`;
}

export function Profile({ name, range, win }) {
  const [kind, setKind] = useState('');
  const [focusPath, setFocusPath] = useState([]); // frame names from the root
  const [search, setSearch] = useState('');
  const { data, error } = useLoad(async () => {
    const [from, to] = win();
    const p = new URLSearchParams({ service: name, start: Math.floor(from), end: Math.ceil(to) });
    const kinds = await api('/api/v1/profiles/services?' + p);
    const k = kind || kinds[0]?.kind || '';
    if (!kinds.length) return { kinds, total: 0, stacks: [] };
    if (k) p.set('kind', k);
    const r = await api('/api/v1/profiles/stacks?' + p);
    return { kinds, kind: k, ...r };
  }, [range, name, kind], 60000);
  const tree = useMemo(() => (data ? flameTree(data.stacks) : null), [data]);
  if (error) return html`<h2 class="section">Profile</h2><${ErrorBox} error=${error} />`;
  if (!data || data.total === 0) return null; // no profiler on this service's hosts: nothing to show
  // Follow the focus path as far as it still exists in this load.
  const path = [];
  let focus = tree;
  for (const f of focusPath) {
    const next = focus.children.get(f);
    if (!next) break;
    path.push(focus);
    focus = next;
  }
  const rows = flameRows(focus, path);
  const total = tree.value;
  const match = search.trim().toLowerCase();
  const matched = match ? [...data.stacks].filter(s => s.frames.some(f => f.toLowerCase().includes(match))).reduce((a, s) => a + s.samples, 0) : 0;
  const pct = v => (100 * v / total).toFixed(v / total < 0.1 ? 1 : 0) + '%';
  const unit = data.kinds.find(k => k.kind === data.kind)?.kind === 'off_cpu' ? 'time off CPU' : 'CPU samples';
  return html`
    <h2 class="section">Profile</h2>
    <div class="row" style="margin-bottom: 8px">
      ${data.kinds.length > 1 && html`<select value=${data.kind} onChange=${e => { setKind(e.target.value); setFocusPath([]); }} aria-label="Profile kind">
        ${data.kinds.map(k => html`<option value=${k.kind}>${k.kind === 'off_cpu' ? 'Off CPU' : 'CPU'}</option>`)}</select>`}
      <input type="search" placeholder="Highlight frames…" value=${search} onInput=${e => setSearch(e.target.value)} style="width: 220px" aria-label="Highlight frames" />
      ${match && html`<span class="muted">${pct(matched)} of ${unit} pass through a match</span>`}
      <span class="spacer"></span>
      ${focusPath.length > 0 && html`<button class="small" onClick=${() => setFocusPath([])}>Whole profile</button>`}
      <span class="muted">${fmtNum(total)} ${unit}</span>
    </div>
    <div class="panel flame" role="img" aria-label=${`Flame graph of ${name}`}>
      ${rows.map((row, depth) => html`<div class="flame-row">${row.map(b => html`
        <div class=${'flame-bar' + (b.ancestor ? ' ancestor' : '') + (match && b.node.name.toLowerCase().includes(match) ? ' hit' : '') + (match && !b.node.name.toLowerCase().includes(match) ? ' dim' : '')}
          style=${`left: ${100 * b.x}%; width: ${100 * b.w}%; background: ${color(b.node.name)}`}
          title=${`${b.node.name}\n${fmtNum(b.node.value)} (${pct(b.node.value)})`}
          onClick=${() => {
            if (b.ancestor) { setFocusPath(focusPath.slice(0, depth)); return; }
            // The bar's frames from the root: the focus path, then down the rows.
            const names = [];
            let n = b.node, d = depth;
            for (; d > path.length; d--) { names.unshift(n.name); n = parent(rows, d, n); }
            setFocusPath(n === focus ? [...focusPath, ...names] : focusPath);
          }}>${b.w > 0.02 ? b.node.name : ''}</div>`)}</div>`)}
    </div>
    <p class="muted">Every process of this service, sampled from the kernel by the <code>profiler</code> module; widths are shares of${' '}
      ${unit}. Click a frame to look only at what runs under it. Native code is not named on the host and shows as its file (<code>libc.so.6</code>). <a href="/docs/modules#profiler-continuous-profiling" target="_blank" rel="noopener">How</a></p>`;
}

// parent finds the bar in the row above whose children include node.
function parent(rows, depth, node) {
  for (const b of rows[depth - 1] || []) {
    for (const c of b.node.children.values()) if (c === node) return b.node;
  }
  return null;
}
