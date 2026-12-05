(() => {
  'use strict';

  const EXPECTED_SCHEMA = 1;
  const ALLOWED_SCHEMES = new Set(['https:', 't3-thread:']);

  let DATA = null;
  let STATUS = null;
  let treeError = null;
  let statusError = null;

  let viewMode = 'family'; // 'family' | 'overview'
  let focusId = null;
  let selectedNode = null; // { kind: 'step'|'branch', id: string }
  let activeSubsystem = null; // optional group title filter in loadout bar
  let openModal = null; // null | { kind: 'spec', stepId?: string } | { kind: 'health' }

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

  function fmtTs(ts) {
    if (!ts) return '—';
    return String(ts).replace('T', ' ').replace(/Z$/, ' UTC');
  }

  function activeFamilies() {
    return (DATA?.families || []).filter((f) => f.tier === 'active');
  }

  function standbyFamilies() {
    return (DATA?.families || []).filter((f) => f.tier !== 'active');
  }

  function currentFamily() {
    if (!DATA?.families?.length) return null;
    return DATA.families.find((f) => f.id === focusId) || activeFamilies()[0] || DATA.families[0];
  }

  function knobLabel(key) {
    for (const [, knobs] of DATA?.groups || []) {
      for (const [k, label] of knobs) {
        if (k === key) return label;
      }
    }
    return key;
  }

  function groupForKnob(key) {
    for (const [gtitle, knobs] of DATA?.groups || []) {
      if (knobs.some(([k]) => k === key)) return gtitle;
    }
    return 'Model & weights';
  }

  function shortGroup(gtitle) {
    const map = {
      'Model & weights': 'MODEL',
      'Engine': 'ENGINE',
      'Adapters & loops': 'ADAPTERS',
      'Context & modalities': 'CONTEXT',
      'Cache & offload': 'CACHE',
      'Drafting': 'DRAFT',
      'Sampling': 'SAMPLING',
    };
    return map[gtitle] || String(gtitle).toUpperCase().slice(0, 10);
  }

  function liveStepOf(fam) {
    const steps = fam?.steps || [];
    for (let i = steps.length - 1; i >= 0; i--) {
      if (steps[i].state === 'live') return steps[i];
    }
    return steps[steps.length - 1] || null;
  }

  function ensureSelection(fam) {
    if (!fam) return null;
    if (selectedNode) {
      if (selectedNode.kind === 'step' && (fam.steps || []).some((s) => s.id === selectedNode.id)) {
        return selectedNode;
      }
      if (selectedNode.kind === 'branch' && (fam.branches || []).some((b) => b.id === selectedNode.id)) {
        return selectedNode;
      }
    }
    const ls = liveStepOf(fam);
    selectedNode = ls ? { kind: 'step', id: ls.id } : null;
    return selectedNode;
  }

  function isBadSource(src) {
    const st = String(src?.state || 'unknown').toLowerCase();
    return ['degraded', 'broken', 'quiet', 'needs_matt', 'error', 'stale'].includes(st) || Boolean(src?.last_error);
  }

  function healthLevel() {
    if (statusError || !STATUS) return 'degraded';
    if (STATUS.validation_error) return 'degraded';
    const ov = String(STATUS.overall || '').toLowerCase();
    if (ov === 'degraded') return 'degraded';
    if (ov === 'warning' || (STATUS.sources || []).some(isBadSource)) return 'warning';
    if ((DATA?.counts?.config_drifts || 0) > 0) return 'warning';
    return 'ok';
  }

  function okSourceCount() {
    return (STATUS?.sources || []).filter((s) => String(s.state || '').toLowerCase() === 'ok' && !s.last_error).length;
  }

  function isReadyRadar(br) {
    return br.state === 'radar' && br.idea_stage === 'runs_on_hardware' && !br.block;
  }

  function totalRadarReady() {
    return (DATA?.families || []).reduce(
      (acc, f) => acc + (f.branches || []).filter(isReadyRadar).length,
      0
    );
  }

  function derivePayoff(item, state) {
    if (item?.wall_s != null) {
      return `${item.wall_s} s`;
    }
    const metrics = item?.metrics || [];
    for (const row of metrics) {
      if (row[2] && /[+-]\d/.test(String(row[2]))) {
        const m = String(row[2]).match(/[+-]\d+(?:\.\d+)?(?:\s*(?:%|pp|GiB|MiB))?/);
        return m ? m[0] : String(row[2]).slice(0, 18);
      }
    }
    if (state === 'radar' && item?.block) return 'BLOCKED';
    if (state === 'radar' && isReadyRadar(item)) return 'TESTABLE';
    return '';
  }

  function deriveCallout(item, state) {
    const metrics = item?.metrics || [];
    const bench = metrics.find(([m]) => /benchmark/i.test(m));
    if (bench && bench[2] && bench[2] !== '—') {
      const sub = bench[1] && bench[1] !== '—'
        ? `${bench[1]} → ${bench[2]}${state === 'pruned' ? ' · REJECTED' : ''}`
        : `${bench[0]}${state === 'pruned' ? ' · REJECTED' : ''}`;
      return [bench[2], sub];
    }
    for (const row of metrics) {
      if (row[2] && row[2] !== '—' && /[+-]\d/.test(String(row[2]))) {
        return [row[2], row[0]];
      }
    }
    return null;
  }

  function renderRail() {
    const actives = activeFamilies();
    const standbys = standbyFamilies();
    const readyCount = totalRadarReady();
    const hLvl = healthLevel();
    const okCnt = okSourceCount();
    const totSrc = (STATUS?.sources || []).length;
    const hText = statusError ? 'STATUS ERR' : `SOURCES ${okCnt}/${totSrc}`;
    const standbyOpen = viewMode === 'family' && standbys.some((f) => f.id === focusId);

    return `
      <aside class="rail" aria-label="Models and navigation">
        <div class="brand">
          <img class="brand-mark" src="azimuth-mark.svg" alt="Azimuth">
          <div>
            <strong>Azimuth</strong>
            <small>Model lineage</small>
          </div>
        </div>
        <div class="rail-scroll">
          <p class="rail-label">Command</p>
          <nav aria-label="Overview">
            <button type="button" class="rail-btn" data-action="overview" aria-pressed="${viewMode === 'overview'}">
              <span class="digit">0</span>
              <span class="nav-name">Overview &amp; Queue</span>
              <span class="nav-meta">${readyCount > 0 ? `${readyCount} RDY` : `${DATA.counts?.on_radar || 0} ◇`}</span>
            </button>
          </nav>

          <p class="rail-label">Active rig (${actives.length})</p>
          <nav aria-label="Active models">
            ${actives.map((f, idx) => {
              const rCount = (f.branches || []).filter((b) => b.state === 'radar').length;
              const meta = f.hero && f.hero !== '—'
                ? `${f.hero}s`
                : rCount > 0
                  ? `${rCount} ◇`
                  : f.host_role === 'laptop' ? 'LAPTOP' : 'LIVE';
              return `
                <button type="button" class="rail-btn" data-action="choose" data-id="${esc(f.id)}" aria-pressed="${viewMode === 'family' && focusId === f.id}">
                  <span class="digit">${idx + 1}</span>
                  <span class="nav-name">${esc(f.name)}</span>
                  <span class="nav-meta">${esc(meta)}</span>
                </button>
              `;
            }).join('')}
          </nav>

          ${standbys.length ? `
            <details class="rail-standby" ${standbyOpen ? 'open' : ''}>
              <summary>
                <span>Standby</span>
                <span class="rail-standby-count">${standbys.length}</span>
              </summary>
              <nav aria-label="Standby models">
                ${standbys.map((f) => `
                  <button type="button" class="rail-btn" data-action="choose" data-id="${esc(f.id)}" aria-pressed="${viewMode === 'family' && focusId === f.id}">
                    <span class="digit">·</span>
                    <span class="nav-name">${esc(f.name)}</span>
                    <span class="nav-meta">${f.hero && f.hero !== '—' ? `${esc(f.hero)}s` : 'STBY'}</span>
                  </button>
                `).join('')}
              </nav>
            </details>
          ` : ''}
        </div>
        <div class="rail-foot">
          <button type="button" class="rail-health ${hLvl !== 'ok' ? hLvl : ''}" data-action="open-health">
            <span>${hLvl === 'ok' ? '●' : '▲'} ${esc(hText)}</span>
            <span>↗</span>
          </button>
        </div>
      </aside>
    `;
  }

  function renderTopbar(fam) {
    const ws = DATA.rig?.workstation || {};
    const lap = DATA.rig?.laptop || {};
    if (viewMode === 'overview') {
      const rigSub = [ws.gpu, ws.vram_gib ? `${ws.vram_gib} GB` : null, lap.chip].filter(Boolean).join(' · ');
      return `
        <header class="topbar">
          <h1>Overview &amp; Queue</h1>
          <span class="topbar-sub">/ ${esc(rigSub || 'Local LLM rig')}</span>
          <div class="topbar-actions">
            <button type="button" class="btn ${healthLevel() !== 'ok' ? 'warn' : ''}" data-action="open-health">Health &amp; Scorecard ↗</button>
          </div>
        </header>
      `;
    }

    const totalKnobs = (DATA.groups || []).reduce(
      (acc, [, ks]) => acc + ks.filter(([k]) => !(fam.na || []).includes(k)).length,
      0
    );
    return `
      <header class="topbar">
        <h1>${esc(fam.name)}</h1>
        <span class="topbar-sub">/ ${esc(fam.desc)} · ${fam.tier === 'active' ? 'ACTIVE' : 'STANDBY'}</span>
        <div class="topbar-actions">
          <button type="button" class="btn" data-action="open-spec">Full Spec (${totalKnobs}) ↗</button>
          <button type="button" class="btn ${healthLevel() !== 'ok' ? 'warn' : ''}" data-action="open-health">Health ↗</button>
        </div>
      </header>
    `;
  }

  function renderLoadoutBar(fam) {
    const vals = fam.values || {};
    const na = new Set(fam.na || []);

    const hfChain = fam.hf_lineage || [];
    const hfLeaf = hfChain.length ? hfChain[hfChain.length - 1] : null;
    const hfRoot = hfChain.length > 1 ? hfChain[0] : null;
    const modelSub = hfRoot
      ? `from ${hfRoot.repo_id.split('/').pop()} · ${[vals.quant, vals.format].filter((x) => x && x !== 'none').join(' ')}`
      : [vals.quant, vals.format].filter((x) => x && x !== 'none').join(' · ');

    const slotDefs = [
      {
        group: 'Model & weights',
        val: hfLeaf ? hfLeaf.repo_id : (vals.base || '—'),
        sub: modelSub,
      },
      {
        group: 'Engine',
        val: (vals.build || '—').replace('ninfer-serve ', 'ninfer '),
        sub: vals.gpu || '',
      },
      {
        group: 'Context & modalities',
        val: [vals.context, vals.kv].filter(Boolean).join(' · ') || '—',
        sub: [
          !na.has('vision') && vals.vision ? `vis ${vals.vision}` : null,
          vals.hostkv && vals.hostkv !== '0 MiB' ? `host ${vals.hostkv}` : null,
          !na.has('gdn') && vals.gdn ? `gdn ${vals.gdn}` : null,
        ].filter(Boolean).join(' · '),
      },
      {
        group: 'Cache & offload',
        val: !na.has('cache') ? (vals.cache || '—') : '100% VRAM',
        sub: [
          !na.has('adaptive') && vals.adaptive ? `adapt ${vals.adaptive}` : null,
          !na.has('ngram') && vals.ngram ? `disk ngram` : null,
        ].filter(Boolean).join(' · '),
        hide: na.has('residency') && na.has('cache') && na.has('adaptive') && na.has('ngram'),
      },
      {
        group: 'Drafting',
        val: vals.draft && vals.draft !== 'none'
          ? `${vals.draft}${vals.tokens && vals.tokens !== '0' && vals.tokens !== 'default' ? ` · ${vals.tokens} tok` : ''}`
          : 'none',
        sub: 'speculative decode',
        hide: na.has('draft') && na.has('tokens'),
      },
      {
        group: 'Sampling',
        val: `t=${vals.temp ?? '—'} · min_p=${vals.minp ?? '—'}`,
        sub: `k=${vals.topk ?? '—'} · p=${vals.topp ?? '—'} · ${vals.reason ?? '—'}`,
      },
      {
        group: 'Adapters & loops',
        val: [vals.lora, vals.vector, vals.adapter].filter((x) => x && x !== 'none').join(' + ') || 'none',
        sub: !na.has('passes') && vals.passes && vals.passes !== '1' ? `passes ${vals.passes}` : 'frozen base',
        hide: na.has('lora') && na.has('vector') && na.has('adapter'),
      },
    ].filter((s) => !s.hide);

    return `
      <section class="loadout-bar" aria-label="Active subsystem configuration — click to filter lineage tree">
        ${slotDefs.map((slot) => {
          const stepHits = (fam.steps || []).filter((s) => (s.subsystems || []).includes(slot.group)).length;
          const radarHits = (fam.branches || []).filter(
            (b) => b.state === 'radar' && (b.subsystems || [groupForKnob(b.key)]).includes(slot.group)
          ).length;
          const badge = radarHits > 0 ? `◇${radarHits}` : stepHits > 0 ? `×${stepHits}` : '';
          const pressed = activeSubsystem === slot.group;
          return `
            <button type="button" class="loadout-slot" data-action="filter-sub" data-group="${esc(slot.group)}" aria-pressed="${pressed}" title="Click to highlight ${esc(slot.group)} revisions in the lineage tree">
              <div class="loadout-slot-head">
                <span>${esc(shortGroup(slot.group))}</span>
                ${badge ? `<span class="loadout-slot-badge">${esc(badge)}</span>` : ''}
              </div>
              <div class="loadout-slot-val">${esc(slot.val)}</div>
              <div class="loadout-slot-sub">${esc(slot.sub || 'click to filter')}</div>
            </button>
          `;
        }).join('')}
      </section>
    `;
  }

  function renderMainNode(fam, step, idx, isSelected) {
    const changes = Object.entries(step.changes || {});
    const subs = (step.subsystems || ['Model & weights']).map(shortGroup).join(' · ');
    const payoff = derivePayoff(step, step.state);
    const isMatch = !activeSubsystem || (step.subsystems || []).includes(activeSubsystem);
    const matchCls = activeSubsystem ? (isMatch ? 'matched' : 'dimmed') : '';

    // Show knob changes inside the revision node; compact 2-column grid when >4 changes
    const compactCls = changes.length > 4 ? 'compact-grid' : '';
    let diffLines = '';
    if (changes.length) {
      diffLines = changes.map(([k, [oldV, newV]]) => `
        <div class="tnode-diff-line">
          <span class="tnode-knob">${esc(knobLabel(k))}</span>
          <span class="tnode-val" title="${esc(oldV)} → ${esc(newV)}">${changes.length > 4 ? esc(newV) : `<span class="old">${esc(oldV)}</span> <span class="arr">→</span> ${esc(newV)}`}</span>
        </div>
      `).join('');
    } else {
      const eff = step.effective_config || {};
      const baseKeys = ['base', 'quant', 'build', 'context'].filter((k) => eff[k] && !(fam.na || []).includes(k));
      diffLines = baseKeys.map((k) => `
        <div class="tnode-diff-line">
          <span class="tnode-knob">${esc(knobLabel(k))}</span>
          <span class="tnode-val">${esc(eff[k])}</span>
        </div>
      `).join('');
    }

    return `
      <button type="button" class="tnode ${esc(step.state)} ${matchCls}" data-action="select-node" data-kind="step" data-id="${esc(step.id)}" aria-pressed="${isSelected}">
        <div class="tnode-head">
          <span>R${String(idx + 1).padStart(2, '0')} · ${esc(subs)}</span>
          <span class="tnode-tag ${step.state === 'live' ? 'live' : ''}">${step.state === 'live' ? 'LIVE ◆' : 'STEP'}</span>
        </div>
        <div class="tnode-body">
          <div class="tnode-title-row">
            <span class="tnode-title">${esc(step.title)}</span>
            ${payoff ? `<span class="tnode-payoff">${esc(payoff)}</span>` : ''}
          </div>
          <div class="tnode-diffs ${compactCls}">${diffLines}</div>
        </div>
        <div class="tnode-foot">
          <span>${esc(step.date || '—')}</span>
          <span class="tnode-cta">${isSelected ? 'SELECTED ●' : 'INSPECT ›'}</span>
        </div>
      </button>
    `;
  }

  function renderBranchNode(br, isSelected, hasNext) {
    const grp = (br.subsystems && br.subsystems[0]) || groupForKnob(br.key);
    const ready = isReadyRadar(br);
    const payoff = derivePayoff(br, br.state);
    const isMatch = !activeSubsystem || grp === activeSubsystem;
    const matchCls = activeSubsystem ? (isMatch ? 'matched' : 'dimmed') : '';
    const tagCls = br.state === 'pruned' ? 'pruned' : ready ? 'ready' : 'blocked';
    const tagText = br.state === 'pruned' ? '× PRUNED' : ready ? '◇ READY' : br.state === 'radar' ? '◇ BLOCKED' : '◐ TEST';

    return `
      <div class="branch-item ${esc(br.state)} ${hasNext ? 'has-next' : ''}">
        <div class="branch-rail" aria-hidden="true"></div>
        <button type="button" class="tnode ${esc(br.state)} ${ready ? 'ready' : ''} ${matchCls}" data-action="select-node" data-kind="branch" data-id="${esc(br.id)}" aria-pressed="${isSelected}">
          <div class="tnode-head">
            <span>${esc(shortGroup(grp))}</span>
            <span class="tnode-tag ${tagCls}">${tagText}</span>
          </div>
          <div class="tnode-body">
            <div class="tnode-title-row">
              <span class="tnode-title">${esc(br.title)}</span>
              ${payoff ? `<span class="tnode-payoff">${esc(payoff)}</span>` : ''}
            </div>
            <div class="tnode-diffs">
              <div class="tnode-diff-line">
                <span class="tnode-knob">${esc(knobLabel(br.key))}</span>
                <span class="tnode-val"><span class="old">${esc(br.old || '—')}</span> <span class="arr">→</span> ${esc(br.new || '—')}</span>
              </div>
            </div>
          </div>
          <div class="tnode-foot">
            <span>${esc(br.block ? `Blocked: ${br.block.slice(0, 28)}` : br.date || '—')}</span>
            <span class="tnode-cta">${isSelected ? 'SELECTED ●' : br.state === 'pruned' ? 'VERDICT ›' : 'DETAILS ›'}</span>
          </div>
        </button>
      </div>
    `;
  }

  function renderBenchmarkChart(rows, title, interactiveMode) {
    if (!rows || !rows.length) return '';
    const maxWall = Math.max(...rows.map((r) => Number(r.wall_s) || 0), 1);
    const minWall = Math.min(...rows.map((r) => Number(r.wall_s) || Infinity));

    return `
      <section class="chart-block">
        <div class="chart-head">
          <span>${esc(title)}</span>
          <span>LOWER WALL-CLOCK = FASTER · CLICK ANY BAR</span>
        </div>
        <div class="chart-list">
          ${rows.map((r) => {
            const w = Math.max(8, Math.round((Number(r.wall_s) / maxWall) * 320));
            const passParts = String(r.pass_rate || '').split('/');
            const isPartialPass = passParts.length === 2 && Number(passParts[0]) < Number(passParts[1]);
            const barCls = r.state === 'pruned'
              ? 'pruned'
              : isPartialPass
                ? 'radar'
                : r.state === 'live'
                  ? 'live'
                  : Number(r.wall_s) === minWall
                    ? 'best'
                    : 'sup';
            const pressed = interactiveMode === 'family' && selectedNode && selectedNode.id === r.id && selectedNode.kind === r.kind;
            const subTag = r.state === 'pruned'
              ? 'PRUNED'
              : isPartialPass
                ? `${r.pass_rate}`
                : r.state === 'live'
                  ? 'LIVE'
                  : Number(r.wall_s) === minWall
                    ? 'RECORD'
                    : '';
            const label = interactiveMode === 'overview'
              ? `${r.family_name} · ${r.title}`
              : r.title;
            return `
              <button type="button" class="chart-row ${interactiveMode === 'overview' ? 'overview-row' : ''}"
                data-action="${interactiveMode === 'overview' ? 'jump-node' : 'select-node'}"
                data-family="${esc(r.family_id)}"
                data-kind="${esc(r.kind)}"
                data-id="${esc(r.id)}"
                aria-pressed="${Boolean(pressed)}">
                <span class="chart-lbl" title="${esc(label)}">${esc(label)}${subTag ? ` <small>[${esc(subTag)}]</small>` : ''}</span>
                <svg class="chart-svg" viewBox="0 0 320 14" preserveAspectRatio="none" aria-hidden="true">
                  <rect class="bar-track" x="0" y="2" width="320" height="10"/>
                  <rect class="bar-fill ${barCls}" x="0" y="2" width="${w}" height="10"/>
                </svg>
                <span class="chart-val">${esc(r.wall_s)} s${r.avg_tok_s ? ` · ${esc(r.avg_tok_s)}t/s` : ''}<span class="cta">›</span></span>
              </button>
            `;
          }).join('')}
        </div>
      </section>
    `;
  }

  function renderLineageTreePane(fam) {
    const steps = fam.steps || [];
    const branches = fam.branches || [];
    const liveStep = liveStepOf(fam);
    const sel = ensureSelection(fam);

    // Attach branches to their declared parent step (or default to the live head step)
    const byParent = new Map();
    for (const s of steps) byParent.set(s.id, []);
    for (const b of branches) {
      const pid = (b.parent && byParent.has(b.parent)) ? b.parent : (liveStep ? liveStep.id : null);
      if (pid) byParent.get(pid).push(b);
    }

    const prunedCount = branches.filter((b) => b.state === 'pruned').length;
    const radarCount = branches.filter((b) => b.state === 'radar').length;
    const hasAnyBranches = branches.length > 0;
    const famBench = [...(fam.benchmarks || [])].sort((a, b) => a.wall_s - b.wall_s);

    return `
      <section class="tree-pane" aria-label="Model lineage tree">
        <div class="pane-head">
          <div class="pane-title">
            Lineage Tree · ${steps.length} step${steps.length === 1 ? '' : 's'} · ${prunedCount} pruned · ${radarCount} on radar
          </div>
          <div class="pane-legend">
            <span class="leg-live">■ LIVE</span>
            <span class="leg-sup">□ STEP</span>
            <span class="leg-pruned">× PRUNED</span>
            <span class="leg-radar">◇ RADAR</span>
            ${activeSubsystem ? `<button type="button" class="btn active" data-action="clear-filter">Filter: ${esc(shortGroup(activeSubsystem))} ×</button>` : ''}
          </div>
        </div>

        <div class="lineage-tree">
          ${steps.map((s, idx) => {
            const attached = byParent.get(s.id) || [];
            const isSel = sel && sel.kind === 'step' && sel.id === s.id;
            return `
              <div class="tier-row ${hasAnyBranches ? '' : 'no-branches'}">
                <div class="tier-rail">
                  <div class="tier-wire-top"></div>
                  <div class="tier-socket ${s.state === 'live' ? 'live' : ''} ${isSel ? 'selected' : ''}">${String(idx + 1).padStart(2, '0')}</div>
                  <div class="tier-wire-bot"></div>
                </div>
                <div class="tier-main">
                  ${renderMainNode(fam, s, idx, Boolean(isSel))}
                </div>
                ${hasAnyBranches ? `
                  <div class="tier-branches">
                    ${attached.map((b, bIdx) => renderBranchNode(b, Boolean(sel && sel.kind === 'branch' && sel.id === b.id), bIdx < attached.length - 1)).join('')}
                  </div>
                ` : ''}
              </div>
            `;
          }).join('')}
        </div>

        ${famBench.length >= 2 ? renderBenchmarkChart(famBench, `${fam.name} — Measured Workbench Runs`, 'family') : ''}
      </section>
    `;
  }

  function renderHfProvenance(item) {
    const chain = item?.hf_lineage || [];
    const repo = item?.hf_repo;
    if (!chain.length && !repo) return '';

    const leaf = chain.length ? chain[chain.length - 1] : null;
    const hopsHtml = chain.length
      ? chain.map((hop) => {
          const href = safeUrl(hop.url);
          const q = hop.quant || {};
          const metaParts = [];
          if ((q.schemes || []).length) metaParts.push(q.schemes.slice(0, 4).join('/'));
          if ((q.formats || []).length) metaParts.push(q.formats.join('+'));
          if (q.weight_files) metaParts.push(`${q.weight_files} files`);
          if (hop.license) metaParts.push(hop.license);
          if ((hop.tags || []).length) metaParts.push(hop.tags.slice(0, 4).join(' · '));
          const link = href
            ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(hop.repo_id)} ↗</a>`
            : `<span>${esc(hop.repo_id)}</span>`;
          return `
            <div class="hf-hop">
              <div class="hf-hop-rail" aria-hidden="true">
                <span class="hf-hop-dot"></span>
                <span class="hf-hop-line"></span>
              </div>
              <div class="hf-hop-body">
                <div class="hf-hop-top">
                  ${link}
                  <span class="hf-hop-rel">${esc(hop.relation || 'model')}</span>
                </div>
                ${metaParts.length ? `<div class="hf-hop-meta">${esc(metaParts.join(' · '))}</div>` : ''}
              </div>
            </div>
          `;
        }).join('')
      : `<div class="hf-hop-top"><a href="${esc(safeUrl(`https://huggingface.co/${repo}`) || '#')}" target="_blank" rel="noopener noreferrer">${esc(repo)} ↗</a><span class="hf-hop-rel">hf repo</span></div>`;

    return `
      <div class="insp-sec">
        <h3>Hugging Face Lineage &amp; Quant</h3>
        <div class="hf-chain">${hopsHtml}</div>
        ${leaf?.summary ? `<div class="hf-summary">${esc(leaf.summary)}</div>` : ''}
      </div>
    `;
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

  function renderInspector(fam) {
    const sel = ensureSelection(fam);
    if (!sel) {
      return `<aside class="inspector"><div class="insp-head"><h2>Select a revision</h2></div></aside>`;
    }

    const isBranch = sel.kind === 'branch';
    const item = isBranch
      ? (fam.branches || []).find((b) => b.id === sel.id)
      : (fam.steps || []).find((s) => s.id === sel.id);
    if (!item) return `<aside class="inspector"></aside>`;

    const st = item.state || 'sup';
    const kickerMap = {
      live: '■ LIVE REVISION',
      sup: '□ RECORDED REVISION',
      pruned: '× PRUNED DEAD END',
      radar: isReadyRadar(item) ? '◇ ON RADAR · TESTABLE NOW' : '◇ ON RADAR · BLOCKED',
      testing: '◐ IN TESTING',
    };
    const callout = deriveCallout(item, st);
    const diffRows = isBranch
      ? [[knobLabel(item.key), item.old || '—', item.new || '—']]
      : Object.entries(item.changes || {}).map(([k, [o, n]]) => [knobLabel(k), o, n]);
    const metrics = item.metrics || [];
    const evidence = item.evidence || [];
    const threadHref = safeUrl(item.thread_url);
    const stepIdx = !isBranch ? (fam.steps || []).indexOf(item) : -1;

    // Show family-level measured live stats ONLY when inspecting the LIVE step and there are real stats
    const showLiveStats = !isBranch && st === 'live' && (fam.stats || []).length > 0;

    return `
      <aside class="inspector" aria-label="Selected revision inspector">
        <div class="insp-head">
          <div class="insp-kicker ${esc(st)}">
            <span>${esc(kickerMap[st] || st.toUpperCase())}</span>
            <span>${esc(item.date || '—')}</span>
          </div>
          <h2>${esc(item.title)}</h2>
          <div class="insp-meta">${esc(fam.name)} · ${isBranch ? `Target: ${esc(knobLabel(item.key))}` : `Revision R${String(stepIdx + 1).padStart(2, '0')}`}</div>
        </div>

        ${callout ? `
          <div class="insp-callout ${esc(st)}">
            <strong>${esc(callout[0])}</strong>
            <span>${esc(callout[1])}</span>
          </div>
        ` : ''}

        ${isBranch && item.block ? `
          <div class="insp-sec">
            <div class="insp-block-alert">BLOCKED ON: ${esc(item.block)}</div>
          </div>
        ` : ''}

        <div class="insp-sec">
          <h3>${isBranch ? 'Tested / Candidate Change' : 'Config Changes at This Revision'}</h3>
          ${diffRows.length
            ? renderTable(diffRows, ['Knob', 'Before', 'After'])
            : '<p class="insp-prose">Foundation baseline — no prior diff. Open full snapshot below for complete config.</p>'}
        </div>

        ${renderHfProvenance(item)}

        ${metrics.length ? `
          <div class="insp-sec">
            <h3>Measured Results</h3>
            ${renderTable(metrics, ['Metric', 'Before', 'After'])}
          </div>
        ` : ''}

        ${showLiveStats ? `
          <div class="insp-sec">
            <h3>Live Build Telemetry</h3>
            ${renderTable(fam.stats.map(([k, v]) => [k, v]), ['Metric', 'Measured'])}
          </div>
        ` : ''}

        <div class="insp-sec">
          <h3>${st === 'pruned' ? 'Verdict' : st === 'radar' ? 'Hypothesis & Context' : 'Why This Change Was Made'}</h3>
          <p class="insp-prose">${esc(item.why || '—')}</p>
        </div>

        ${evidence.length ? `
          <div class="insp-sec">
            <h3>Verified Evidence</h3>
            <ul class="evidence-list">
              ${evidence.map((ev) => {
                const href = safeUrl(ev.url);
                const link = href
                  ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(ev.url)} ↗</a>`
                  : `<span>${esc(ev.url)}</span>`;
                return `<li>${link}${ev.note ? `<br>${esc(ev.note)}` : ''}</li>`;
              }).join('')}
            </ul>
          </div>
        ` : ''}

        <div class="insp-actions">
          ${!isBranch ? `
            <button type="button" class="btn primary" data-action="open-spec" data-step="${esc(item.id)}">
              <span>Inspect Full Snapshot @ R${String(stepIdx + 1).padStart(2, '0')}</span>
              <span>↗</span>
            </button>
          ` : ''}
          ${threadHref ? `
            <a class="btn" href="${esc(threadHref)}" target="_blank" rel="noopener noreferrer">
              <span>${threadHref.startsWith('t3-thread:') ? 'Discussed in T3' : 'Discussion Thread'}</span>
              <span>↗</span>
            </a>
          ` : ''}
        </div>
      </aside>
    `;
  }

  function renderOverview() {
    const actives = activeFamilies();
    const standbys = standbyFamilies();
    const allBench = DATA.benchmarks || [];
    const hLvl = healthLevel();
    const okCnt = okSourceCount();
    const totSrc = (STATUS?.sources || []).length;

    const allRadars = [];
    for (const f of DATA.families || []) {
      for (const b of f.branches || []) {
        if (b.state === 'radar') allRadars.push({ fam: f, br: b });
      }
    }
    allRadars.sort((a, b) => Number(isReadyRadar(b.br)) - Number(isReadyRadar(a.br)));

    return `
      <div class="overview-page">
        <section class="kpi-strip">
          <div class="kpi-tile">
            <span class="kpi-lbl">Active rig</span>
            <span class="kpi-val accent">${actives.length}</span>
            <span class="kpi-note">${standbys.length} standby tucked in rail</span>
          </div>
          <div class="kpi-tile">
            <span class="kpi-lbl">Testable now</span>
            <span class="kpi-val green">${totalRadarReady()}</span>
            <span class="kpi-note">${allRadars.length} total on radar</span>
          </div>
          <div class="kpi-tile">
            <span class="kpi-lbl">Pruned dead ends</span>
            <span class="kpi-val danger">${DATA.counts?.pruned || 0}</span>
            <span class="kpi-note">Kept as taste memory</span>
          </div>
          <div class="kpi-tile">
            <span class="kpi-lbl">Router drift</span>
            <span class="kpi-val ${(DATA.counts?.config_drifts || 0) > 0 ? 'warn' : 'green'}">${DATA.counts?.config_drifts || 0}</span>
            <span class="kpi-note">Checked vs profile-router</span>
          </div>
          <div class="kpi-tile">
            <span class="kpi-lbl">Watchlist sources</span>
            <span class="kpi-val ${hLvl === 'ok' ? 'green' : hLvl === 'warning' ? 'warn' : 'danger'}">${statusError ? 'ERR' : `${okCnt}/${totSrc}`}</span>
            <span class="kpi-note">${esc(fmtTs(STATUS?.collector_last_run))}</span>
          </div>
        </section>

        ${allBench.length ? `
          <section class="ov-section">
            ${renderBenchmarkChart(allBench, 'Measured Workbench Leaderboard (All Runs)', 'overview')}
          </section>
        ` : ''}

        <div class="ov-split">
          <section class="ov-col">
            <div class="pane-head">
              <span class="pane-title">Active Models (${actives.length})</span>
              <span class="pane-legend">CLICK TO OPEN LINEAGE</span>
            </div>
            <div class="active-cards">
              ${actives.map((f) => {
                const previewKeys = (f.overview_keys || ['base', 'quant', 'build', 'context']).slice(0, 4);
                const rCnt = (f.branches || []).filter((b) => b.state === 'radar').length;
                const pCnt = (f.branches || []).filter((b) => b.state === 'pruned').length;
                return `
                  <button type="button" class="active-card" data-action="choose" data-id="${esc(f.id)}">
                    <div class="active-card-top">
                      <h3>${esc(f.name)}</h3>
                      <span class="active-card-role">${f.host_role === 'laptop' ? 'COMPANION' : 'WORKSTATION'}</span>
                    </div>
                    ${(f.hf_lineage || []).length ? `
                      <div class="ov-hf-chain">HF: ${f.hf_lineage.map((h) => esc(h.repo_id)).join(' <span>→</span> ')}</div>
                    ` : ''}
                    <div class="active-card-summary">${esc(f.summary)}</div>
                    <div class="active-card-specs">
                      ${previewKeys.map((k) => `
                        <div><span>${esc(knobLabel(k))}</span><b>${esc(f.values?.[k] ?? '—')}</b></div>
                      `).join('')}
                    </div>
                    <div class="active-card-foot">
                      <span>${(f.steps || []).length} step${(f.steps || []).length === 1 ? '' : 's'} · ${pCnt} pruned · ${rCnt} radar</span>
                      <span class="cta">OPEN LINEAGE →</span>
                    </div>
                  </button>
                `;
              }).join('')}
            </div>
          </section>

          <section class="ov-col">
            <div class="pane-head">
              <span class="pane-title">Radar Queue (${allRadars.length})</span>
              <span class="pane-legend">READY TO TEST FIRST</span>
            </div>
            <div class="queue-list">
              ${allRadars.length ? allRadars.map(({ fam, br }) => {
                const ready = isReadyRadar(br);
                return `
                  <button type="button" class="queue-card ${ready ? '' : 'blocked'}" data-action="jump-node" data-family="${esc(fam.id)}" data-kind="branch" data-id="${esc(br.id)}">
                    <div class="queue-card-top">
                      <span>${esc(fam.name)} · ${esc(knobLabel(br.key))}</span>
                      <span class="tnode-tag ${ready ? 'ready' : 'blocked'}">${ready ? '◇ READY TO TEST' : '◇ BLOCKED'}</span>
                    </div>
                    <div class="queue-card-title">${esc(br.title)}</div>
                    <div class="queue-card-meta">${esc(br.old || '—')} → ${esc(br.new || '—')}</div>
                    <div class="active-card-foot">
                      <span>${esc(br.block ? `Blocked: ${br.block}` : br.stage || 'Ready')}</span>
                      <span class="cta">INSPECT →</span>
                    </div>
                  </button>
                `;
              }).join('') : '<p class="insp-prose">No candidates currently on radar.</p>'}
            </div>
          </section>
        </div>
      </div>
    `;
  }

  function renderSpecModal(fam, stepId) {
    const step = stepId ? (fam.steps || []).find((s) => s.id === stepId) : liveStepOf(fam);
    const cfg = step?.effective_config || fam.values || {};
    const changedKeys = new Set(Object.keys(step?.changes || {}));
    const na = new Set(fam.na || []);
    const stepIdx = step ? (fam.steps || []).indexOf(step) : -1;

    return `
      <div class="modal-back" data-action="close-backdrop">
        <section class="modal" role="dialog" aria-modal="true" aria-label="Full configuration snapshot">
          <div class="modal-head">
            <h2>${esc(fam.name)} · Full Spec @ R${String(stepIdx + 1).padStart(2, '0')} (${esc(step?.title || 'Live')})</h2>
            <button type="button" class="btn" data-action="close-modal">Close ×</button>
          </div>
          <div class="modal-sub">
            Complete inherited configuration snapshot · Orange rows changed at this revision · ${na.size} inapplicable knobs omitted.
          </div>
          <div class="modal-body">
            <div class="spec-grid">
              ${(DATA.groups || []).map(([gtitle, knobs]) => {
                const visible = knobs.filter(([k]) => !na.has(k));
                if (!visible.length) return '';
                return `
                  <div class="spec-group">
                    <h3>${esc(gtitle)}</h3>
                    ${visible.map(([k, lbl]) => `
                      <div class="spec-row ${changedKeys.has(k) ? 'changed' : ''}">
                        <span>${esc(lbl)}</span>
                        <span>${esc(cfg[k] ?? '—')}</span>
                      </div>
                    `).join('')}
                  </div>
                `;
              }).join('')}
            </div>
          </div>
        </section>
      </div>
    `;
  }

  function renderHealthModal() {
    const sources = STATUS?.sources || [];
    const sc = DATA?.scorecard || {};
    return `
      <div class="modal-back" data-action="close-backdrop">
        <section class="modal" role="dialog" aria-modal="true" aria-label="Collector health and scorecard">
          <div class="modal-head">
            <h2>Collector Health &amp; 30-Day Scorecard</h2>
            <button type="button" class="btn" data-action="close-modal">Close ×</button>
          </div>
          <div class="modal-sub">
            ${statusError ? esc(statusError) : `Overall: ${esc(STATUS.overall)} · Last run: ${esc(fmtTs(STATUS.collector_last_run))} · Intake pending: ${esc(STATUS.pending_intake_count ?? 0)}`}
          </div>
          <div class="modal-body">
            ${STATUS?.validation_error ? `<div class="insp-block-alert">VALIDATION ERROR (serving last good tree.json): ${esc(STATUS.validation_error)}</div>` : ''}
            <div class="score-row">
              <div class="score-box"><strong>${esc(sc.pitches_made ?? 0)}</strong><span>Pitches</span></div>
              <div class="score-box"><strong>${esc(sc.pitches_accepted ?? 0)}</strong><span>Accepted</span></div>
              <div class="score-box"><strong>${esc(sc.shipped_live ?? 0)}</strong><span>Shipped live</span></div>
              <div class="score-box"><strong>${esc(sc.pruned_after_test ?? 0)}</strong><span>Pruned</span></div>
            </div>
            <div class="health-grid">
              ${sources.map((s) => {
                const st = String(s.state || 'unknown').toLowerCase();
                const cls = st === 'ok' ? 'st-ok' : (st === 'broken' || st === 'needs_matt') ? 'st-bad' : 'st-warn';
                return `
                  <div class="source-card">
                    <div class="source-top">
                      <span>${esc(s.id)}</span>
                      <span class="${cls}">${esc(st.toUpperCase())}</span>
                    </div>
                    <div class="source-meta">${esc(s.target || '—')} · 30d: ${esc(s.items_30d ?? 0)} · ok: ${esc(fmtTs(s.last_ok))}</div>
                    ${s.last_error ? `<div class="source-err">${esc(s.last_error)}</div>` : ''}
                  </div>
                `;
              }).join('')}
            </div>
          </div>
        </section>
      </div>
    `;
  }

  function renderStatusBar() {
    const snap = DATA.snapshot || {};
    const prov = snap.commit
      ? `DATA ${snap.commit}${snap.date ? ` (${snap.date})` : ''}${snap.dirty ? ' · DIRTY' : ''}`
      : `COMPILED ${fmtTs(DATA.generated_at)}`;
    return `
      <footer class="status" role="status">
        <span>■ AZIMUTH</span>
        <span class="sep">│</span>
        <span>${esc(prov)}</span>
        <span class="sep">│</span>
        <span>${DATA.counts?.live || 0} LIVE · ${DATA.counts?.on_radar || 0} RADAR · ${DATA.counts?.config_drifts || 0} DRIFT</span>
        <span class="status-right">
          <span>EVERYTHING IS A HYPOTHESIS.</span>
          <button type="button" class="status-btn" data-action="open-health">HEALTH ↗</button>
        </span>
      </footer>
    `;
  }

  function renderOverlay() {
    const el = $('#overlay');
    if (!openModal || !DATA) {
      el.innerHTML = '';
      return;
    }
    if (openModal.kind === 'health') {
      el.innerHTML = renderHealthModal();
    } else if (openModal.kind === 'spec') {
      el.innerHTML = renderSpecModal(currentFamily(), openModal.stepId);
    }
    const closeBtn = el.querySelector('[data-action="close-modal"]');
    if (closeBtn) closeBtn.focus();
  }

  function renderErrorScreen(msg) {
    $('#app').innerHTML = `
      <div class="shell">
        <div class="error-panel">
          <h2>× Live Lineage Data Unavailable</h2>
          <p>${esc(msg)}</p>
          <p>Azimuth never falls back to fake sample data. Verify <code>/api/tree.json</code> exists and matches <code>schema_version: ${EXPECTED_SCHEMA}</code>.</p>
        </div>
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

    const bodyHtml = viewMode === 'overview'
      ? renderOverview()
      : `
        ${(fam.config_drift || []).length ? `<div class="drift-banner">▲ ROUTER DRIFT DETECTED: ${esc(fam.config_drift.join('; '))}</div>` : ''}
        ${renderLoadoutBar(fam)}
        <div class="tree-workspace">
          ${renderLineageTreePane(fam)}
          ${renderInspector(fam)}
        </div>
      `;

    $('#app').innerHTML = `
      <div class="shell">
        <div class="workspace">
          ${renderRail()}
          <div class="desk">
            ${renderTopbar(fam)}
            <main class="content" id="main">
              ${bodyHtml}
            </main>
          </div>
        </div>
        ${renderStatusBar()}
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
          throw new Error(`Schema mismatch: page expects schema_version ${EXPECTED_SCHEMA}, got ${parsed.schema_version}.`);
        }
        if (!Array.isArray(parsed.families) || !Array.isArray(parsed.groups)) {
          throw new Error('tree.json missing required families or groups array.');
        }
        DATA = parsed;
        const firstActive = activeFamilies()[0] || DATA.families[0];
        focusId = firstActive ? firstActive.id : null;
        selectedNode = null;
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
      openModal = null;
      renderOverlay();
      return;
    }
    const btn = ev.target.closest('[data-action]');
    if (!btn) return;
    const action = btn.dataset.action;

    if (action === 'overview') {
      viewMode = 'overview';
      activeSubsystem = null;
      openModal = null;
      render();
    } else if (action === 'choose') {
      viewMode = 'family';
      focusId = btn.dataset.id;
      selectedNode = null;
      activeSubsystem = null;
      openModal = null;
      render();
    } else if (action === 'select-node') {
      selectedNode = { kind: btn.dataset.kind, id: btn.dataset.id };
      render();
    } else if (action === 'jump-node') {
      viewMode = 'family';
      focusId = btn.dataset.family;
      selectedNode = { kind: btn.dataset.kind, id: btn.dataset.id };
      activeSubsystem = null;
      openModal = null;
      render();
    } else if (action === 'filter-sub') {
      const grp = btn.dataset.group;
      activeSubsystem = activeSubsystem === grp ? null : grp;
      render();
    } else if (action === 'clear-filter') {
      activeSubsystem = null;
      render();
    } else if (action === 'open-spec') {
      openModal = { kind: 'spec', stepId: btn.dataset.step || null };
      renderOverlay();
    } else if (action === 'open-health') {
      openModal = { kind: 'health' };
      renderOverlay();
    } else if (action === 'close-modal') {
      openModal = null;
      renderOverlay();
    }
  });

  document.addEventListener('keydown', (ev) => {
    if (ev.target && ['INPUT', 'TEXTAREA', 'SELECT'].includes(ev.target.tagName)) return;
    if (ev.key === 'Escape' && openModal) {
      openModal = null;
      renderOverlay();
      return;
    }
    if (openModal || !DATA) return;
    if (ev.key === '0') {
      viewMode = 'overview';
      activeSubsystem = null;
      render();
    } else if (/^[1-9]$/.test(ev.key)) {
      const idx = Number(ev.key) - 1;
      const actives = activeFamilies();
      if (actives[idx]) {
        viewMode = 'family';
        focusId = actives[idx].id;
        selectedNode = null;
        activeSubsystem = null;
        render();
      }
    } else if (ev.key === 'f' && viewMode === 'family') {
      openModal = { kind: 'spec', stepId: null };
      renderOverlay();
    }
  });

  loadAll();
})();
