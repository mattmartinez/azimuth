(() => {
  'use strict';

  const EXPECTED_SCHEMA = 1;
  const SYM = { live: '◆', sup: '○', pruned: '×', radar: '◇', testing: '◐' };
  const ALLOWED_SCHEMES = new Set(['https:', 'http:', 't3-thread:']);

  let DATA = null;
  let STATUS = null;
  let treeError = null;
  let statusError = null;

  let focusId = null;
  let overview = false;
  let selectedStepId = null;
  let snapshotMode = false;
  let openModalState = null; // { kind: 'step'|'branch'|'knob'|'health', id?: string }

  const $ = (sel) => document.querySelector(sel);

  function esc(val) {
    return String(val ?? '—').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;',
    }[c]));
  }

  function safeUrl(raw) {
    if (!raw || typeof raw !== 'string') return null;
    try {
      const u = new URL(raw.trim());
      return ALLOWED_SCHEMES.has(u.protocol) ? u.href : null;
    } catch {
      return null;
    }
  }

  function mark(state) {
    const s = SYM[state] ? state : 'sup';
    return `<span class="mark ${s}">${SYM[s]}</span>`;
  }

  function fmtTs(ts) {
    if (!ts) return '—';
    return String(ts).replace('T', ' ').replace(/Z$/, ' UTC');
  }

  function workstationFamilies() {
    return (DATA?.families || []).filter((x) => x.host_role !== 'laptop');
  }

  function laptopFamilies() {
    return (DATA?.families || []).filter((x) => x.host_role === 'laptop');
  }

  function currentFamily() {
    if (!DATA?.families?.length) return null;
    return DATA.families.find((x) => x.id === focusId) || DATA.families[0];
  }

  function knobLabel(key) {
    for (const [, knobs] of DATA?.groups || []) {
      for (const [k, label] of knobs) {
        if (k === key) return label;
      }
    }
    return key;
  }

  function radarsOf(fam) {
    return (fam.branches || []).filter((b) => b.state === 'radar');
  }

  function prunesOf(fam) {
    return (fam.branches || []).filter((b) => b.state === 'pruned');
  }

  function changesForKnob(fam, key) {
    return (fam.steps || []).filter((s) => s.changes && key in s.changes);
  }

  function activeStepId(fam) {
    return selectedStepId ?? (fam.steps?.length ? fam.steps[fam.steps.length - 1].id : null);
  }

  function valueAt(fam, key) {
    const lastId = fam.steps?.length ? fam.steps[fam.steps.length - 1].id : null;
    if (!snapshotMode || !selectedStepId || selectedStepId === lastId) {
      return fam.values?.[key] ?? '—';
    }
    const step = (fam.steps || []).find((s) => s.id === selectedStepId);
    if (step?.effective_config && key in step.effective_config) {
      return step.effective_config[key] ?? '—';
    }
    return step?.changes?.[key]?.[1] ?? '—';
  }

  function isBadSource(src) {
    const st = String(src?.state || 'unknown').toLowerCase();
    return ['degraded', 'broken', 'quiet', 'needs_matt', 'error', 'stale'].includes(st) || Boolean(src?.last_error);
  }

  function hasHealthWarning() {
    if (statusError || !STATUS) return true;
    const ov = String(STATUS.overall || '').toLowerCase();
    if (ov !== 'ok') return true;
    if (STATUS.validation_error) return true;
    return (STATUS.sources || []).some(isBadSource);
  }

  function healthySourceCount() {
    return (STATUS?.sources || []).filter((s) => String(s.state || '').toLowerCase() === 'ok' && !s.last_error).length;
  }

  function sourceBadge(src) {
    const st = String(src?.state || 'unknown').toLowerCase();
    if (st === 'broken' || st === 'needs_matt' || st === 'error') return [`× ${st.toUpperCase()}`, 'pruned'];
    if (st === 'quiet') return ['◐ SILENT', 'testing'];
    if (st === 'degraded' || st === 'stale' || st === 'warning') return [`◐ ${st.toUpperCase()}`, 'testing'];
    if (st === 'ok') return ['◆ OK', 'live'];
    return ['○ UNKNOWN', 'quiet'];
  }

  function renderHeader() {
    const ws = DATA.rig?.workstation || {};
    const lap = DATA.rig?.laptop || {};
    const wsFams = workstationFamilies();
    const lapFams = laptopFamilies();
    const wsLabel = [ws.gpu, ws.vram_gib ? `${ws.vram_gib} GB` : null].filter(Boolean).join(' · ') || 'Primary Host';
    const lapLabel = [lap.chip, lap.unified_memory_gib ? `${lap.unified_memory_gib} GB` : null].filter(Boolean).join(' · ') || 'Companion';
    const wsNames = wsFams.map((x) => x.short_name || x.name).join(' · ') || '—';
    const totalRadar = (DATA.families || []).reduce((acc, x) => acc + radarsOf(x).length, 0);
    const awaiting = (DATA.families || []).reduce(
      (acc, x) => acc + radarsOf(x).filter((b) => b.idea_stage === 'runs_on_hardware' && !b.block).length,
      0
    );

    const lapCell = lapFams.length
      ? lapFams.map((lf) => `<button type="button" data-action="choose" data-id="${esc(lf.id)}">${mark('live')} ${esc(lf.name)}</button>`).join(' <span class="quiet">·</span> ')
      : `<span class="quiet">—</span>`;

    return `
      <header class="top">
        <div class="brand">
          <img class="brand-mark" src="azimuth-mark.svg" alt="Azimuth">
          <div>
            <strong>Azimuth</strong>
            <small>MODEL LINEAGE</small>
          </div>
        </div>
        <div class="headcell">
          <span class="caps">Workstation / ${esc(wsLabel)}</span>
          <strong title="${esc(wsNames)}">${mark('live')} ${esc(wsNames)}</strong>
        </div>
        <div class="headcell">
          <span class="caps">Companion / ${esc(lapLabel)}</span>
          ${lapCell}
        </div>
        <div class="headcell">
          <span class="caps">On radar</span>
          <strong class="number">${esc(totalRadar)}</strong>
        </div>
        <div class="headcell">
          <span class="caps">Testable now</span>
          <strong class="number">${awaiting > 0 ? esc(awaiting) : '—'}</strong>
        </div>
      </header>
    `;
  }

  function renderSwitcher() {
    const wsFams = workstationFamilies();
    return `
      <nav class="familybar" aria-label="Model families">
        ${wsFams.map((x) => `
          <button type="button" class="family ${!overview && focusId === x.id ? 'active' : ''}" data-action="choose" data-id="${esc(x.id)}">
            <div class="name">${esc(x.name)}</div>
            <div class="sub">${esc(x.summary)}</div>
            <div class="bottom">
              <span class="live">${mark('live')} LIVE</span>
              <span class="radar">◇ ${radarsOf(x).length} RADAR</span>
            </div>
          </button>
        `).join('')}
        <button type="button" class="allbtn ${overview ? 'active' : ''}" data-action="overview">
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" aria-hidden="true">
            <rect x="3" y="3" width="7" height="7" rx="1"/>
            <rect x="14" y="3" width="7" height="7" rx="1"/>
            <rect x="3" y="14" width="7" height="7" rx="1"/>
            <rect x="14" y="14" width="7" height="7" rx="1"/>
          </svg>
          All ${wsFams.length}
        </button>
      </nav>
    `;
  }

  function renderLegend() {
    const pairs = [
      ['live', 'Live'],
      ['sup', 'Superseded'],
      ['pruned', 'Pruned'],
      ['testing', 'Testing'],
      ['radar', 'On radar'],
    ];
    return `<div class="legend">${pairs.map(([s, label]) => `<span>${mark(s)} ${label}</span>`).join('')}</div>`;
  }

  function renderHeading(fam) {
    const wsCount = workstationFamilies().length;
    return `
      <div class="heading">
        <div>
          <div class="caps">${overview ? 'Workstation / live inventory' : 'Configuration / evolution'}</div>
          <h1>${overview ? `${wsCount} live model profiles` : esc(fam.name)}</h1>
          <div class="subtitle">${
            overview
              ? 'Select a family to inspect its full configuration and history.'
              : `${esc(fam.desc)} · ${(fam.steps || []).length} recorded steps · ${radarsOf(fam).length} on radar`
          }</div>
        </div>
        ${renderLegend()}
      </div>
    `;
  }

  function renderChip(branch) {
    const st = SYM[branch.state] ? branch.state : 'radar';
    return `<button type="button" class="chip ${st}" data-action="modal" data-kind="branch" data-id="${esc(branch.id)}" title="${esc(branch.title)}">${SYM[st]} ${esc(branch.title)}</button>`;
  }

  function renderSpine(fam) {
    const prunes = prunesOf(fam);
    const radars = radarsOf(fam);
    return `
      <section class="spine">
        <div class="sectionhead">
          <strong>Evolution spine</strong>
          <span>SELECT A STEP TO INSPECT ITS KNOBS</span>
        </div>
        <div class="steps">
          ${(fam.steps || []).map((s, i) => {
            const st = SYM[s.state] ? s.state : 'sup';
            const nChanges = Object.keys(s.changes || {}).length;
            const forks = prunes.filter((b) => b.parent === s.id);
            return `
              <div class="step ${st} ${activeStepId(fam) === s.id ? 'active' : ''}">
                <button type="button" class="node" data-action="modal" data-kind="step" data-id="${esc(s.id)}" aria-label="${esc(s.title)}">${SYM[st]}</button>
                <strong title="${esc(s.title)}">${esc(s.title)}</strong>
                <small>${String(i + 1).padStart(2, '0')} / ${nChanges ? `${nChanges} knob${nChanges === 1 ? '' : 's'}` : st === 'live' ? 'LIVE' : '—'}</small>
                ${forks.length ? `
                  <div class="fork-zone">
                    ${forks.map((b) => `<button type="button" class="fork" data-action="modal" data-kind="branch" data-id="${esc(b.id)}" aria-label="Pruned experiment: ${esc(b.title)}">× ${esc(b.title)}</button>`).join('')}
                  </div>
                ` : ''}
              </div>
            `;
          }).join('')}
          <div class="future">
            <span class="caps">Candidates</span>
            ${radars.length ? radars.map(renderChip).join('') : '<span class="quiet tiny">—</span>'}
          </div>
        </div>
      </section>
    `;
  }

  function renderSetting(fam, key, label) {
    if ((fam.na || []).includes(key)) return '';
    const hist = changesForKnob(fam, key);
    const last = hist.length ? hist[hist.length - 1] : null;
    const branches = (fam.branches || []).filter((b) => b.key === key);
    const val = valueAt(fam, key);
    const isHighlighted = Boolean(selectedStepId && hist.some((s) => s.id === selectedStepId));

    return `
      <div class="setting ${hist.length ? 'changed' : ''} ${isHighlighted ? 'highlight' : ''}">
        <div class="setrow">
          <span class="label">${esc(label)}</span>
          ${hist.length ? `
            <button type="button" data-action="modal" data-kind="knob" data-id="${esc(key)}" title="Inspect ${esc(label)} history">
              <span class="value ${val === '—' ? 'unknown' : ''}">${esc(val)}</span>
              <span class="count">×${hist.length}</span>
            </button>
          ` : `<span class="value ${val === '—' ? 'unknown' : ''}">${esc(val)}</span>`}
        </div>
        ${hist.length || branches.length ? `
          <div class="trail">
            ${last ? `<button type="button" class="diff" data-action="modal" data-kind="step" data-id="${esc(last.id)}">${esc(last.changes[key][0])} → ${esc(last.changes[key][1])}</button>` : ''}
            ${branches.map(renderChip).join('')}
          </div>
        ` : ''}
      </div>
    `;
  }

  function renderGroup(fam, idx) {
    const entry = (DATA.groups || [])[idx];
    if (!entry) return '';
    const [title, knobs] = entry;
    const visible = knobs.filter(([k]) => !(fam.na || []).includes(k));
    if (!visible.length) return '';
    return `
      <section class="group">
        <div class="ghead">
          <strong>${esc(title)}</strong>
          <span>${String(visible.length).padStart(2, '0')} KNOB${visible.length === 1 ? '' : 'S'}</span>
        </div>
        ${visible.map(([k, l]) => renderSetting(fam, k, l)).join('')}
      </section>
    `;
  }

  function renderSheet(fam) {
    const lastId = fam.steps?.length ? fam.steps[fam.steps.length - 1].id : null;
    const viewingOld = Boolean(selectedStepId && selectedStepId !== lastId);
    const groupCount = (DATA.groups || []).length;
    const columns = groupCount === 7
      ? [[0, 1, 2], [3, 4], [5, 6]]
      : [0, 1, 2].map((colIdx) =>
          (DATA.groups || []).map((_, idx) => idx).filter((idx) => idx % 3 === colIdx)
        );

    return `
      ${(fam.config_drift || []).length ? `
        <div class="drift-banner">
          <span>⚠ Router drift detected vs live config: ${esc(fam.config_drift.join('; '))}</span>
        </div>
      ` : ''}
      <div class="sheet-head">
        <strong>${snapshotMode && viewingOld ? 'Recorded configuration at selected step' : 'Active configuration'}</strong>
        <small>
          ${snapshotMode && viewingOld ? 'Inherited historical snapshot · click any knob to trace changes' : '×n documented changes · select a value to inspect'}
          ${viewingOld && !snapshotMode ? `<button type="button" class="inline-action" data-action="snapshot">Inspect snapshot</button>` : ''}
          ${selectedStepId ? `<button type="button" class="inline-action" data-action="return-live">Return to live</button>` : ''}
        </small>
      </div>
      <div class="sheet">
        ${columns.map((col) => `<div class="col">${col.map((idx) => renderGroup(fam, idx)).join('')}</div>`).join('')}
      </div>
      ${(fam.na || []).length ? `<div class="architecture-note">${fam.na.length} inapplicable architecture-specific knobs hidden</div>` : ''}
    `;
  }

  function renderStats(fam) {
    const metricOrder = ['Throughput', 'Pass rate', 'VRAM / RAM', 'Cache hit rate', 'Uncensored score', 'Cold start'];
    const extraLabels = (fam.stats || []).map((r) => r[0]).filter((lbl) => !metricOrder.includes(lbl));
    const labels = [...metricOrder, ...extraLabels];
    const statMap = Object.fromEntries(fam.stats || []);

    return `
      <aside class="stats">
        <div class="caps">${mark('live')} Live build / measured</div>
        <h2>${esc(fam.name)}</h2>
        <div class="desc">${esc(fam.desc)}</div>
        <div class="hero">
          <div class="caps">Benchmark time</div>
          <div class="number">${esc(fam.hero || '—')} <span class="unit">${fam.hero && fam.hero !== '—' ? esc(fam.unit || '') : ''}</span></div>
          <div class="delta ${fam.hero && fam.hero !== '—' ? 'live' : ''}">${esc(fam.delta || 'No workbench timing recorded for this revision')}</div>
        </div>
        <div class="caps">Live metrics</div>
        ${labels.map((lbl) => `
          <div class="metric">
            <span>${esc(lbl)}</span>
            <span>${esc(statMap[lbl] ?? '—')}</span>
          </div>
        `).join('')}
        ${(fam.recent || []).length ? `
          <div class="recent">
            <div class="caps">Recorded step results / prior revisions</div>
            ${fam.recent.map(([stTitle, summary]) => `
              <div class="r">
                <small>${esc(stTitle)}</small>
                <b>${esc(summary)}</b>
              </div>
            `).join('')}
          </div>
        ` : ''}
        <div class="foot">Live statistics stay anchored to the active build while inspecting historical steps. Numbers come strictly from benchmark files; unreported fields display as —.</div>
      </aside>
    `;
  }

  function renderOverview() {
    const wsFams = workstationFamilies();
    return `
      <div class="overview">
        ${wsFams.map((fam) => {
          const previewKeys = (fam.overview_keys || ['base', 'quant', 'build', 'context', 'draft'])
            .filter((k) => !(fam.na || []).includes(k))
            .slice(0, 5);
          return `
            <button type="button" class="ovcard" data-action="choose" data-id="${esc(fam.id)}">
              <div class="ovtop">
                <h3>${esc(fam.name)}</h3>
                <span class="live tiny">◆ LIVE</span>
              </div>
              <div class="muted tiny">${esc(fam.desc)}</div>
              <div class="ovhero">${esc(fam.summary)}</div>
              <div class="ovpath">
                ${(fam.steps || []).map((s, i) => `${i ? '<i></i>' : ''}<span class="${SYM[s.state] ? s.state : 'sup'}" title="${esc(s.title)}">${SYM[s.state] || '○'}</span>`).join('')}
                ${radarsOf(fam).length ? '<i></i><span class="radar">◇</span>' : ''}
              </div>
              ${previewKeys.map((k) => `
                <div class="ovrow">
                  <span>${esc(knobLabel(k))}</span>
                  <b>${esc(fam.values?.[k] ?? '—')}</b>
                </div>
              `).join('')}
              <div class="ovfooter">
                <span>${(fam.steps || []).length} steps · ${prunesOf(fam).length} pruned</span>
                <span class="radar">◇ ${radarsOf(fam).length} on radar</span>
              </div>
            </button>
          `;
        }).join('')}
      </div>
    `;
  }

  function renderStatusTrigger() {
    const warn = hasHealthWarning();
    const total = (STATUS?.sources || []).length;
    const okCount = healthySourceCount();
    const dot = warn ? '⚠' : total > 0 && okCount === total ? '●' : '○';
    const lastRun = STATUS?.collector_last_run ? fmtTs(STATUS.collector_last_run) : '—';
    const statusWord = statusError ? 'status unavailable' : `${okCount}/${total} ok`;
    return `
      <button type="button" class="status-trigger ${warn ? 'warning' : ''}" data-action="health" aria-label="Open collector health and 30-day scorecard">
        <span class="dot">${dot}</span>
        Sources ${esc(statusWord)} · Last run ${esc(lastRun)} <span>↗</span>
      </button>
    `;
  }

  function renderFootnote() {
    const snap = DATA.snapshot || {};
    const provText = snap.commit
      ? `Data as of ${snap.commit}${snap.date ? ` (${snap.date})` : ''}${snap.dirty ? ' · dirty working tree' : ''}`
      : `Compiled ${fmtTs(DATA.generated_at)}`;
    const caveat = DATA.footnote ? `<span>${esc(DATA.footnote)}</span><br>` : '';
    return `
      <footer class="footnote">
        <div>
          ${caveat}
          <span class="ethos">Everything is a hypothesis.</span>
          <span class="provenance ${snap.dirty ? 'dirty' : ''}">${esc(provText)}</span>
        </div>
        ${renderStatusTrigger()}
      </footer>
    `;
  }

  function deriveCallout(item, state) {
    const metrics = item?.metrics || [];
    if (!metrics.length) return null;
    // Derive callout purely by rule from the primary measured metric row
    const bench = metrics.find(([m]) => /benchmark/i.test(m));
    if (bench && bench[2] && bench[2] !== '—') {
      const subtitle = bench[1] && bench[1] !== '—'
        ? `${bench[0]} · ${bench[1]} → ${bench[2]}${state === 'pruned' ? ' · rejected' : ''}`
        : `${bench[0]}${state === 'pruned' ? ' · rejected' : ''}`;
      return [bench[2], subtitle];
    }
    const first = metrics[0];
    if (first && first[2] && first[2] !== '—' && /[+-]\d/.test(String(first[2]))) {
      return [first[2], first[0]];
    }
    return null;
  }

  function renderTable(rows, headers) {
    return `
      <table class="mtable">
        <thead><tr>${headers.map((h) => `<th>${esc(h)}</th>`).join('')}</tr></thead>
        <tbody>
          ${rows.map((r) => `<tr>${r.map((c) => `<td>${esc(c)}</td>`).join('')}</tr>`).join('')}
        </tbody>
      </table>
    `;
  }

  function renderEvidence(list) {
    if (!list?.length) return '';
    const items = list.map((ev) => {
      const href = safeUrl(ev.url);
      const link = href
        ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(ev.url)}</a>`
        : `<span class="quiet">${esc(ev.url || '—')}</span>`;
      return `<li>${link}${ev.note ? ` — ${esc(ev.note)}` : ''}</li>`;
    }).join('');
    return `<h3>Evidence</h3><ul class="evidence-list">${items}</ul>`;
  }

  function renderThreadLink(url) {
    const href = safeUrl(url);
    if (href) {
      const label = href.startsWith('t3-thread:') ? 'Discussed in T3 ↗' : 'Discussion thread ↗';
      return `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${label}</a><span class="quiet tiny mono">${esc(href)}</span>`;
    }
    return `<span class="disabled-link">Discussion link</span><span class="quiet tiny">No thread URL recorded</span>`;
  }

  function renderLineageModal(kind, id) {
    const fam = currentFamily();
    if (!fam) return '';
    const branch = kind === 'branch' ? (fam.branches || []).find((b) => b.id === id) : null;
    const knobSteps = kind === 'knob' ? changesForKnob(fam, id) : null;
    const step = kind === 'step' ? (fam.steps || []).find((s) => s.id === id) : knobSteps?.[knobSteps.length - 1];
    if (!step && !branch) return '';

    const title = branch ? branch.title : knobSteps ? `${knobLabel(id)} · history` : step.title;
    const state = branch ? branch.state : step.state;
    const st = SYM[state] ? state : 'sup';
    const stateNames = { sup: 'Superseded step', pruned: 'Pruned experiment', radar: 'On radar', live: 'Live revision', testing: 'Testing' };

    const rows = branch
      ? [[knobLabel(branch.key), branch.old || '—', branch.new || '—']]
      : knobSteps
        ? knobSteps.map((s) => [s.title, s.changes[id][0], s.changes[id][1]])
        : Object.entries(step.changes || {}).map(([k, v]) => [knobLabel(k), v[0], v[1]]);

    const metrics = branch ? (branch.metrics || []) : (step.metrics || []);
    const why = branch ? branch.why : step.why;
    const evidence = branch ? branch.evidence : step.evidence;
    const date = branch ? branch.date : step.date;
    const threadUrl = branch ? branch.thread_url : step.thread_url;
    const callout = kind === 'knob' ? null : deriveCallout(branch || step, st);

    const metaDesc = branch
      ? `Target: ${knobLabel(branch.key)}`
      : knobSteps
        ? 'Documented knob history'
        : `Revision ${String((fam.steps || []).indexOf(step) + 1).padStart(2, '0')}`;

    return `
      <div class="modal-back" data-action="close-backdrop">
        <section class="modal" role="dialog" aria-modal="true" aria-label="${esc(title)}">
          <div class="topline">
            <span class="caps ${st}">${mark(st)} ${esc(stateNames[st] || st)}</span>
            <button type="button" class="close" data-action="close-modal" aria-label="Close">×</button>
          </div>
          <h2>${esc(title)}</h2>
          <div class="meta">${esc(fam.name)} · ${esc(metaDesc)} · Date ${esc(date || '—')}</div>
          ${callout ? `<div class="bigwin ${st === 'pruned' ? 'pruned' : ''}"><strong>${esc(callout[0])}</strong><span>${esc(callout[1])}</span></div>` : ''}
          <h3>${branch ? 'Tested / candidate value' : knobSteps ? 'Full recorded history' : 'Coupled configuration changes'}</h3>
          ${rows.length ? renderTable(rows, knobSteps ? ['Revision', 'Before', 'After'] : ['Setting', 'Before', 'After']) : '<p>No setting diffs recorded for this baseline step.</p>'}
          ${metrics.length ? `<h3>Measured results</h3>${renderTable(metrics, ['Measurement', 'Before / live', 'After / tested'])}` : ''}
          ${branch && (branch.stage || branch.block) ? `<h3>Evidence stage</h3><p>${esc(branch.stage || '—')}${branch.block ? ` · Blocked on ${esc(branch.block)}` : ''}</p>` : ''}
          <h3>${st === 'pruned' ? 'Verdict' : st === 'radar' ? 'Claim / context' : 'Why this change was made'}</h3>
          <p>${esc(why || '—')}</p>
          ${renderEvidence(evidence)}
          <div class="end">${renderThreadLink(threadUrl)}</div>
        </section>
      </div>
    `;
  }

  function renderHealthModal() {
    const warn = hasHealthWarning();
    const sources = STATUS?.sources || [];
    const sc = DATA?.scorecard || {};
    const badCount = sources.filter(isBadSource).length;

    return `
      <div class="modal-back" data-action="close-backdrop">
        <section class="modal health-modal" role="dialog" aria-modal="true" aria-label="Collector health and 30-day scorecard">
          <div class="topline">
            <span class="caps ${warn ? 'testing' : 'live'}">${warn ? '⚠ Attention required' : '◆ Diagnostics / read-only'}</span>
            <button type="button" class="close" data-action="close-modal" aria-label="Close">×</button>
          </div>
          <h2>Collector health & scorecard</h2>
          <div class="meta">${statusError ? 'Live status.json unavailable' : 'Loaded live from /api/status.json'} · schema v${esc(STATUS?.schema_version ?? '—')}</div>
          <div class="health-summary">
            <div><span class="caps">Collector last run</span><b>${esc(fmtTs(STATUS?.collector_last_run))}</b></div>
            <div><span class="caps">Overall status · intake queue</span><b>${esc(STATUS?.overall ?? 'unavailable')} · ${esc(STATUS?.pending_intake_count ?? '—')} pending</b></div>
          </div>
          ${warn ? `
            <div class="health-banner">
              ${statusError ? `${esc(statusError)} · ` : ''}
              ${STATUS?.validation_error ? `Lineage validation error (serving last good tree.json): ${esc(STATUS.validation_error)} · ` : ''}
              ${badCount} source${badCount === 1 ? '' : 's'} flagged
            </div>
          ` : ''}
          <div class="sectionhead">
            <strong>Source health</strong>
            <span>${healthySourceCount()} / ${sources.length} CONFIRMED HEALTHY</span>
          </div>
          ${sources.length ? `
            <div class="health-grid">
              ${sources.map((s) => {
                const [badge, cl] = sourceBadge(s);
                return `
                  <div class="source">
                    <div class="source-top">
                      <b>${esc(s.id)}</b>
                      <span class="source-state ${cl}">${esc(badge)}</span>
                    </div>
                    <div class="source-meta">
                      ${esc(s.target || '—')} · 30d items: ${esc(s.items_30d ?? '—')}<br>
                      Last ok: ${esc(fmtTs(s.last_ok))} · Last item: ${esc(fmtTs(s.last_item_seen))}
                    </div>
                    ${s.last_error ? `<div class="source-error">${esc(s.last_error)}</div>` : ''}
                  </div>
                `;
              }).join('')}
            </div>
          ` : '<p>No source health data loaded.</p>'}
          <h3>Radar scorecard · since ${esc(sc.started_on || '—')}</h3>
          <div class="score-flow">
            <div class="score-cell"><span class="caps">Pitches</span><strong>${esc(sc.pitches_made ?? '—')}</strong></div>
            <span class="score-arrow">→</span>
            <div class="score-cell"><span class="caps">Accepted</span><strong>${esc(sc.pitches_accepted ?? '—')}</strong></div>
            <span class="score-arrow">→</span>
            <div class="score-cell"><span class="caps">Shipped live</span><strong>${esc(sc.shipped_live ?? '—')}</strong></div>
          </div>
          <div class="end">
            <span class="quiet tiny">Pruned after test: ${esc(sc.pruned_after_test ?? 0)} · Scorecard sourced from tree.json (Git).</span>
            <span class="status-link mono">/api/status.json</span>
          </div>
        </section>
      </div>
    `;
  }

  function renderOverlay() {
    const el = $('#overlay');
    if (!openModalState) {
      el.innerHTML = '';
      return;
    }
    if (openModalState.kind === 'health') {
      el.innerHTML = renderHealthModal();
    } else {
      el.innerHTML = renderLineageModal(openModalState.kind, openModalState.id);
    }
    const closeBtn = el.querySelector('.close');
    if (closeBtn) closeBtn.focus();
  }

  function renderErrorScreen(msg) {
    $('#app').innerHTML = `
      <header class="top">
        <div class="brand">
          <img class="brand-mark" src="azimuth-mark.svg" alt="Azimuth">
          <div><strong>Azimuth</strong><small>MODEL LINEAGE</small></div>
        </div>
      </header>
      <div class="shell">
        <section class="error-panel">
          <div class="caps pruned">× Data unavailable</div>
          <h2>Unable to load live lineage data</h2>
          <p>${esc(msg)}</p>
          <p>Azimuth never falls back to fake sample data. Verify that <code>/api/tree.json</code> is present and matches <code>schema_version: ${EXPECTED_SCHEMA}</code>.</p>
        </section>
      </div>
    `;
    $('#overlay').innerHTML = '';
  }

  function render() {
    if (treeError || !DATA) {
      renderErrorScreen(treeError || 'No data returned from /api/tree.json');
      return;
    }
    const fam = currentFamily();
    if (!fam) {
      renderErrorScreen('tree.json contains no model families.');
      return;
    }
    $('#app').innerHTML = `
      ${renderHeader()}
      <div class="shell">
        ${renderSwitcher()}
        <div class="work">
          <main class="main">
            ${renderHeading(fam)}
            ${overview ? renderOverview() : `${renderSpine(fam)}${renderSheet(fam)}`}
          </main>
          ${renderStats(fam)}
        </div>
        ${renderFootnote()}
      </div>
    `;
    renderOverlay();
  }

  async function loadAll() {
    const [treeRes, statusRes] = await Promise.allSettled([
      fetch('./api/tree.json', { cache: 'no-store' }),
      fetch('./api/status.json', { cache: 'no-store' }),
    ]);

    if (treeRes.status === 'fulfilled' && treeRes.value.ok) {
      try {
        const parsed = await treeRes.value.json();
        if (parsed.schema_version !== EXPECTED_SCHEMA) {
          throw new Error(`Schema mismatch: page expects schema_version ${EXPECTED_SCHEMA}, got ${parsed.schema_version} (page is older than the data).`);
        }
        if (!Array.isArray(parsed.families) || !Array.isArray(parsed.groups)) {
          throw new Error('tree.json missing required families or groups array.');
        }
        DATA = parsed;
        focusId = DATA.families[0]?.id ?? null;
        treeError = null;
      } catch (e) {
        treeError = `tree.json parse/validation failed: ${e.message}`;
      }
    } else {
      const detail = treeRes.status === 'fulfilled' ? `HTTP ${treeRes.value.status}` : treeRes.reason?.message || 'network error';
      treeError = `Failed to fetch ./api/tree.json (${detail}).`;
    }

    if (statusRes.status === 'fulfilled' && statusRes.value.ok) {
      try {
        const parsed = await statusRes.value.json();
        if (parsed.schema_version !== EXPECTED_SCHEMA) {
          throw new Error(`status.json schema mismatch: expected ${EXPECTED_SCHEMA}, got ${parsed.schema_version}`);
        }
        if (!Array.isArray(parsed.sources)) {
          throw new Error('status.json missing sources array');
        }
        STATUS = parsed;
        statusError = null;
      } catch (e) {
        statusError = e.message;
      }
    } else {
      const detail = statusRes.status === 'fulfilled' ? `HTTP ${statusRes.value.status}` : statusRes.reason?.message || 'network error';
      statusError = `status.json fetch failed (${detail})`;
    }

    render();
  }

  document.addEventListener('click', (ev) => {
    const backdrop = ev.target.closest('[data-action="close-backdrop"]');
    if (backdrop && ev.target === backdrop) {
      openModalState = null;
      renderOverlay();
      return;
    }
    const btn = ev.target.closest('[data-action]');
    if (!btn) return;
    const action = btn.dataset.action;
    if (action === 'choose') {
      focusId = btn.dataset.id;
      overview = false;
      selectedStepId = null;
      snapshotMode = false;
      openModalState = null;
      render();
    } else if (action === 'overview') {
      overview = true;
      selectedStepId = null;
      snapshotMode = false;
      openModalState = null;
      render();
    } else if (action === 'snapshot') {
      snapshotMode = true;
      render();
    } else if (action === 'return-live') {
      selectedStepId = null;
      snapshotMode = false;
      render();
    } else if (action === 'modal') {
      const kind = btn.dataset.kind;
      const id = btn.dataset.id;
      if (kind === 'step') {
        selectedStepId = id;
        snapshotMode = false;
      }
      openModalState = { kind, id };
      render();
    } else if (action === 'health') {
      openModalState = { kind: 'health' };
      renderOverlay();
    } else if (action === 'close-modal') {
      openModalState = null;
      renderOverlay();
    }
  });

  document.addEventListener('keydown', (ev) => {
    if (ev.key === 'Escape' && openModalState) {
      openModalState = null;
      renderOverlay();
    }
  });

  loadAll();
})();
