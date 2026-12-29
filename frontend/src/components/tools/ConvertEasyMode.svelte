<script>
  import { onDestroy } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import {
    RefreshCw, Film, FolderOpen, X, Search, CheckCircle2, SlidersHorizontal,
    ChevronLeft, ChevronRight, Play, Zap, Info, AlertTriangle, ScanSearch, Plus,
  } from '@lucide/svelte';
  import LibraryFolderModal from '../LibraryFolderModal.svelte';
  import {
    BEGINNER_GOALS, baseName, parentDir, isDerivedCopy, fmtSize,
  } from './convert.js';

  let {
    mediaDir = '',
    mainRootId = '',
    libraryFiles = [],
    rootFolders = [],
    selectedFolder = '',
    easyFolderFiles = null,
    easyFolderLoading = false,
    advFolderFiles = null,
    pickerQuery = $bindable(),
    hideDerivedCopies = $bindable(),
    selectedRelMap = $bindable(),
    confirmBatchReplace = $bindable(),
    convRule = $bindable(),
    hwFamily = $bindable(),
    optPreset = $bindable(),
    rulePreview = $bindable(),
    dryRunResult = $bindable(),
    customPresets = [],
    allConvertPresets = [],
    gpuInv = null,
    dryRunBusy = false,
    dryRunError = '',
    sampleQueueing = false,
    testQueueing = false,
    rulePreviewing = false,
    friendlyPresetName,
    loadMediaLab,
    selectEasyFolder,
    reloadTranscodes,
    runDryRunPlan,
    queueSampleTestFile,
    queueSafeTestFile,
    openNewConvertProfile,
    previewConvertRule,
    onInspectFile = null,
    onOpenQueue = null,
    onNotice,
  } = $props();

  const MAX_BATCH = 25;
  let easyBrowseOpen = $state(false);
  let batchQueueing = $state(false);
  let pageSize = $state(15);
  let page = $state(1);

  const activeEasySource = $derived(selectedFolder ? (easyFolderFiles ?? []) : libraryFiles);
  const derivedCopyCount = $derived(activeEasySource.filter((f) => isDerivedCopy(f)).length);
  const easyBaseFiles = $derived(hideDerivedCopies ? activeEasySource.filter((f) => !isDerivedCopy(f)) : activeEasySource);
  const easyPickerFiles = $derived.by(() => {
    const q = pickerQuery.trim().toLowerCase();
    return easyBaseFiles.filter((f) => {
      if (!q) return true;
      return (
        String(f.rel_path || '').toLowerCase().includes(q) ||
        String(f.title || '').toLowerCase().includes(q)
      );
    });
  });

  const totalPages = $derived(Math.max(1, Math.ceil(easyPickerFiles.length / pageSize)));
  $effect(() => {
    // Reset or clamp page when filter/folder/size changes.
    const _len = easyPickerFiles.length;
    const _sz = pageSize;
    if (page > Math.max(1, Math.ceil(_len / _sz))) {
      page = Math.max(1, Math.ceil(_len / _sz));
    }
  });
  const pagedFiles = $derived(easyPickerFiles.slice((page - 1) * pageSize, page * pageSize));

  const knownFilesByRel = $derived.by(() => {
    const m = new Map();
    for (const f of libraryFiles) m.set(f.rel_path, f);
    for (const f of easyFolderFiles || []) m.set(f.rel_path, f);
    for (const f of advFolderFiles || []) m.set(f.rel_path, f);
    return m;
  });

  const selectedFiles = $derived.by(() => {
    const out = [];
    for (const [rel, on] of Object.entries(selectedRelMap)) {
      if (!on) continue;
      out.push(knownFilesByRel.get(rel) || { rel_path: rel, name: baseName(rel), size_bytes: 0, ext: '' });
    }
    return out;
  });
  const selectedTotalBytes = $derived(selectedFiles.reduce((acc, f) => acc + (Number(f.size_bytes) || 0), 0));
  const shownTotalBytes = $derived(easyPickerFiles.reduce((acc, f) => acc + (Number(f.size_bytes) || 0), 0));
  const effectiveTargets = $derived.by(() => {
    if (selectedFiles.length > 0) return selectedFiles;
    if (selectedFolder && easyPickerFiles.length > 0) return easyPickerFiles;
    return [];
  });
  const firstPreviewMatch = $derived((rulePreview?.items || []).find((it) => it.matches) || null);
  const sampleTargetFile = $derived(selectedFiles[0] || pagedFiles[0] || firstPreviewMatch || libraryFiles[0] || null);

  const av1Hardware = $derived(gpuInv?.formats?.av1 === 'hardware');
  const presetOptions = $derived.by(() => {
    const goals = BEGINNER_GOALS
      .filter((g) => !g.needsHardware || av1Hardware || convRule.target_preset === g.id)
      .map((g) => ({ id: g.id, name: t(g.title) }));
    const custom = (customPresets || []).map((cp) => ({ id: cp.id, name: `${cp.name} (${t('Custom')})` }));
    const known = new Set([...goals.map((g) => g.id), ...custom.map((c) => c.id)]);
    const extra = (allConvertPresets || [])
      .filter((p) => !known.has(p.id))
      .map((p) => ({ id: p.id, name: p.name }));
    return [...goals, ...custom, ...extra];
  });

  const allPageSelected = $derived(
    pagedFiles.length > 0 && pagedFiles.every((f) => Boolean(selectedRelMap[f.rel_path]))
  );

  function togglePickFile(relPath) {
    const next = { ...selectedRelMap };
    if (next[relPath]) delete next[relPath];
    else next[relPath] = true;
    selectedRelMap = next;
    confirmBatchReplace = false;
  }

  function togglePageSelection() {
    const next = { ...selectedRelMap };
    if (allPageSelected) {
      for (const f of pagedFiles) delete next[f.rel_path];
    } else {
      for (const f of pagedFiles) next[f.rel_path] = true;
    }
    selectedRelMap = next;
    confirmBatchReplace = false;
  }

  function selectAllShownFiles() {
    const next = { ...selectedRelMap };
    for (const f of easyPickerFiles) next[f.rel_path] = true;
    selectedRelMap = next;
    confirmBatchReplace = false;
  }

  function clearPickedFiles() {
    selectedRelMap = {};
    confirmBatchReplace = false;
  }

  function selectMatchingPreviewFiles() {
    const matched = (rulePreview?.items || []).filter((it) => it.matches && it.rel_path);
    if (matched.length === 0) return;
    const next = {};
    for (const it of matched) next[it.rel_path] = true;
    selectedRelMap = next;
    confirmBatchReplace = false;
    onNotice?.(`${t('Selected matching files:')} ${matched.length}`);
  }

  let confirmBatchTimer = null;

  onDestroy(() => {
    clearTimeout(confirmBatchTimer);
  });

  function onPresetChange(id) {
    convRule.target_preset = id;
    optPreset = id;
    if (id === '1080p-h264-compat') convRule.protect_hdr = true;
    rulePreview = null;
    confirmBatchReplace = false;
    clearTimeout(confirmBatchTimer);
  }

  async function queueSelectedConversion() {
    const targets = effectiveTargets;
    if (targets.length === 0 || batchQueueing) return;
    if (convRule.replace_original && !confirmBatchReplace) {
      confirmBatchReplace = true;
      clearTimeout(confirmBatchTimer);
      confirmBatchTimer = setTimeout(() => (confirmBatchReplace = false), 5000);
      return;
    }
    confirmBatchReplace = false;
    clearTimeout(confirmBatchTimer);
    batchQueueing = true;
    let queued = 0;
    let skipped = 0;
    let inCodec = 0;
    let failed = 0;
    let more = false;
    const settled = new Set();
    try {
      for (const f of targets) {
        if (queued >= MAX_BATCH) {
          more = true;
          break;
        }
        const res = await fetch('/api/v1/media/transcodes', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            rel_path: f.rel_path,
            root_id: mainRootId || undefined,
            preset_id: convRule.target_preset || '1080p-hevc-direct',
            hw: hwFamily || 'auto',
            replace_original: Boolean(convRule.replace_original),
            skip_done: true,
            skip_already_target: Boolean(convRule.skip_already_target),
          }),
        });
        if (res.ok || res.status === 409) settled.add(f.rel_path);
        if (res.ok) queued++;
        else if (res.status === 409) {
          const why = await res.json().catch(() => null);
          if (String(why?.detail || '').startsWith('Already encoded in')) inCodec++;
          else skipped++;
        }
        else failed++;
      }
      let msg = `${t('Queued for conversion:')} ${queued}`;
      if (skipped > 0) msg += ` · ${t('Skipped (already queued or nothing to convert):')} ${skipped}`;
      if (inCodec > 0) msg += ` · ${t('Skip files already in target codec')}: ${inCodec}`;
      if (failed > 0) msg += ` · ${t('Could not queue:')} ${failed}`;
      if (more) msg += ` (${t('press again for the next files')})`;
      onNotice?.(msg);
      selectedRelMap = Object.fromEntries(Object.entries(selectedRelMap).filter(([rel]) => !settled.has(rel)));
      await reloadTranscodes();
      if (queued > 0) onOpenQueue?.();
    } catch (err) {
      onNotice?.(err?.message || 'Network error queueing conversion.');
    } finally {
      batchQueueing = false;
    }
  }
</script>

<div class="cvl-root">
  <!-- Compact Filter & Folder Toolbar -->
  <section class="v-card cvl-toolbar">
    {#if rootFolders.length > 0}
      <div class="cvl-folder-strip">
        <button type="button" class="cvl-fpill" class:active={selectedFolder === ''} aria-pressed={selectedFolder === ''} onclick={() => { page = 1; confirmBatchReplace = false; selectEasyFolder(''); }}>
          <FolderOpen size={12} /> {t('All Library')}
        </button>
        {#each rootFolders.slice(0, 10) as dir (dir.path)}
          <button
            type="button"
            class="cvl-fpill"
            class:active={selectedFolder === dir.path || selectedFolder.startsWith(dir.path + '/')} aria-pressed={selectedFolder === dir.path || selectedFolder.startsWith(dir.path + '/')}
            onclick={() => { page = 1; confirmBatchReplace = false; selectEasyFolder(dir.path); }}
          >
            <FolderOpen size={12} /> {dir.name}
          </button>
        {/each}
        <button type="button" class="cvl-fpill browse" onclick={() => { confirmBatchReplace = false; easyBrowseOpen = true; }}>
          {t('Browse Folder…')}
        </button>
        {#if selectedFolder}
          <span class="cvl-active-folder" title={selectedFolder}>
            <span class="mono">{selectedFolder}</span>
            <button type="button" class="cvl-clear-x" aria-label={t('Clear folder filter')} onclick={() => { page = 1; confirmBatchReplace = false; selectEasyFolder(''); }}>
              <X size={11} />
            </button>
          </span>
        {/if}
      </div>
    {/if}

    <div class="cvl-filter-row">
      {#if rootFolders.length === 0}
        <button type="button" class="v-btn-ghost xs-b" onclick={() => (easyBrowseOpen = true)}>
          <FolderOpen size={13} /> {t('Browse Folder…')}
        </button>
      {/if}

      <div class="search-wrap cvl-search">
        <Search size={13} class="s-ic" />
        <input
          id="mc-file-search"
          name="mc_file_search"
          aria-label={t('Filter library files')}
          class="v-input s-in"
          type="search"
          placeholder={t('Filter by movie, show, or filename…')}
          value={pickerQuery}
          oninput={(e) => { pickerQuery = e.currentTarget.value; page = 1; confirmBatchReplace = false; }}
        />
      </div>

      {#if derivedCopyCount > 0}
        <label class="rule-chk cvl-hide-chk">
          <input id="mc-hide-derived" name="mc_hide_derived" type="checkbox" bind:checked={hideDerivedCopies} onchange={() => { confirmBatchReplace = false; }} />
          <span>{t('Hide copies')} ({derivedCopyCount})</span>
        </label>
      {/if}

      <select
        id="mc-page-size"
        name="mc_page_size"
        aria-label={t('Rows per page')}
        class="v-input cvl-per-page"
        value={pageSize}
        onchange={(e) => { pageSize = Number(e.currentTarget.value) || 15; page = 1; }}
      >
        <option value={15}>15 / pg</option>
        <option value={25}>25 / pg</option>
        <option value={50}>50 / pg</option>
      </select>

      <button type="button" class="v-btn-ghost xs-b" disabled={rulePreviewing} onclick={previewConvertRule} title={t('Smart Filter Check')}>
        <Search size={12} /> {rulePreviewing ? t('Scanning…') : t('Smart Filter')}
      </button>

      <button type="button" class="v-btn-ghost xs-b" onclick={loadMediaLab} aria-label={t('Refresh')} title={t('Refresh')}>
        <RefreshCw size={12} />
      </button>
    </div>
  </section>

  <!-- Docked Batch Action Bar (Preset + Safety + Convert CTA Always Within Reach) -->
  <section class="v-card cvl-batch-bar" aria-label={t('Batch conversion controls')}>
    <div class="cvl-batch-left">
      <button type="button" class="v-btn-ghost xs-b" disabled={easyPickerFiles.length === 0 || easyFolderLoading} onclick={selectAllShownFiles}>
        {t('Select All')} ({easyPickerFiles.length})
      </button>
      {#if selectedFiles.length > 0}
        <button type="button" class="v-btn-ghost xs-b" onclick={clearPickedFiles}>{t('Clear')}</button>
        <span class="st-pill st-indigo tnum">{selectedFiles.length} {t('selected')} · {fmtSize(selectedTotalBytes)}</span>
      {:else if selectedFolder && easyPickerFiles.length > 0}
        <span class="st-pill st-green tnum">{selectedFolder} · {easyPickerFiles.length} ({fmtSize(shownTotalBytes)})</span>
      {:else}
        <span class="cvl-hint tnum">{easyPickerFiles.length} {t('video files in')} <code>{mediaDir || '/data/media'}</code></span>
      {/if}
    </div>

    <div class="cvl-batch-right">
      <div class="cvl-preset-wrap">
        <select
          id="mc-batch-preset"
          name="mc_batch_preset"
          aria-label={t('Conversion preset')}
          class="v-input cvl-preset-sel"
          value={convRule.target_preset}
          onchange={(e) => onPresetChange(e.currentTarget.value)}
        >
          {#each presetOptions as opt (opt.id)}
            <option value={opt.id}>{opt.name}</option>
          {/each}
        </select>
        <button type="button" class="v-btn-ghost xs-b" title={t('New Custom Profile')} aria-label={t('New Custom Profile')} onclick={() => openNewConvertProfile(null)}>
          <Plus size={12} />
        </button>
      </div>

      <div class="cvl-seg" role="radiogroup" aria-label={t('Output Safety')}>
        <button type="button" role="radio" aria-checked={!convRule.replace_original} class:active={!convRule.replace_original} onclick={() => (convRule.replace_original = false)}>
          {t('Safe Copy')}
        </button>
        <button type="button" role="radio" aria-checked={convRule.replace_original} class="warn" class:active={convRule.replace_original} onclick={() => (convRule.replace_original = true)}>
          {t('Replace')}
        </button>
      </div>

      <button
        type="button"
        class="v-btn-ghost xs-b"
        disabled={dryRunBusy || !sampleTargetFile}
        title={sampleTargetFile ? `${t('Dry-Run Plan')}: ${baseName(sampleTargetFile.rel_path)}` : ''}
        onclick={() => runDryRunPlan(sampleTargetFile?.rel_path, convRule.target_preset)}
      >
        <SlidersHorizontal size={12} /> {dryRunBusy ? t('…') : t('Dry-Run')}
      </button>

      <button
        type="button"
        class="v-btn-ghost xs-b"
        disabled={sampleQueueing || !sampleTargetFile}
        title={sampleTargetFile ? `${t('Test 30s Sample')}: ${baseName(sampleTargetFile.rel_path)}` : ''}
        onclick={() => queueSampleTestFile(sampleTargetFile?.rel_path, convRule.target_preset, 30)}
      >
        <Zap size={12} /> {t('30s')}
      </button>

      <button
        type="button"
        class="v-btn xs-b cvl-go-btn"
        onclick={queueSelectedConversion}
        disabled={batchQueueing || effectiveTargets.length === 0}
      >
        <Play size={12} />
        {#if confirmBatchReplace}
          {t('Confirm Replace')} ({Math.min(MAX_BATCH, effectiveTargets.length)})?
        {:else if batchQueueing}
          {t('Queueing…')}
        {:else if selectedFiles.length > 0}
          {t('Convert')} ({Math.min(MAX_BATCH, selectedFiles.length)})
        {:else if selectedFolder && easyPickerFiles.length > 0}
          {t('Convert Folder')} ({Math.min(MAX_BATCH, easyPickerFiles.length)})
        {:else}
          {t('Convert')}
        {/if}
      </button>
    </div>
  </section>

  <!-- Inline Dismissible Dry-Run Plan or Smart Filter Preview -->
  {#if dryRunError}
    <div class="pb-err" role="alert">{dryRunError}</div>
  {/if}
  {#if dryRunResult}
    <section class="dry-card">
      <div class="dry-head">
        <div class="dry-title-wrap">
          <span class="st-pill st-indigo">{t('Dry-Run Plan')}</span>
          <strong>{baseName(dryRunResult.rel_path)}</strong>
        </div>
        <div class="dry-acts">
          <button type="button" class="v-btn-ghost xs-b" disabled={sampleQueueing} onclick={() => queueSampleTestFile(dryRunResult.rel_path, dryRunResult.preset?.id, 30)}>
            <Zap size={12} /> {t('Encode 30s Sample')}
          </button>
          <button type="button" class="icon-mini" aria-label={t('Dismiss dry-run preview')} onclick={() => (dryRunResult = null)}>
            <X size={13} />
          </button>
        </div>
      </div>
      <div class="dry-grid tnum">
        <div class="dry-item"><span>{t('Encoder')}</span><strong>{dryRunResult.plan?.encoder} ({dryRunResult.hw_selected})</strong></div>
        <div class="dry-item"><span>{t('Video')}</span><strong>{dryRunResult.plan?.video_summary || '—'}</strong></div>
        <div class="dry-item"><span>{t('Audio')}</span><strong>{dryRunResult.plan?.audio_summary || '—'}</strong></div>
        <div class="dry-item"><span>{t('Est. Output Size')}</span><strong>{fmtSize(dryRunResult.size_before_bytes)} → ~{fmtSize(dryRunResult.estimated_size_bytes)} (~{dryRunResult.estimated_savings_pct}% {t('smaller')})</strong></div>
      </div>
      {#if dryRunResult.plan?.nothing_to_do || dryRunResult.replace_conflict || dryRunResult.plan?.keeps_original_if_not_smaller}
        <div class="dry-notes">
          {#if dryRunResult.plan?.nothing_to_do}<div><Info size={12} /> {t('Nothing to convert: this file already matches the profile.')}</div>{/if}
          {#if dryRunResult.replace_conflict}<div><AlertTriangle size={12} /> {dryRunResult.replace_conflict}</div>{/if}
          {#if dryRunResult.plan?.keeps_original_if_not_smaller}<div><Info size={12} /> {t('If the result is not smaller, your original is kept.')}</div>{/if}
        </div>
      {/if}
      {#if dryRunResult.plan?.warnings?.length > 0}
        <div class="dry-warns">
          {#each dryRunResult.plan.warnings as w}<div><AlertTriangle size={12} /> {w}</div>{/each}
        </div>
      {/if}
      <details class="dry-cmd">
        <summary>{t('Inspect FFmpeg Command Preview')}</summary>
        <pre>{dryRunResult.ffmpeg_preview}</pre>
      </details>
    </section>
  {/if}

  {#if rulePreview}
    <section class="rule-prev-box">
      <div class="prev-head">
        <div class="prev-summary tnum">
          <strong>{rulePreview.matching}</strong> / {rulePreview.scanned} {t('scanned files match')}
          {#if rulePreview.folder}<code>{rulePreview.folder}</code>{/if}
          · <span class="muted">{friendlyPresetName(convRule.target_preset)}</span>
        </div>
        <div class="dry-acts">
          {#if (rulePreview.matching || 0) > 0}
            <button type="button" class="v-btn-ghost xs-b" onclick={selectMatchingPreviewFiles}>
              <CheckCircle2 size={12} /> {t('Select Matching')} ({rulePreview.matching})
            </button>
          {/if}
          <button type="button" class="icon-mini" aria-label={t('Dismiss')} onclick={() => (rulePreview = null)}>
            <X size={13} />
          </button>
        </div>
      </div>
      {#if (rulePreview.items || []).length > 0}
        <div class="prev-list">
          {#each (rulePreview.items || []).slice(0, 8) as item (item.rel_path || item.name)}
            <div class="rule-prev-row">
              <span class="st-pill {item.matches ? 'st-green' : 'st-slate'}">{item.matches ? t('Ready') : t('Skipped')}</span>
              <strong class="prev-name">{item.name}</strong>
              <span class="prev-reason">{item.reason}</span>
              {#if item.matches && item.rel_path}
                <button type="button" class="v-btn-ghost xs-b" disabled={sampleQueueing} onclick={() => queueSampleTestFile(item.rel_path, convRule.target_preset, 30)}>
                  {t('30s')}
                </button>
                <button type="button" class="v-btn-ghost xs-b" disabled={testQueueing} onclick={() => queueSafeTestFile(item.rel_path)}>
                  {t('Convert')}
                </button>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </section>
  {/if}

  <!-- Dense Paginated Media Table -->
  <section class="v-card cvl-table-card">
    {#if easyFolderLoading}
      <div class="empty-mini">
        <RefreshCw size={20} class="spin" />
        <p>{t('Scanning selected folder…')}</p>
      </div>
    {:else if libraryFiles.length === 0 && rootFolders.length === 0}
      <div class="empty-mini">
        <Film size={22} />
        <p>{t('No playable video files found in')} <code>{mediaDir || '/data/media'}</code>.</p>
      </div>
    {:else if easyPickerFiles.length === 0}
      <div class="empty-mini">
        <Film size={20} />
        <p>{t('No video files match this folder or filter.')}</p>
      </div>
    {:else}
      <div class="cvl-thead">
        <label class="cvl-th-chk" title={t('Select page')}>
          <input
            id="mc-pick-page-all"
            name="mc_pick_page_all"
            type="checkbox"
            aria-label={t('Select all files on this page')}
            checked={allPageSelected}
            onchange={togglePageSelection}
          />
        </label>
        <span class="cvl-th-name">{t('File')}</span>
        <span class="cvl-th-fmt">{t('Format')}</span>
        <span class="cvl-th-size">{t('Size')}</span>
        <span class="cvl-th-acts">{t('Actions')}</span>
      </div>

      <div class="cvl-tbody">
        {#each pagedFiles as f, idx (f.rel_path)}
          {@const checked = Boolean(selectedRelMap[f.rel_path])}
          <div class="cvl-row" class:picked={checked}>
            <label class="cvl-cell-chk">
              <input
                id={'mc-pick-' + ((page - 1) * pageSize + idx)}
                name={'mc_pick_' + ((page - 1) * pageSize + idx)}
                type="checkbox"
                aria-label={`${t('Select')} ${f.name}`}
                {checked}
                onchange={() => togglePickFile(f.rel_path)}
              />
            </label>
            <div class="cvl-cell-name">
              <strong title={f.rel_path}>{f.name}</strong>
              <span class="cvl-dir">{parentDir(f.rel_path) || t('Library Root')}</span>
            </div>
            <div class="cvl-cell-fmt">
              {#if isDerivedCopy(f)}
                <span class="st-pill st-slate">{f.variant || t('Copy')}</span>
              {/if}
              <span class="ext-tag">{(f.ext || '').toUpperCase()}</span>
            </div>
            <div class="cvl-cell-size tnum">{fmtSize(f.size_bytes)}</div>
            <div class="cvl-cell-acts">
              {#if onInspectFile}
                <button
                  type="button"
                  class="icon-mini"
                  title={t('Inspect streams')}
                  aria-label={t('Inspect streams')}
                  onclick={() => onInspectFile(f.rel_path)}
                >
                  <ScanSearch size={12} />
                </button>
              {/if}
              <button
                type="button"
                class="v-btn-ghost xxs-b"
                disabled={dryRunBusy}
                title={t('Preview FFmpeg plan (zero writes)')}
                onclick={() => runDryRunPlan(f.rel_path, convRule.target_preset)}
              >
                {t('Plan')}
              </button>
              <button
                type="button"
                class="v-btn-ghost xxs-b"
                disabled={sampleQueueing}
                title={t('Encode a safe 30-second sample')}
                onclick={() => queueSampleTestFile(f.rel_path, convRule.target_preset, 30)}
              >
                {t('30s')}
              </button>
              <button
                type="button"
                class="icon-mini play"
                disabled={testQueueing}
                title={t('Queue conversion')}
                aria-label={t('Queue conversion')}
                onclick={() => queueSafeTestFile(f.rel_path)}
              >
                <Play size={11} />
              </button>
            </div>
          </div>
        {/each}
      </div>

      <footer class="cvl-pager tnum">
        <span class="cvl-pg-range">
          {(page - 1) * pageSize + 1}–{Math.min(easyPickerFiles.length, page * pageSize)} {t('of')} {easyPickerFiles.length}
        </span>
        <div class="cvl-pg-btns">
          <button type="button" class="v-btn-ghost xs-b" disabled={page <= 1} onclick={() => (page = Math.max(1, page - 1))} aria-label={t('Previous')}>
            <ChevronLeft size={13} /> {t('Prev')}
          </button>
          <span class="cvl-pg-num">{page} / {totalPages}</span>
          <button type="button" class="v-btn-ghost xs-b" disabled={page >= totalPages} onclick={() => (page = Math.min(totalPages, page + 1))} aria-label={t('Next')}>
            {t('Next')} <ChevronRight size={13} />
          </button>
        </div>
      </footer>
    {/if}
  </section>
</div>

{#if easyBrowseOpen}
  <LibraryFolderModal
    idPrefix="mc-easy-folder"
    title={t('Choose Folder to Convert')}
    initialPath={selectedFolder}
    onSelect={(dir) => { page = 1; selectEasyFolder(dir); }}
    onClose={() => (easyBrowseOpen = false)}
  />
{/if}

<style>
  .cvl-root { display: flex; flex-direction: column; gap: 10px; }

  .cvl-toolbar { display: flex; flex-direction: column; gap: 9px; padding: 11px 14px; }
  .cvl-folder-strip {
    display: flex; align-items: center; gap: 6px; overflow-x: auto; scrollbar-width: none; padding-bottom: 2px;
  }
  .cvl-folder-strip::-webkit-scrollbar { display: none; }
  .cvl-fpill {
    display: inline-flex; align-items: center; gap: 5px; height: 27px; padding: 0 10px; border-radius: 999px;
    font-size: 0.74rem; font-weight: 600; cursor: pointer; color: #cbd5e1; white-space: nowrap; flex-shrink: 0;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.18);
    transition: all 0.14s ease;
  }
  .cvl-fpill:hover { border-color: rgba(129, 140, 248, 0.5); color: #f8fafc; }
  .cvl-fpill.active { background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.65); color: #f8fafc; }
  .cvl-fpill.browse { border-style: dashed; color: #94a3b8; }
  .cvl-active-folder {
    display: inline-flex; align-items: center; gap: 5px; height: 27px; padding: 0 8px; border-radius: 999px;
    background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(251, 191, 36, 0.4);
    color: #fde68a; font-size: 0.72rem; max-width: 260px; flex-shrink: 0;
  }
  .cvl-active-folder span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .cvl-clear-x {
    display: grid; place-items: center; width: 16px; height: 16px; border-radius: 50%; border: none;
    background: rgba(15, 23, 42, 0.65); color: #fde68a; cursor: pointer;
  }

  .cvl-filter-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .search-wrap { position: relative; display: flex; align-items: center; }
  .search-wrap :global(.s-ic) { position: absolute; left: 9px; color: var(--dim); pointer-events: none; }
  .cvl-search { flex: 1 1 220px; min-width: 170px; }
  .s-in { padding-left: 28px !important; width: 100%; height: 31px; font-size: 0.78rem; }
  .rule-chk { display: inline-flex; align-items: center; gap: 6px; font-size: 0.75rem; color: #cbd5e1; cursor: pointer; white-space: nowrap; }
  .cvl-hide-chk { padding: 0 4px; }
  .cvl-per-page { width: 84px; height: 31px; padding: 0 7px; font-size: 0.75rem; }

  .cvl-batch-bar {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 9px 14px;
    background: linear-gradient(135deg, rgba(15, 23, 42, 0.88), rgba(30, 41, 59, 0.68));
    border-color: rgba(129, 140, 248, 0.24);
  }
  .cvl-batch-left, .cvl-batch-right { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .cvl-hint { font-size: 0.74rem; color: #94a3b8; }
  .cvl-hint code { font-size: 0.72rem; color: #cbd5e1; }
  .cvl-preset-wrap { display: inline-flex; align-items: center; gap: 4px; }
  .cvl-preset-sel { height: 28px; padding: 0 8px; font-size: 0.75rem; max-width: 220px; }
  .cvl-seg {
    display: inline-flex; padding: 2px; border-radius: 7px;
    background: rgba(10, 15, 28, 0.82); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .cvl-seg button {
    height: 23px; padding: 0 8px; border: none; border-radius: 5px;
    background: transparent; color: #94a3b8; font-size: 0.71rem; font-weight: 600; cursor: pointer;
  }
  .cvl-seg button.active { background: rgba(16, 185, 129, 0.22); color: #6ee7b7; }
  .cvl-seg button.warn.active { background: rgba(245, 158, 11, 0.22); color: #fcd34d; }
  .cvl-go-btn { padding: 0 12px !important; }

  .cvl-table-card { padding: 0; overflow: hidden; }
  .cvl-thead {
    display: grid;
    grid-template-columns: 32px minmax(0, 1fr) 86px 84px 168px;
    align-items: center;
    gap: 8px;
    padding: 8px 14px;
    background: rgba(10, 15, 28, 0.65);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    font-size: 0.67rem; font-weight: 800; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8;
  }
  .cvl-th-chk, .cvl-cell-chk { display: flex; align-items: center; justify-content: center; cursor: pointer; }
  .cvl-th-chk input, .cvl-cell-chk input { width: 14px; height: 14px; accent-color: #6366f1; cursor: pointer; }
  .cvl-th-size, .cvl-cell-size { text-align: right; }
  .cvl-th-acts { text-align: right; }

  .cvl-tbody { display: flex; flex-direction: column; }
  .cvl-row {
    display: grid;
    grid-template-columns: 32px minmax(0, 1fr) 86px 84px 168px;
    align-items: center;
    gap: 8px;
    padding: 7px 14px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.08);
    transition: background 0.12s ease;
  }
  .cvl-row:last-child { border-bottom: none; }
  .cvl-row:hover { background: rgba(99, 102, 241, 0.07); }
  .cvl-row.picked { background: rgba(99, 102, 241, 0.14); }

  .cvl-cell-name { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
  .cvl-cell-name strong {
    font-size: 0.8rem; font-weight: 600; color: #f8fafc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .cvl-dir {
    font-size: 0.69rem; color: #94a3b8;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .cvl-cell-fmt { display: flex; align-items: center; gap: 4px; flex-wrap: nowrap; }
  .cvl-cell-size { font-size: 0.76rem; color: #cbd5e1; white-space: nowrap; }
  .cvl-cell-acts { display: flex; align-items: center; justify-content: flex-end; gap: 5px; }

  .cvl-pager {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 9px 14px;
    background: rgba(10, 15, 28, 0.55);
    border-top: 1px solid rgba(148, 163, 184, 0.12);
    font-size: 0.75rem; color: #94a3b8;
  }
  .cvl-pg-btns { display: flex; align-items: center; gap: 6px; }
  .cvl-pg-num { color: #e2e8f0; font-weight: 600; min-width: 48px; text-align: center; }

  .xs-b { height: 28px; padding: 0 9px; font-size: 0.73rem; }
  .xxs-b { height: 24px; padding: 0 7px; font-size: 0.7rem; }
  .icon-mini {
    width: 24px; height: 24px; border-radius: 6px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.72); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-mini:hover { border-color: #818cf8; color: #fff; }
  .icon-mini.play { border-color: rgba(99, 102, 241, 0.4); color: #a5b4fc; }
  .icon-mini.play:hover { background: rgba(99, 102, 241, 0.28); color: #fff; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  .ext-tag { padding: 1px 6px; border-radius: 5px; font-size: 0.64rem; font-weight: 700; background: rgba(99, 102, 241, 0.16); color: #a5b4fc; }

  .empty-mini { text-align: center; padding: 30px 14px; color: var(--dim); display: flex; flex-direction: column; align-items: center; gap: 8px; font-size: 0.8rem; }
  .pb-err { padding: 9px 12px; border-radius: 9px; background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af; font-size: 0.78rem; }

  .dry-card {
    padding: 12px 14px; border-radius: 11px;
    background: rgba(30, 41, 59, 0.66); border: 1px solid rgba(129, 140, 248, 0.36);
    display: flex; flex-direction: column; gap: 9px;
  }
  .dry-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .dry-title-wrap { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.84rem; color: #f8fafc; }
  .dry-acts { display: flex; align-items: center; gap: 6px; }
  .dry-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 7px; }
  .dry-item {
    padding: 7px 9px; border-radius: 8px; background: rgba(15, 23, 42, 0.66);
    border: 1px solid rgba(148, 163, 184, 0.12); display: flex; flex-direction: column; gap: 2px;
  }
  .dry-item span { font-size: 0.66rem; text-transform: uppercase; letter-spacing: 0.04em; color: var(--muted); }
  .dry-item strong { font-size: 0.77rem; color: #f8fafc; overflow-wrap: anywhere; }
  .dry-warns { display: flex; flex-direction: column; gap: 4px; color: #fcd34d; font-size: 0.74rem; }
  .dry-warns > div, .dry-notes > div { display: flex; align-items: center; gap: 6px; }
  .dry-notes { display: flex; flex-direction: column; gap: 4px; color: #94a3b8; font-size: 0.74rem; }
  .dry-cmd { font-size: 0.73rem; color: var(--muted); }
  .dry-cmd summary { cursor: pointer; color: #a5b4fc; }
  .dry-cmd pre {
    margin: 5px 0 0; padding: 8px 10px; border-radius: 8px; background: rgba(6, 10, 19, 0.78);
    white-space: pre-wrap; word-break: break-all; font-size: 0.69rem; color: #cbd5e1;
  }

  .rule-prev-box {
    display: flex; flex-direction: column; gap: 7px; padding: 10px 13px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.66); border: 1px solid rgba(99, 102, 241, 0.24); font-size: 0.78rem;
  }
  .prev-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .prev-summary { color: #e2e8f0; }
  .prev-summary .muted { color: #94a3b8; }
  .prev-list { display: flex; flex-direction: column; gap: 5px; }
  .rule-prev-row { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; font-size: 0.75rem; }
  .prev-name { flex: 1; min-width: 140px; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .prev-reason { color: #94a3b8; font-size: 0.72rem; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px;
    font-size: 0.64rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }

  @media (max-width: 760px) {
    .cvl-thead { display: none; }
    .cvl-row {
      grid-template-columns: 28px minmax(0, 1fr);
      gap: 6px 8px;
    }
    .cvl-cell-fmt, .cvl-cell-size, .cvl-cell-acts { grid-column: 2; justify-content: flex-start; text-align: left; }
  }
</style>
