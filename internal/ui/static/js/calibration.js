import { html, useState, api, useLoad, Badge, ErrorBox, ago } from './lib.js';
import { BacktestDialog } from './backtest.js';

// Calibration: how the alert rules really behaved over the last days, read
// from the ALERTS series, with the rules that need a look first.

const VERDICTS = {
  failing: ['bad', 'failing', 'The rule cannot be evaluated now: it alerts on nothing.'],
  always: ['bad', 'always firing', 'Firing more than half of the time: people learn to ignore it. Raise the threshold, or fix what it points at.'],
  noisy: ['warn', 'noisy', 'More than three firings a day. Give it a longer "for", a higher threshold, or route it to a quieter contact.'],
  flapping: ['warn', 'flapping', 'Most firings are over within five minutes. A longer "for" or "keep_firing_for" calms it.'],
  never: ['off', 'never fired', 'Not in this range, or not since it was added. Check that it can fire: a backtest over a known bad day shows it.'],
};

const dur = s => !(s > 0) ? '' : s < 120 ? `${Math.round(s)}s` : s < 7200 ? `${Math.round(s / 60)}m` : s < 172800 ? `${(s / 3600).toFixed(1).replace(/\.0$/, '')}h` : `${(s / 86400).toFixed(1).replace(/\.0$/, '')}d`;

export function Calibration() {
  const [range, setRange] = useState('7d');
  const [all, setAll] = useState(false);
  const [backtest, setBacktest] = useState(null);
  const { data, error } = useLoad(() => api('/api/v1/rules/calibration?range=' + range), [range]);
  const days = { '1d': 1, '7d': 7, '30d': 30 }[range];
  const rules = data ? data.rules : null;
  const problems = rules ? rules.filter(r => r.verdicts.some(v => v !== 'never')) : [];
  const never = rules ? rules.filter(r => r.verdicts.length === 1 && r.verdicts[0] === 'never') : [];
  // By default the rules that need a look; the ones that never fired are
  // listed by name below, as they are usually many.
  const shown = rules ? (all ? rules : rules.filter(r => r.verdicts.some(v => v !== 'never'))) : [];
  const perDay = n => { const v = n / days; return v >= 10 ? Math.round(v) : v.toFixed(1).replace(/\.0$/, ''); };

  return html`
    <div class="row" style="margin-bottom: 14px; gap: 8px">
      <span>Over the last</span>
      <select aria-label="Range" value=${range} onChange=${e => setRange(e.target.value)}>
        <option value="1d">day</option><option value="7d">7 days</option><option value="30d">30 days</option></select>
      <span class="spacer"></span>
      <label style="font-size: 13px"><input type="checkbox" checked=${all} onChange=${e => setAll(e.target.checked)} /> Show the rules that are fine too</label>
    </div>
    <${ErrorBox} error=${error} />
    ${rules && html`<p class="muted" style="margin-top: 0">${problems.length === 0 ? 'No rule was noisy, flapping, always firing or failing.'
      : `${problems.length} rule${problems.length > 1 ? 's need' : ' needs'} a look.`}
      ${' '}${rules.filter(r => r.verdicts.includes('never')).length} of ${rules.length} never fired.
      ${!data.flaps_counted && ` Read at one point every ${dur(data.step_seconds)}: very short firings may not show, and short ones are not counted. Choose 7 days for those.`}</p>`}
    <div class="panel flush" style="overflow-x: auto">${!rules ? html`<div class="empty">Loading…</div>` : shown.length === 0
      ? html`<div class="empty">Nothing needs a look.</div>`
      : html`<table>
        <thead><tr><th>Rule</th><th>Verdict</th><th class="num" title="Separate firings, over all the alerts (label sets) the rule made">Firings</th>
          <th class="num">a day</th><th class="num" title="Firings over within five minutes">Short</th>
          <th class="num" title="Pending, then gone without firing: the rule's 'for' kept these quiet">Kept quiet</th>
          <th class="num" title="Share of the time at least one of its alerts was firing">Firing</th><th class="num">Median</th><th>Last</th><th></th></tr></thead>
        <tbody>${shown.map(r => html`<tr>
          <td><strong>${r.alert}</strong>${r.severity && html` <span class="muted">${r.severity}</span>`}
            <div class="muted" style="font-size: 12px">${r.group}${r.for > 0 && ` · for ${dur(r.for)}`}${r.series > 1 ? ` · ${r.series} alerts` : ''}</div>
            ${r.error && html`<div class="error" style="font-size: 12px">${r.error}</div>`}</td>
          <td>${r.verdicts.length === 0 ? html`<${Badge} kind="ok">fine<//>` : r.verdicts.map(v => html`<span title=${VERDICTS[v][2]}><${Badge} kind=${VERDICTS[v][0]}>${VERDICTS[v][1]}<//></span> `)}</td>
          <td class="num">${r.firings}</td>
          <td class="num muted">${r.firings ? perDay(r.firings) : ''}</td>
          <td class="num">${data.flaps_counted && r.flaps || ''}</td>
          <td class="num">${r.blips || ''}</td>
          <td class="num">${r.share > 0 ? (r.share < 0.01 ? '<1%' : Math.round(r.share * 100) + '%') : ''}</td>
          <td class="num muted">${dur(r.median_seconds)}</td>
          <td class="muted" style="white-space: nowrap">${!r.last_firing ? '' : new Date(r.last_firing) >= new Date(data.to) - data.step_seconds * 1000 ? 'firing now' : ago(r.last_firing)}</td>
          <td style="text-align: right">${r.type === 'metrics' && html`<button class="small" title="Replay it with another threshold or 'for'" onClick=${() => setBacktest(r)}>Backtest</button>`}</td>
        </tr>`)}</tbody></table>`}</div>
    ${!all && never.length > 0 && html`<details class="panel" style="font-size: 13px"><summary style="cursor: pointer">${never.length} rule${never.length > 1 ? 's' : ''} never fired in this range</summary>
      <p class="muted" style="margin: 8px 0">${VERDICTS.never[2]}</p>
      <div style="line-height: 1.9">${never.map(r => html`<span class="mono" style="margin-right: 14px; white-space: nowrap" title=${r.group}>${r.alert}${r.error ? ' (failing)' : ''}</span>`)}</div></details>`}
    <p class="muted">From the <code>ALERTS</code> series the rules write at every evaluation, so silences and maintenance do not hide anything here.
      Hover a verdict for what to do about it.</p>
    ${backtest && html`<${BacktestDialog} rule=${{ name: backtest.alert, query: backtest.query, duration: backtest.for, keepFiringFor: backtest.keep_firing_for }}
      interval=${backtest.interval} onClose=${() => setBacktest(null)} />`}`;
}
