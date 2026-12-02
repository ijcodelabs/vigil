import { html, useState, useEffect, api, Chips, ErrorBox, Dialog, fmtNum, fmtUnit } from './lib.js';

// Backtest runs a metric alert rule over the past (POST /api/v1/rules/backtest)
// and shows how often it would have fired. The server replays the rule with
// the code that runs it live, so `for` and `keep_firing_for` count the same.

const RANGES = [[24, 'last day'], [72, 'last 3 days'], [168, 'last 7 days']];
const when = iso => new Date(iso).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
const plural = (n, one, many) => `${fmtNum(n)} ${n === 1 ? one : many}`;

export function Backtest({ expr, hold = '', keep = '', interval = '', auto = false }) {
  const [hours, setHours] = useState(72);
  const [res, setRes] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [ran, setRan] = useState(null); // what the shown result was for

  const run = async () => {
    setBusy(true); setError(null);
    const req = { expr, for: hold, keep_firing_for: keep, interval, hours };
    try { setRes(await api('/api/v1/rules/backtest', { method: 'POST', body: req })); setRan(JSON.stringify(req)); }
    catch (e) { setError(e.message); setRes(null); }
    setBusy(false);
  };
  useEffect(() => { if (auto && expr.trim()) run(); }, [hours]);
  const stale = res && ran !== JSON.stringify({ expr, for: hold, keep_firing_for: keep, interval, hours });

  return html`<div class="panel" style="margin: 0 0 12px">
    <div class="row" style="align-items: center">
      <strong>Backtest</strong><span class="muted">how often it would have fired over the</span>
      <select aria-label="How far back" value=${hours} onChange=${e => setHours(Number(e.target.value))}>
        ${RANGES.map(([h, l]) => html`<option value=${h}>${l}</option>`)}</select>
      <span class="spacer"></span>
      <button type="button" class="small" disabled=${busy || !expr.trim()} onClick=${run}>${busy ? 'Running…' : res ? 'Run again' : 'Run'}</button>
    </div>
    <${ErrorBox} error=${error} />
    ${res && html`<div style=${stale ? 'opacity: .55' : ''}>
      ${stale && html`<div class="muted" style="font-size: 12.5px; margin-top: 6px">The rule changed since this ran.</div>`}
      <${Summary} res=${res} hold=${JSON.parse(ran).for} />
      ${res.total > 0 && html`<${Strip} res=${res} />
        <table class="fixed" style="margin-top: 8px; font-size: 12.5px">
          <thead><tr><th>Labels</th><th style="width: 130px">Fired</th><th style="width: 90px">Lasted</th><th style="width: 90px; text-align: right">Peak</th></tr></thead>
          <tbody>${res.firings.map(f => html`<tr>
            <td><${Chips} labels=${f.labels} skip=${[]} />${Object.keys(f.labels).length === 0 && html`<span class="muted">(no labels)</span>`}</td>
            <td style="white-space: nowrap">${when(f.started)}</td>
            <td style="white-space: nowrap">${fmtUnit(f.lasted_seconds, 'seconds')}${f.ended ? '' : html` <span class="muted">· still</span>`}</td>
            <td class="num mono">${fmtNum(f.peak)}</td></tr>`)}</tbody></table>
        ${res.total > res.shown && html`<div class="muted" style="font-size: 12px">The newest ${res.shown} of ${res.total} are listed.</div>`}`}
    </div>`}
  </div>`;
}

function Summary({ res, hold }) {
  const step = fmtUnit(res.step_seconds, 'seconds');
  return html`<div style="margin-top: 8px">
    ${res.total === 0 ? html`It would <strong>not have fired</strong> between ${when(res.from)} and ${when(res.to)}.`
      : html`It would have fired <strong>${plural(res.total, 'time', 'times')}</strong>${' '}
        (${plural(res.alerts, 'alert', 'different alerts')}), for ${fmtUnit(res.firing_seconds, 'seconds')} in all${res.firing_now ? html`, and ${res.firing_now === 1 ? 'one would be' : `${res.firing_now} would be`} firing now` : ''}.`}
    ${res.blips > 0 && html` The condition was met ${plural(res.blips, 'more time', 'more times')} without lasting ${hold || 'one evaluation'}${hold && html`: that is what <code>for</code> kept quiet`}.`}
    <div class="muted" style="font-size: 12px; margin-top: 4px">
      ${plural(res.evaluations, 'evaluation', 'evaluations')}, one every ${step}${res.coarse ? ' (fewer than the rule runs, so short firings may be missed)' : ''}; the expression returned ${plural(res.series, 'series', 'series')}.
      Silences, maintenance windows and ignores are not taken into account.</div>
  </div>`;
}

// Strip draws when alerts fired over the range, one bar for all of them.
function Strip({ res }) {
  const from = new Date(res.from).getTime(), to = new Date(res.to).getTime(), span = Math.max(1, to - from);
  const x = t => Math.max(0, Math.min(100, ((t - from) / span) * 100));
  return html`<div style="margin-top: 8px">
    <svg viewBox="0 0 100 6" preserveAspectRatio="none" style="width: 100%; height: 14px; display: block; background: var(--border); border-radius: 3px" role="img" aria-label="When it would have fired">
      ${res.firings.map(f => {
        const a = x(new Date(f.started).getTime()), b = x(f.ended ? new Date(f.ended).getTime() : to);
        return html`<rect x=${a} y="0" width=${Math.max(0.3, b - a)} height="6" fill="var(--bad)"><title>${when(f.started)} · ${fmtUnit(f.lasted_seconds, 'seconds')}</title></rect>`;
      })}</svg>
    <div class="row muted" style="font-size: 11.5px; margin-top: 2px"><span>${when(res.from)}</span><span class="spacer"></span><span>${when(res.to)}</span></div>
  </div>`;
}

// BacktestDialog backtests a rule as it is in the rule file, with its
// expression and `for` open to change; nothing is saved from here.
export function BacktestDialog({ rule, interval, onClose }) {
  const [expr, setExpr] = useState(rule.query);
  // 300 → 5m, as a rule file would say it.
  const secs = s => !(s > 0) ? '' : s % 3600 === 0 ? `${s / 3600}h` : s % 60 === 0 ? `${s / 60}m` : `${s}s`;
  const [hold, setHold] = useState(secs(rule.duration));
  return html`<${Dialog} title=${`Backtest ${rule.name}`} wide onClose=${onClose}>
    <div class="field"><label>Expression</label>
      <textarea rows="3" spellcheck="false" aria-label="Expression" value=${expr} onInput=${e => setExpr(e.target.value)}></textarea></div>
    <div class="row" style="align-items: flex-end">
      <div class="field"><label>It has to last (for)</label>
        <input value=${hold} onInput=${e => setHold(e.target.value.trim())} placeholder="e.g. 5m" style="width: 120px" /></div>
      <div class="muted" style="font-size: 12.5px; margin-bottom: 14px">Changes here are only for the backtest; edit the rule file to keep them.</div>
    </div>
    <${Backtest} expr=${expr} hold=${hold} keep=${secs(rule.keepFiringFor)} interval=${secs(interval)} auto />
    <div class="actions"><button type="button" onClick=${onClose}>Close</button></div>
  <//>`;
}
