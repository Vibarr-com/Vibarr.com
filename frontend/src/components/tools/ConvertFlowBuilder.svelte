<script>
  import { onMount } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { registerUnsaved } from '../../lib/unsavedGuard.js';
  import { MAX_CUSTOM_FLOWS, flowHasUnsavedEdits, flowsToSave, savePlanWithoutFlow } from './convert.js';
  import {
    GitBranch, Play, CheckCircle2, Copy, Plus, Trash2, Save, Sparkles,
    AlertTriangle, FastForward, Film, Sliders,
  } from '@lucide/svelte';

  let {
    allPresets = [],
    onNotice,
  } = $props();

  let builtinFlows = $state([]);
  let customFlows = $state([]);
  let activeFlowId = $state('');
  let selectedId = $state('');
  let editingFlow = $state(null);
  let selectedNodeId = $state('');
  let loading = $state(true);
  let saving = $state(false);
  let evalBusy = $state(false);
  let evalResult = $state(null);
  let markerPath = $state('');
  let markerBusy = $state(false);
  let markerResult = $state(null);

  let sample = $state({
    video_codec: 'h264',
    height: 1080,
    size_gb: 8.5,
    hdr: 'sdr',
    audio_streams: 3,
    container: 'mkv',
    media_kind: 'episode',
  });

  const samplePresets = [
    { label: '4K HDR10 Movie · 24 GB', data: { video_codec: 'hevc', height: 2160, size_gb: 24, hdr: 'hdr10', audio_streams: 4, container: 'mkv', media_kind: 'movie' } },
    { label: '1080p H.264 TV Episode · 4.8 GB', data: { video_codec: 'h264', height: 1080, size_gb: 4.8, hdr: 'sdr', audio_streams: 2, container: 'mkv', media_kind: 'episode' } },
    { label: '1080p Large H.264 Movie · 14 GB', data: { video_codec: 'h264', height: 1080, size_gb: 14, hdr: 'sdr', audio_streams: 5, container: 'mkv', media_kind: 'movie' } },
  ];

  const allFlows = $derived([...builtinFlows, ...flowsToSave(customFlows, editingFlow)]);
  const currentFlow = $derived.by(() => {
    if (editingFlow && editingFlow.id === selectedId) return editingFlow;
    return allFlows.find((f) => f.id === selectedId) || allFlows[0] || null;
  });

  const visitedNodeIds = $derived(new Set((evalResult?.steps || []).map((s) => s.node_id)));

  // Compute deterministic layered SVG layout for the flow nodes (DAG visual diagram)
  const graphLayout = $derived.by(() => {
    const flow = currentFlow;
    if (!flow || !Array.isArray(flow.nodes) || flow.nodes.length === 0) {
      return { nodes: [], edges: [], width: 760, height: 220 };
    }
    const byId = new Map(flow.nodes.map((n) => [n.id, n]));
    const depth = new Map();
    const startId = flow.start || flow.nodes[0].id;
    const queue = [[startId, 0]];
    while (queue.length > 0) {
      const [id, d] = queue.shift();
      if (!byId.has(id)) continue;
      if ((depth.get(id) ?? -1) >= d) continue;
      depth.set(id, d);
      const node = byId.get(id);
      if (node.then) queue.push([node.then, d + 1]);
      if (node.else) queue.push([node.else, d + 1]);
      if (node.next) queue.push([node.next, d + 1]);
    }
    for (const n of flow.nodes) {
      if (!depth.has(n.id)) depth.set(n.id, 0);
    }

    const cols = new Map();
    for (const n of flow.nodes) {
      const c = depth.get(n.id) || 0;
      if (!cols.has(c)) cols.set(c, []);
      cols.get(c).push(n);
    }

    const colW = 236;
    const rowH = 112;
    const nodeW = 196;
    const nodeH = 74;
    const padX = 24;
    const padY = 24;
    const maxCol = Math.max(0, ...cols.keys());
    const maxRows = Math.max(1, ...Array.from(cols.values()).map((a) => a.length));
    const width = Math.max(700, (maxCol + 1) * colW + padX * 2);
    const height = Math.max(210, maxRows * rowH + padY * 2);

    const pos = new Map();
    const positioned = [];
    for (const [col, list] of cols.entries()) {
      const totalH = list.length * rowH;
      const offsetY = Math.max(padY, (height - totalH) / 2 + 12);
      list.forEach((n, idx) => {
        const x = padX + col * colW;
        const y = offsetY + idx * rowH;
        const item = { node: n, x, y, w: nodeW, h: nodeH };
        pos.set(n.id, item);
        positioned.push(item);
      });
    }

    const edges = [];
    for (const item of positioned) {
      const n = item.node;
      const links = [
        n.then ? { to: n.then, kind: 'then', label: 'THEN' } : null,
        n.else ? { to: n.else, kind: 'else', label: 'ELSE' } : null,
        n.next ? { to: n.next, kind: 'next', label: 'NEXT' } : null,
      ].filter(Boolean);
      for (const lk of links) {
        const dst = pos.get(lk.to);
        if (!dst) continue;
        const x1 = item.x + item.w;
        const y1 = item.y + item.h / 2 + (lk.kind === 'then' ? -12 : lk.kind === 'else' ? 12 : 0);
        const x2 = dst.x;
        const y2 = dst.y + dst.h / 2;
        const mx = (x1 + x2) / 2;
        const active = visitedNodeIds.has(n.id) && visitedNodeIds.has(dst.node.id);
        edges.push({
          key: `${n.id}-${lk.kind}-${dst.node.id}`,
          d: `M ${x1} ${y1} C ${mx} ${y1}, ${mx} ${y2}, ${x2} ${y2}`,
          lx: mx,
          ly: (y1 + y2) / 2 - 6,
          kind: lk.kind,
          label: lk.label,
          active,
        });
      }
    }
    return { nodes: positioned, edges, width, height };
  });

  const selectedNode = $derived(
    currentFlow?.nodes?.find((n) => n.id === selectedNodeId) || currentFlow?.nodes?.[0] || null
  );

  async function loadFlows() {
    loading = true;
    try {
      const res = await fetch('/api/v1/media/flows');
      if (res.ok) {
        const d = await res.json();
        builtinFlows = Array.isArray(d.builtin) ? d.builtin : [];
        customFlows = Array.isArray(d.flows) ? d.flows : [];
        activeFlowId = d.active_flow_id || builtinFlows[0]?.id || '';
        if (!selectedId) {
          selectedId = activeFlowId || builtinFlows[0]?.id || '';
        }
        const first = [...builtinFlows, ...customFlows].find((f) => f.id === selectedId);
        if (first?.nodes?.[0]) selectedNodeId = first.nodes[0].id;
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not load convert flows.'));
      }
    } catch {
      onNotice?.(t('Network error loading convert flows.'));
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    loadFlows();
    return registerUnsaved(hasUnsavedFlowEdits);
  });

  function clonePlain(v) {
    return JSON.parse(JSON.stringify(v));
  }

  function hasUnsavedFlowEdits() {
    return flowHasUnsavedEdits(customFlows, editingFlow);
  }

  function mayDropFlowEdits() {
    return !hasUnsavedFlowEdits() || confirm(t('You have unsaved changes to this flow. Discard them and switch?'));
  }

  function selectFlow(f) {
    if (f.id === selectedId) return;
    if (!mayDropFlowEdits()) return;
    selectedId = f.id;
    editingFlow = f.builtin ? null : clonePlain(f);
    selectedNodeId = f.nodes?.[0]?.id || '';
    evalSeq++;
    evalBusy = false;
    evalResult = null;
  }

  function duplicateAsCustom(src) {
    const base = src || currentFlow;
    if (!base) return;
    if (customFlows.length >= MAX_CUSTOM_FLOWS) {
      onNotice?.(t('You have reached the limit of custom flows. Delete one you no longer need first.'));
      return;
    }
    if (!mayDropFlowEdits()) return;
    const id = 'custom-' + Date.now().toString(36);
    const copy = clonePlain(base);
    copy.id = id;
    copy.name = `${base.name} (${t('Custom')})`.slice(0, 60);
    copy.builtin = false;
    selectedId = id;
    editingFlow = copy;
    selectedNodeId = copy.nodes?.[0]?.id || '';
    evalResult = null;
  }

  async function putFlows(plan) {
    saving = true;
    try {
      const res = await fetch('/api/v1/media/flows', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(plan),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not save convert flow.'));
        return false;
      }
      const saved = await res.json();
      customFlows = Array.isArray(saved.flows) ? saved.flows : [];
      activeFlowId = saved.active_flow_id || '';
      return true;
    } catch {
      onNotice?.(t('Network error saving convert flow.'));
      return false;
    } finally {
      saving = false;
    }
  }

  async function persistFlows(nextActiveId = activeFlowId) {
    const ok = await putFlows({ flows: flowsToSave(customFlows, editingFlow), active_flow_id: nextActiveId });
    if (!ok) return;
    if (editingFlow) {
      const refreshed = customFlows.find((f) => f.id === editingFlow.id);
      if (refreshed) editingFlow = clonePlain(refreshed);
    }
    onNotice?.(t('Convert flow saved.'));
  }

  async function deleteFlow() {
    const flow = currentFlow;
    if (!flow || flow.builtin || saving) return;
    const id = flow.id;
    if (!confirm(`${t('Delete this custom flow permanently?')}\n\n${flow.name}`)) return;
    const fallbackId = builtinFlows[0]?.id || '';
    if (customFlows.some((f) => f.id === id)) {
      if (!(await putFlows(savePlanWithoutFlow(customFlows, id, activeFlowId, fallbackId)))) return;
    }
    if (selectedId === id) {
      editingFlow = null;
      selectedId = activeFlowId || fallbackId;
      const next = allFlows.find((f) => f.id === selectedId);
      if (next && !next.builtin) editingFlow = clonePlain(next);
      selectedNodeId = next?.nodes?.[0]?.id || '';
      evalSeq++;
      evalBusy = false;
      evalResult = null;
    }
    onNotice?.(t('Convert flow deleted.'));
  }

  function addPredicate(node) {
    if (!editingFlow || !node) return;
    const preds = Array.isArray(node.predicates) ? [...node.predicates] : [];
    if (preds.length >= 8) return;
    preds.push({ field: 'size_gb', op: 'gte', number: 4 });
    node.predicates = preds;
    editingFlow = { ...editingFlow };
  }

  function removePredicate(node, idx) {
    if (!editingFlow || !node || !Array.isArray(node.predicates) || node.predicates.length <= 1) return;
    node.predicates = node.predicates.filter((_, i) => i !== idx);
    editingFlow = { ...editingFlow };
  }

  function toggleCombinator(node, comb) {
    if (!editingFlow || !node) return;
    node.combinator = comb;
    editingFlow = { ...editingFlow };
  }

  let evalSeq = 0;

  function onPredicateFieldChange(pr) {
    if (!pr) return;
    if (pr.field === 'height' || pr.field === 'size_gb' || pr.field === 'audio_streams') {
      pr.op = 'gte';
      pr.value = '';
      if (typeof pr.number !== 'number' || Number.isNaN(pr.number)) pr.number = 0;
    } else if (pr.field === 'hdr') {
      pr.op = 'is';
      pr.number = 0;
      pr.value = 'true';
    } else {
      pr.op = 'eq';
      pr.number = 0;
      pr.value = '';
    }
    if (editingFlow) editingFlow = { ...editingFlow };
  }

  async function runDryRun() {
    if (!currentFlow) return;
    const seq = ++evalSeq;
    const flowIdAtStart = selectedId;
    evalBusy = true;
    evalResult = null;
    try {
      const payload = editingFlow
        ? { flow: editingFlow, sample }
        : { flow_id: currentFlow.id, sample };
      const res = await fetch('/api/v1/media/flows/evaluate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (seq !== evalSeq || selectedId !== flowIdAtStart) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Flow dry-run failed.'));
        return;
      }
      const data = await res.json();
      if (seq !== evalSeq || selectedId !== flowIdAtStart) return;
      evalResult = data?.evaluation || data;
    } catch {
      if (seq === evalSeq) onNotice?.(t('Network error running flow dry-run.'));
    } finally {
      if (seq === evalSeq) evalBusy = false;
    }
  }

  async function runMarkerScan(e) {
    e.preventDefault();
    const p = markerPath.trim();
    if (!p || markerBusy) return;
    markerBusy = true;
    markerResult = null;
    try {
      const res = await fetch('/api/v1/media/markers/detect', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ rel_path: p }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(t(d.detail || 'Could not scan skip markers.'));
        return;
      }
      markerResult = d;
    } catch {
      onNotice?.(t('Network error scanning skip markers.'));
    } finally {
      markerBusy = false;
    }
  }

  function actionLabel(act) {
    switch (act) {
      case 'transcode_preset': return t('Transcode Preset');
      case 'remux_mp4_hvc1': return t('Lossless MP4 Remux (hvc1)');
      case 'tidy_audio_subs': return t('Tidy Audio & Subtitles');
      case 'detect_skip_markers': return t('Detect Skip Intro & Credits');
      case 'replace_or_sidecar': return t('Output Mode (Sidecar / Replace)');
      case 'skip_file': return t('Skip File Safely');
      default: return act;
    }
  }

  function fmtSec(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    const m = Math.floor(s / 60);
    const r = s % 60;
    return `${m}:${String(r).padStart(2, '0')}`;
  }
</script>

<div class="cf-root">
  <!-- Common Flows + Custom Flows Selector Strip -->
  <section class="cf-strip" aria-label={t('Convert Flow Templates')}>
    <div class="cf-strip-head">
      <div>
        <h2><GitBranch size={16} /> {t('Visual Flow Studio')}</h2>
        <p>{t('Build clear IF / AND / OR media pipelines or start from a one-click common flow. Every flow is dry-run testable before touching a single file.')}</p>
      </div>
      <div class="cf-head-acts">
        {#if currentFlow}
          <button type="button" class="v-btn-ghost sm-b" onclick={() => duplicateAsCustom(currentFlow)}>
            <Copy size={13} /> {t('Customize Copy')}
          </button>
          {#if !currentFlow.builtin}
            <button type="button" class="v-btn-ghost sm-b" disabled={saving} onclick={deleteFlow}>
              <Trash2 size={13} /> {t('Delete Flow')}
            </button>
          {/if}
          <button
            type="button"
            class="v-btn sm-b"
            disabled={saving}
            onclick={() => persistFlows(currentFlow.id)}
          >
            {#if activeFlowId === currentFlow.id && !editingFlow}
              <CheckCircle2 size={13} /> {t('Active Flow')}
            {:else if editingFlow}
              <Save size={13} /> {saving ? t('Saving…') : t('Save & Activate')}
            {:else}
              <Sparkles size={13} /> {t('Set Active Flow')}
            {/if}
          </button>
        {/if}
      </div>
    </div>

    {#if loading}
      <p class="cf-muted">{t('Loading convert flows…')}</p>
    {:else}
      <div class="cf-flow-cards">
        {#each allFlows as f (f.id)}
          <button
            type="button"
            class="cf-flow-card"
            class:selected={currentFlow?.id === f.id}
            onclick={() => selectFlow(f)}
          >
            <div class="cf-fc-top">
              <strong>{f.name}</strong>
              {#if activeFlowId === f.id}
                <span class="cf-pill active">{t('Active')}</span>
              {:else if f.builtin}
                <span class="cf-pill">{t('Common Flow')}</span>
              {:else}
                <span class="cf-pill custom">{t('Custom')}</span>
              {/if}
            </div>
            <p>{f.description || t('Custom branching media workflow.')}</p>
          </button>
        {/each}
      </div>
    {/if}
  </section>

  {#if currentFlow}
    <!-- Interactive Visual SVG Branching Flow Diagram -->
    <section class="cf-canvas-card" aria-label={t('Flow Diagram')}>
      <div class="cf-canvas-bar">
        <div class="cf-canvas-meta">
          <strong>{currentFlow.name}</strong>
          <span class="cf-legend"><em class="dot-then"></em> THEN</span>
          <span class="cf-legend"><em class="dot-else"></em> ELSE</span>
          <span class="cf-legend"><em class="dot-next"></em> NEXT</span>
        </div>
        {#if editingFlow}
          <input
            id="convert-flow-name"
            name="convert_flow_name"
            type="text"
            class="cf-name-input"
            maxlength="64"
            bind:value={editingFlow.name}
            aria-label={t('Flow name')}
          />
        {/if}
      </div>

      <div class="cf-svg-scroll">
        <svg class="cf-svg" viewBox={`0 0 ${graphLayout.width} ${graphLayout.height}`} width={graphLayout.width} height={graphLayout.height}>
          {#each graphLayout.edges as e (e.key)}
            <path
              d={e.d}
              fill="none"
              class="cf-edge {e.kind}"
              class:active={e.active}
              stroke-width={e.active ? 3 : 2}
            />
            <text x={e.lx} y={e.ly} text-anchor="middle" class="cf-edge-lbl {e.kind}">{e.label}</text>
          {/each}

          {#each graphLayout.nodes as item (item.node.id)}
            {@const n = item.node}
            {@const hit = visitedNodeIds.has(n.id)}
            {@const sel = selectedNode?.id === n.id}
            <g
              class="cf-node"
              class:cond={n.type === 'condition'}
              class:act={n.type === 'action'}
              class:hit
              class:sel
              role="button"
              tabindex="0"
              onclick={() => (selectedNodeId = n.id)}
              onkeydown={(ev) => { if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); selectedNodeId = n.id; } }}
            >
              <rect x={item.x} y={item.y} width={item.w} height={item.h} rx="12" />
              <text x={item.x + 12} y={item.y + 22} class="cf-node-kind">
                {n.type === 'condition' ? `IF · ${(n.combinator || 'AND').toUpperCase()}` : 'ACTION'}
              </text>
              <text x={item.x + 12} y={item.y + 43} class="cf-node-title">
                {(n.label || (n.type === 'action' ? actionLabel(n.action) : n.id)).slice(0, 24)}
              </text>
              <text x={item.x + 12} y={item.y + 61} class="cf-node-sub">
                {n.type === 'condition'
                  ? `${(n.predicates || []).length} ${t('conditions')}`
                  : (n.params?.preset || n.params?.mode || actionLabel(n.action)).slice(0, 26)}
              </text>
            </g>
          {/each}
        </svg>
      </div>
    </section>

    <!-- Bottom Two-Column Split: Stage Inspector/Editor + Live Dry-Run Simulator -->
    <div class="cf-two-col">
      <!-- Selected Stage Inspector / IF-AND-OR Editor -->
      <section class="cf-panel">
        <header class="cf-panel-head">
          <h3><Sliders size={14} /> {t('Stage Details')}</h3>
          {#if currentFlow.builtin}
            <span class="cf-hint-tag">{t('Read-only template — click Customize Copy to edit')}</span>
          {/if}
        </header>

        {#if selectedNode}
          {#if selectedNode.type === 'condition'}
            <div class="cf-comb-row">
              <span>{t('Condition Gate')}</span>
              <div class="cf-comb-pills">
                <button
                  type="button"
                  class:active={(selectedNode.combinator || 'AND').toUpperCase() === 'AND'} aria-pressed={(selectedNode.combinator || 'AND').toUpperCase() === 'AND'}
                  disabled={!editingFlow}
                  onclick={() => toggleCombinator(selectedNode, 'AND')}
                >IF · AND ({t('All must match')})</button>
                <button
                  type="button"
                  class:active={(selectedNode.combinator || 'AND').toUpperCase() === 'OR'} aria-pressed={(selectedNode.combinator || 'AND').toUpperCase() === 'OR'}
                  disabled={!editingFlow}
                  onclick={() => toggleCombinator(selectedNode, 'OR')}
                >IF · OR ({t('Any matches')})</button>
              </div>
            </div>

            <div class="cf-pred-list">
              {#each selectedNode.predicates || [] as pr, idx (`${selectedNode.id}-p-${idx}`)}
                <div class="cf-pred-row">
                  <select
                    id={`cf-field-${selectedNode.id}-${idx}`}
                    name={`cf_field_${selectedNode.id}_${idx}`}
                    bind:value={pr.field}
                    onchange={() => onPredicateFieldChange(pr)}
                    disabled={!editingFlow}
                  >
                    <option value="video_codec">video_codec</option>
                    <option value="height">height</option>
                    <option value="size_gb">size_gb</option>
                    <option value="hdr">hdr</option>
                    <option value="audio_streams">audio_streams</option>
                    <option value="container">container</option>
                    <option value="media_kind">media_kind</option>
                  </select>
                  <select
                    id={`cf-op-${selectedNode.id}-${idx}`}
                    name={`cf_op_${selectedNode.id}_${idx}`}
                    bind:value={pr.op}
                    disabled={!editingFlow}
                  >
                    {#if pr.field === 'height' || pr.field === 'size_gb' || pr.field === 'audio_streams'}
                      <option value="gte">&gt;=</option>
                      {#if pr.field !== 'audio_streams'}<option value="lte">&lt;=</option>{/if}
                    {:else if pr.field === 'hdr'}
                      <option value="is">is</option>
                      <option value="is_not">is_not</option>
                    {:else}
                      <option value="eq">==</option>
                      <option value="neq">!=</option>
                    {/if}
                  </select>
                  {#if pr.field === 'height' || pr.field === 'size_gb' || pr.field === 'audio_streams'}
                    <input
                      id={`cf-num-${selectedNode.id}-${idx}`}
                      name={`cf_num_${selectedNode.id}_${idx}`}
                      type="number"
                      step="0.5"
                      bind:value={pr.number}
                      disabled={!editingFlow}
                    />
                  {:else}
                    <input
                      id={`cf-val-${selectedNode.id}-${idx}`}
                      name={`cf_val_${selectedNode.id}_${idx}`}
                      type="text"
                      bind:value={pr.value}
                      disabled={!editingFlow}
                    />
                  {/if}
                  {#if editingFlow && (selectedNode.predicates?.length || 0) > 1}
                    <button type="button" class="cf-del-btn" onclick={() => removePredicate(selectedNode, idx)} aria-label={t('Remove condition')}>
                      <Trash2 size={13} />
                    </button>
                  {/if}
                </div>
              {/each}
            </div>
            {#if editingFlow}
              <button type="button" class="v-btn-ghost sm-b" onclick={() => addPredicate(selectedNode)}>
                <Plus size={13} /> {t('Add Condition')}
              </button>
            {/if}
          {:else}
            <div class="cf-act-box">
              <strong>{actionLabel(selectedNode.action)}</strong>
              {#if selectedNode.action === 'transcode_preset'}
                <label class="cf-field" for="cf-action-preset">
                  <span>{t('Target Preset')}</span>
                  <select
                    id="cf-action-preset"
                    name="cf_action_preset"
                    bind:value={selectedNode.params.preset}
                    disabled={!editingFlow}
                  >
                    {#each allPresets as p (p.id)}
                      <option value={p.id}>{p.name || p.id}</option>
                    {/each}
                  </select>
                </label>
              {:else if selectedNode.action === 'tidy_audio_subs'}
                <p class="cf-muted">{t('Preferred languages')}: <code>{(selectedNode.params?.languages || ['eng']).join(', ')}</code></p>
              {:else if selectedNode.action === 'replace_or_sidecar'}
                <p class="cf-muted">{t('Mode')}: <code>{selectedNode.params?.mode || 'sidecar'}</code></p>
              {:else if selectedNode.action === 'detect_skip_markers'}
                <p class="cf-muted">{t('Reads chapter metadata and local blackframe boundaries to power one-click Skip Intro and Skip Credits in Watch and Apple apps.')}</p>
              {/if}
            </div>
          {/if}
        {/if}
      </section>

      <!-- Live Dry-Run Simulator + Skip-Intro Scanner -->
      <section class="cf-panel">
        <header class="cf-panel-head">
          <h3><Play size={14} /> {t('Live Dry-Run Simulator')}</h3>
          <button type="button" class="v-btn sm-b" disabled={evalBusy} onclick={runDryRun}>
            <Play size={13} /> {evalBusy ? t('Testing…') : t('Test Flow')}
          </button>
        </header>

        <div class="cf-sample-chips">
          {#each samplePresets as sp (sp.label)}
            <button type="button" class="cf-sample-chip" onclick={() => { sample = { ...sp.data }; runDryRun(); }}>
              <Film size={11} /> {sp.label}
            </button>
          {/each}
        </div>

        <div class="cf-sample-grid">
          <label for="cf-sim-codec">
            <span>{t('Codec')}</span>
            <select id="cf-sim-codec" name="cf_sim_codec" bind:value={sample.video_codec}>
              <option value="h264">H.264</option>
              <option value="hevc">HEVC / x265</option>
              <option value="av1">AV1</option>
              <option value="mpeg2video">MPEG-2</option>
            </select>
          </label>
          <label for="cf-sim-height">
            <span>{t('Height')}</span>
            <select id="cf-sim-height" name="cf_sim_height" bind:value={sample.height}>
              <option value={2160}>2160p (4K)</option>
              <option value={1080}>1080p</option>
              <option value={720}>720p</option>
            </select>
          </label>
          <label for="cf-sim-size">
            <span>{t('Size (GB)')}</span>
            <input id="cf-sim-size" name="cf_sim_size" type="number" step="0.5" min="0.1" max="200" bind:value={sample.size_gb} />
          </label>
          <label for="cf-sim-hdr">
            <span>HDR</span>
            <select id="cf-sim-hdr" name="cf_sim_hdr" bind:value={sample.hdr}>
              <option value="sdr">SDR</option>
              <option value="hdr10">HDR10</option>
              <option value="dv">Dolby Vision</option>
              <option value="hlg">HLG</option>
            </select>
          </label>
        </div>

        {#if evalResult}
          <div class="cf-trace">
            <div class="cf-trace-head">
              <strong>{t('Execution Trace')}</strong>
              <span class="cf-pill active">{(evalResult.actions || []).length} {t('actions planned')}</span>
            </div>
            {#if evalResult.summary}
              <p class="cf-sub">{evalResult.summary}</p>
            {/if}
            {#each evalResult.steps || [] as st, i (`${st.node_id}-${i}`)}
              <div class="cf-step-row" class:held={st.type === 'action' && st.would_run === false}>
                <span class="cf-step-badge">{st.type === 'condition' ? (st.branch === 'then' || st.matched === true ? 'THEN' : 'ELSE') : 'ACT'}</span>
                <div class="cf-step-body">
                  <strong>{st.label || st.node_id}</strong>
                  <span>{st.detail || (st.matched ? t('Condition matched') : t('Condition not met'))}</span>
                </div>
                {#if st.type === 'action' && st.would_run === false}<AlertTriangle size={13} class="cf-warn-ic" />{/if}
              </div>
            {/each}
          </div>
        {/if}

        <form class="cf-marker-form" onsubmit={runMarkerScan}>
          <p class="cf-kicker"><FastForward size={12} /> {t('LOCAL SKIP-INTRO & CREDITS DETECTOR')}</p>
          <div class="cf-marker-row">
            <input
              id="cf-marker-path"
              name="cf_marker_path"
              type="text"
              bind:value={markerPath}
              placeholder={t('Relative library video path (e.g. TV/Show/S01E01.mkv)')}
            />
            <button type="submit" class="v-btn-ghost sm-b" disabled={markerBusy}>
              {markerBusy ? t('Scanning…') : t('Detect')}
            </button>
          </div>
          {#if markerResult}
            <div class="cf-marker-res tnum">
              <span>{t('Source')}: <strong>{markerResult.source || 'none'}</strong></span>
              {#if (markerResult.intro?.end_s || 0) > 0}
                <span>{t('Intro')}: <strong>{fmtSec(markerResult.intro.start_s)} – {fmtSec(markerResult.intro.end_s)}</strong></span>
              {/if}
              {#if (markerResult.credits?.end_s || 0) > 0}
                <span>{t('Credits')}: <strong>{fmtSec(markerResult.credits.start_s)} – {fmtSec(markerResult.credits.end_s)}</strong></span>
              {/if}
            </div>
          {/if}
        </form>
      </section>
    </div>
  {/if}
</div>

<style>
  .cf-root { display: flex; flex-direction: column; gap: 16px; }
  .cf-strip, .cf-canvas-card, .cf-panel {
    padding: 16px 18px;
    border-radius: 15px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(129, 140, 248, 0.24);
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .cf-strip-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .cf-strip-head h2 { margin: 0; display: inline-flex; align-items: center; gap: 8px; font-size: 1.05rem; color: #f8fafc; }
  .cf-strip-head p { margin: 4px 0 0; font-size: 0.82rem; color: #94a3b8; }
  .cf-head-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

  .cf-flow-cards { display: grid; grid-template-columns: repeat(auto-fit, minmax(230px, 1fr)); gap: 10px; }
  .cf-flow-card {
    padding: 12px 13px;
    border-radius: 12px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(8, 13, 26, 0.68);
    color: #e2e8f0;
    text-align: left;
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: 5px;
    transition: all 0.14s ease;
  }
  .cf-flow-card:hover { border-color: rgba(129, 140, 248, 0.5); }
  .cf-flow-card.selected {
    border-color: #818cf8;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.2), rgba(56, 189, 248, 0.1));
  }
  .cf-fc-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .cf-fc-top strong { font-size: 0.85rem; color: #f8fafc; }
  .cf-flow-card p { margin: 0; font-size: 0.74rem; color: #94a3b8; line-height: 1.4; }
  .cf-pill {
    padding: 2px 7px;
    border-radius: 999px;
    font-size: 0.66rem;
    font-weight: 700;
    background: rgba(148, 163, 184, 0.18);
    color: #cbd5e1;
    white-space: nowrap;
  }
  .cf-pill.active { background: rgba(16, 185, 129, 0.22); color: #6ee7b7; }
  .cf-pill.custom { background: rgba(99, 102, 241, 0.24); color: #c7d2fe; }

  .cf-canvas-bar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
  .cf-canvas-meta { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; font-size: 0.84rem; color: #f8fafc; }
  .cf-legend { display: inline-flex; align-items: center; gap: 5px; font-size: 0.7rem; color: #94a3b8; font-weight: 700; }
  .cf-legend em { width: 8px; height: 8px; border-radius: 50%; display: inline-block; }
  .dot-then { background: #34d399; }
  .dot-else { background: #fbbf24; }
  .dot-next { background: #818cf8; }
  .cf-name-input {
    padding: 6px 10px;
    border-radius: 8px;
    border: 1px solid rgba(129, 140, 248, 0.35);
    background: rgba(8, 13, 26, 0.85);
    color: #f8fafc;
    font-size: 0.82rem;
    min-width: 220px;
  }

  .cf-svg-scroll {
    overflow-x: auto;
    border-radius: 12px;
    background: radial-gradient(circle at 20% 20%, rgba(99, 102, 241, 0.12), transparent 45%), rgba(7, 11, 22, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .cf-svg { display: block; }
  .cf-edge.then { stroke: rgba(52, 211, 153, 0.55); }
  .cf-edge.else { stroke: rgba(251, 191, 36, 0.55); stroke-dasharray: 5 4; }
  .cf-edge.next { stroke: rgba(129, 140, 248, 0.55); }
  .cf-edge.active { stroke: #34d399; stroke-dasharray: none; }
  .cf-edge-lbl { font-size: 9px; font-weight: 800; letter-spacing: 0.06em; }
  .cf-edge-lbl.then { fill: #6ee7b7; }
  .cf-edge-lbl.else { fill: #fde68a; }
  .cf-edge-lbl.next { fill: #a5b4fc; }

  .cf-node { cursor: pointer; }
  .cf-node rect {
    fill: rgba(15, 23, 42, 0.94);
    stroke: rgba(148, 163, 184, 0.32);
    stroke-width: 1.5;
    transition: all 0.14s ease;
  }
  .cf-node.cond rect { stroke: rgba(56, 189, 248, 0.55); }
  .cf-node.act rect { stroke: rgba(129, 140, 248, 0.55); }
  .cf-node.hit rect { stroke: #34d399; stroke-width: 2.4; fill: rgba(16, 185, 129, 0.14); }
  .cf-node.sel rect { stroke: #c7d2fe; stroke-width: 2.5; }
  .cf-node-kind { font-size: 9px; font-weight: 800; fill: #38bdf8; letter-spacing: 0.08em; }
  .cf-node.act .cf-node-kind { fill: #a5b4fc; }
  .cf-node-title { font-size: 12px; font-weight: 700; fill: #f8fafc; }
  .cf-node-sub { font-size: 10px; fill: #94a3b8; }

  .cf-two-col { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
  @media (max-width: 960px) { .cf-two-col { grid-template-columns: 1fr; } }
  .cf-panel-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
  .cf-panel-head h3 { margin: 0; display: inline-flex; align-items: center; gap: 7px; font-size: 0.92rem; color: #f8fafc; }
  .cf-hint-tag { font-size: 0.72rem; color: #94a3b8; }

  .cf-comb-row { display: flex; flex-direction: column; gap: 6px; font-size: 0.78rem; color: #cbd5e1; }
  .cf-comb-pills { display: flex; gap: 6px; flex-wrap: wrap; }
  .cf-comb-pills button {
    padding: 6px 10px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(8, 13, 26, 0.7);
    color: #cbd5e1;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
  }
  .cf-comb-pills button.active { border-color: #38bdf8; background: rgba(56, 189, 248, 0.2); color: #e0f2fe; }
  .cf-pred-list { display: flex; flex-direction: column; gap: 7px; }
  .cf-pred-row { display: grid; grid-template-columns: minmax(0, 1.2fr) minmax(64px, 80px) minmax(0, 1fr) auto; gap: 6px; align-items: center; }
  .cf-pred-row select, .cf-pred-row input, .cf-sample-grid select, .cf-sample-grid input, .cf-act-box select, .cf-marker-row input {
    min-width: 0;
    max-width: 100%;
    padding: 7px 9px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(8, 13, 26, 0.85);
    color: #f8fafc;
    font-size: 0.78rem;
  }
  @media (max-width: 480px) {
    .cf-pred-row { grid-template-columns: minmax(0, 1fr) auto; }
  }
  .cf-del-btn {
    border: 1px solid rgba(244, 63, 94, 0.35);
    background: rgba(244, 63, 94, 0.14);
    color: #fda4af;
    border-radius: 8px;
    width: 30px;
    height: 30px;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .cf-act-box { display: flex; flex-direction: column; gap: 9px; }
  .cf-field { display: flex; flex-direction: column; gap: 5px; font-size: 0.78rem; color: #cbd5e1; }
  .cf-muted { margin: 0; font-size: 0.78rem; color: #94a3b8; line-height: 1.45; }

  .cf-sample-chips { display: flex; flex-wrap: wrap; gap: 6px; }
  .cf-sample-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 5px 9px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.3);
    background: rgba(99, 102, 241, 0.14);
    color: #c7d2fe;
    font-size: 0.72rem;
    font-weight: 600;
    cursor: pointer;
  }
  .cf-sample-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 8px; }
  @media (max-width: 640px) { .cf-sample-grid { grid-template-columns: repeat(2, 1fr); } }
  .cf-sample-grid label { display: flex; flex-direction: column; gap: 4px; font-size: 0.72rem; color: #94a3b8; }

  .cf-trace {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 10px 12px;
    border-radius: 10px;
    background: rgba(8, 13, 26, 0.78);
    border: 1px solid rgba(52, 211, 153, 0.25);
  }
  .cf-trace-head { display: flex; align-items: center; justify-content: space-between; font-size: 0.78rem; color: #e2e8f0; }
  .cf-step-row { display: flex; align-items: flex-start; gap: 8px; font-size: 0.75rem; color: #cbd5e1; }
  .cf-step-badge {
    padding: 2px 6px;
    border-radius: 5px;
    background: rgba(99, 102, 241, 0.25);
    color: #c7d2fe;
    font-size: 0.65rem;
    font-weight: 800;
    flex-shrink: 0;
  }
  .cf-step-body { display: flex; flex-direction: column; gap: 1px; }
  .cf-step-body span { color: #94a3b8; }
  .cf-step-row.held { color: #fde68a; }
  .cf-warn-ic { color: #fbbf24; flex-shrink: 0; }

  .cf-marker-form {
    padding-top: 10px;
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .cf-kicker { margin: 0; display: inline-flex; align-items: center; gap: 5px; font-size: 0.68rem; font-weight: 800; letter-spacing: 0.08em; color: #38bdf8; }
  .cf-marker-row { display: flex; gap: 8px; }
  .cf-marker-row input { flex: 1; }
  .cf-marker-res { display: flex; flex-wrap: wrap; gap: 12px; font-size: 0.76rem; color: #a7f3d0; }
</style>
