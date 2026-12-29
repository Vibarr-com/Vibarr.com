<script>
  import { t } from '../../lib/i18n.svelte.js';
  import {
    Activity, ArrowRight, CheckCircle2, FolderOpen, HardDrive, History, Pencil, Plus,
    RefreshCw, Search, ShieldCheck, SlidersHorizontal, Trash2, X, Zap,
  } from '@lucide/svelte';
  import LibraryFolderModal from '../LibraryFolderModal.svelte';
  import ConvertJobQueue from './ConvertJobQueue.svelte';
  import {
    BEGINNER_GOALS, fmtSize, presetCodecSupport as codecSupport,
  } from './convert.js';

  let {
    transcodes = [],
    libraryFiles = [],
    rootFolders = [],
    optimizerInfo = null,
    gpuInv = null,
    gpuLoading = false,
    totalSavedBytes = 0,
    customPresets = [],
    convRule = $bindable(),
    optPreset = $bindable(),
    rulePreview = $bindable(),
    rulePreviewing = false,
    sampleQueueing = false,
    testQueueing = false,
    friendlyPresetName,
    onReloadTranscodes,
    onCancelTranscode,
    onRedetectGPUs,
    onSelectTab,
    onPickFolderAndOpenLibrary,
    onSelectMatchingAndOpenLibrary,
    onPreviewRule,
    onQueueSample,
    onQueueSafeTest,
    onNewProfile,
    onEditProfile,
    onDeleteProfile,
  } = $props();

  let folderPickerOpen = $state(false);

  const ACTIVE_STATES = new Set(['queued', 'running', 'paused']);
  const runningJobs = $derived(transcodes.filter((tc) => tc.state === 'running'));
  const activeCount = $derived(transcodes.filter((tc) => ACTIVE_STATES.has(tc.state)).length);
  const historyCount = $derived(transcodes.filter((tc) => !ACTIVE_STATES.has(tc.state)).length);
  const issueCount = $derived(transcodes.filter((tc) => tc.state === 'failed').length);
  const runningSpeed = $derived(runningJobs.length > 0 && runningJobs[0].speed > 0 ? `${runningJobs[0].speed.toFixed(1)}× · ${Math.round(runningJobs[0].fps || 0)} fps` : '');

  const hwEngine = $derived.by(() => {
    const hw = optimizerInfo?.hardware;
    if (hw && hw.ffmpeg_available === false) return { label: 'FFmpeg Missing', ready: false, sub: 'Check container' };
    const rec = hw?.recommended_hw || '';
    const liveGPUs = (gpuInv?.gpus || []).filter((g) => g.available && g.vendor !== 'cpu');
    const backend = rec || liveGPUs[0]?.backend || '';
    const names = { nvenc: 'NVIDIA NVENC', videotoolbox: 'VideoToolbox', qsv: 'Intel Quick Sync', vaapi: 'VAAPI GPU' };
    if (names[backend]) {
      const workers = gpuInv?.total_workers || liveGPUs.length || 1;
      return { label: names[backend], ready: true, sub: `${liveGPUs.length || 1} GPU · ${workers}w` };
    }
    return { label: 'Software CPU', ready: false, sub: `${gpuInv?.total_workers || 1} worker` };
  });

  const codecDots = $derived.by(() => {
    const f = gpuInv?.formats;
    if (!f) return [];
    return [
      { id: 'H.264', mode: f.h264 || 'unavailable' },
      { id: 'HEVC', mode: f.hevc || 'unavailable' },
      { id: 'AV1', mode: f.av1 || 'unavailable' },
    ];
  });

  const av1Hardware = $derived(gpuInv?.formats?.av1 === 'hardware');
  const visibleGoals = $derived(
    BEGINNER_GOALS.filter((g) => !g.needsHardware || av1Hardware || convRule.target_preset === g.id)
  );
  const presetCodecSupport = (codec) => codecSupport(codec, gpuInv);

  function selectGoal(id) {
    convRule.target_preset = id;
    optPreset = id;
    if (id === '1080p-h264-compat') convRule.protect_hdr = true;
    rulePreview = null;
  }
</script>

<div class="cvo-root">
  <!-- 1-Row Compact Studio Telemetry Strip -->
  <section class="cvo-kpi-strip" aria-label={t('Media Convert status')}>
    <div class="cvo-kpi" class:kpi-active={activeCount > 0}>
      <span class="cvo-kpi-ic ic-indigo"><Activity size={15} /></span>
      <div class="cvo-kpi-body">
        <span class="cvo-kpi-lbl">{t('Active Queue')}</span>
        <strong class="tnum">{activeCount > 0 ? `${activeCount} ${t('Running')}` : t('Idle')}</strong>
        <span class="cvo-kpi-sub tnum">{runningSpeed || t('Ready for jobs')}</span>
      </div>
    </div>

    <div class="cvo-kpi" class:kpi-ok={hwEngine.ready}>
      <span class="cvo-kpi-ic ic-emerald"><Zap size={15} /></span>
      <div class="cvo-kpi-body">
        <div class="cvo-kpi-top">
          <span class="cvo-kpi-lbl">{t('Engine')}</span>
          <button type="button" class="cvo-mini-ic" title={t('Re-Detect GPUs')} aria-label={t('Re-Detect GPUs')} disabled={gpuLoading} onclick={onRedetectGPUs}>
            <RefreshCw size={11} class={gpuLoading ? 'spin' : ''} />
          </button>
        </div>
        <button type="button" class="cvo-link-val" onclick={() => onSelectTab?.('gpus')}>{hwEngine.label}</button>
        {#if codecDots.length > 0}
          <div class="cvo-codec-dots">
            {#each codecDots as c (c.id)}
              <span class="cvo-cdot {c.mode}" title="{c.id}: {c.mode}"><i></i>{c.id}</span>
            {/each}
          </div>
        {:else}
          <span class="cvo-kpi-sub">{hwEngine.sub}</span>
        {/if}
      </div>
    </div>

    <button type="button" class="cvo-kpi cvo-kpi-btn" onclick={() => onSelectTab?.('history')}>
      <span class="cvo-kpi-ic ic-amber"><History size={15} /></span>
      <div class="cvo-kpi-body">
        <span class="cvo-kpi-lbl">{t('History & Saved')}</span>
        <strong class="tnum saved-val">{totalSavedBytes > 0 ? fmtSize(totalSavedBytes) : `${historyCount} ${t('jobs')}`}</strong>
        <span class="cvo-kpi-sub tnum">{issueCount > 0 ? `${issueCount} ${t('issues')}` : `${historyCount} ${t('completed')}`} <ArrowRight size={11} /></span>
      </div>
    </button>

    <button type="button" class="cvo-kpi cvo-kpi-btn" onclick={() => onSelectTab?.('library')}>
      <span class="cvo-kpi-ic ic-sky"><FolderOpen size={15} /></span>
      <div class="cvo-kpi-body">
        <span class="cvo-kpi-lbl">{t('Media Library')}</span>
        <strong class="tnum">{libraryFiles.length} {t('files')}</strong>
        <span class="cvo-kpi-sub">{rootFolders.length > 0 ? `${rootFolders.length} ${t('folders')}` : t('Open Library')} <ArrowRight size={11} /></span>
      </div>
    </button>
  </section>

  <!-- Active Conversions Only (razor-compact 1-row bar when idle; full-width live list when active) -->
  <ConvertJobQueue
    mode="active"
    {transcodes}
    {historyCount}
    presetName={friendlyPresetName}
    onReload={onReloadTranscodes}
    onCancel={onCancelTranscode}
    onOpenLibrary={() => onSelectTab?.('library')}
    onOpenFlows={() => onSelectTab?.('flows')}
    onOpenHistory={() => onSelectTab?.('history')}
  />

  <!-- Full-Width Conversion Presets & Quick Start Bar (natural top-to-bottom flow) -->
  <section class="v-card cvo-presets-card" aria-label={t('Conversion Presets')}>
    <header class="cvo-pr-head">
      <div class="cvo-pr-head-l">
        <h3>{t('Conversion Presets')}</h3>
        <span class="cvo-pr-sub">{t('Pick a target format, choose safety mode, then pick files or a folder.')}</span>
      </div>
      <div class="cvo-pr-head-r">
        <div class="cvo-seg" role="radiogroup" aria-label={t('Output Safety')}>
          <button type="button" role="radio" aria-checked={!convRule.replace_original} class:active={!convRule.replace_original} onclick={() => (convRule.replace_original = false)}>
            <ShieldCheck size={12} /> {t('Safe Copy')}
          </button>
          <button type="button" role="radio" aria-checked={convRule.replace_original} class="warn" class:active={convRule.replace_original} onclick={() => (convRule.replace_original = true)}>
            {t('Replace Verified')}
          </button>
        </div>
        <button type="button" class="v-btn-ghost xs-b" onclick={() => onNewProfile?.(null)}>
          <Plus size={12} /> {t('Custom Profile')}
        </button>
        <button type="button" class="v-btn-ghost xs-b" onclick={() => (folderPickerOpen = true)}>
          <FolderOpen size={12} /> {t('Pick Folder…')}
        </button>
        <button type="button" class="v-btn-ghost xs-b" disabled={rulePreviewing} onclick={onPreviewRule}>
          <Search size={12} /> {rulePreviewing ? t('Scanning…') : t('Smart Filter')}
        </button>
        <button type="button" class="v-btn xs-b" onclick={() => onSelectTab?.('library')}>
          <FolderOpen size={12} /> {t('Pick Files')} <ArrowRight size={12} />
        </button>
      </div>
    </header>

    <div class="cvo-preset-grid" role="radiogroup" aria-label={t('Conversion preset')}>
      {#each visibleGoals as g (g.id)}
        {@const cs = presetCodecSupport(g.codec)}
        {@const unavailable = cs?.mode === 'unavailable'}
        {@const active = convRule.target_preset === g.id}
        <button
          type="button"
          role="radio"
          aria-checked={active}
          class="cvo-preset-tile"
          class:selected={active}
          disabled={unavailable}
          title={t(g.desc)}
          onclick={() => selectGoal(g.id)}
        >
          <div class="cvo-tile-top">
            <span class="cvo-pr-ic"><g.icon size={15} /></span>
            {#if cs}<span class="st-pill {cs.cls}">{t(cs.text)}</span>{/if}
          </div>
          <strong class="cvo-tile-title">{t(g.title)}</strong>
          <span class="cvo-tile-meta">{t(g.savings)}</span>
        </button>
      {/each}

      {#each customPresets as cp (cp.id)}
        {@const cs = presetCodecSupport(cp.video_codec)}
        {@const unavailable = cs?.mode === 'unavailable'}
        {@const active = convRule.target_preset === cp.id}
        <div class="cvo-preset-tile custom" class:selected={active} class:disabled-card={unavailable}>
          <div class="cvo-tile-top">
            <span class="cvo-pr-ic"><SlidersHorizontal size={15} /></span>
            <div class="cvo-pr-acts">
              <button type="button" class="cvo-mini-ic" title={t('Edit custom profile')} aria-label={t('Edit custom profile')} onclick={() => onEditProfile?.(cp)}>
                <Pencil size={11} />
              </button>
              <button type="button" class="cvo-mini-ic del" title={t('Delete custom profile')} aria-label={t('Delete custom profile')} onclick={() => onDeleteProfile?.(cp)}>
                <Trash2 size={11} />
              </button>
            </div>
          </div>
          <button type="button" class="cvo-tile-hit" disabled={unavailable} onclick={() => selectGoal(cp.id)}>
            <strong class="cvo-tile-title">{cp.name}</strong>
            <span class="cvo-tile-meta tnum">{cp.video_codec.toUpperCase()} · {cp.container.toUpperCase()}{cp.quality ? ` · Q${cp.quality}` : ''}</span>
          </button>
        </div>
      {/each}
    </div>
  </section>

  <!-- Inline Dismissible Smart Filter Results -->
  {#if rulePreview}
    <section class="v-card cvo-preview-card">
      <div class="cvo-prev-head">
        <div class="tnum">
          <strong>{rulePreview.matching}</strong> / {rulePreview.scanned} {t('files match your filter')}
          {#if rulePreview.folder}<code>{rulePreview.folder}</code>{/if}
        </div>
        <div class="cvo-prev-acts">
          {#if (rulePreview.matching || 0) > 0}
            <button type="button" class="v-btn xs-b" onclick={onSelectMatchingAndOpenLibrary}>
              <CheckCircle2 size={12} /> {t('Open in Library')} ({rulePreview.matching})
            </button>
          {/if}
          <button type="button" class="cvo-mini-ic" aria-label={t('Dismiss')} onclick={() => (rulePreview = null)}>
            <X size={13} />
          </button>
        </div>
      </div>
      {#if (rulePreview.items || []).length > 0}
        <div class="cvo-prev-list">
          {#each (rulePreview.items || []).slice(0, 8) as item (item.rel_path || item.name)}
            <div class="cvo-prev-row">
              <span class="st-pill {item.matches ? 'st-green' : 'st-slate'}">{item.matches ? t('Ready') : t('Skipped')}</span>
              <strong class="cvo-prev-name" title={item.rel_path || item.name}>{item.name}</strong>
              <span class="cvo-prev-why">{item.reason}</span>
              {#if item.matches && item.rel_path}
                <button type="button" class="v-btn-ghost xs-b" disabled={sampleQueueing} onclick={() => onQueueSample?.(item.rel_path, convRule.target_preset, 30)}>
                  {t('30s')}
                </button>
                <button type="button" class="v-btn-ghost xs-b" disabled={testQueueing} onclick={() => onQueueSafeTest?.(item.rel_path)}>
                  {t('Convert')}
                </button>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </section>
  {/if}
</div>

{#if folderPickerOpen}
  <LibraryFolderModal
    idPrefix="mc-overview-folder"
    title={t('Choose Folder to Convert')}
    initialPath=""
    onSelect={(dir) => {
      folderPickerOpen = false;
      onPickFolderAndOpenLibrary?.(dir);
    }}
    onClose={() => (folderPickerOpen = false)}
  />
{/if}

<style>
  .cvo-root { display: flex; flex-direction: column; gap: 12px; }

  .cvo-kpi-strip {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 10px;
  }
  .cvo-kpi {
    display: flex; align-items: center; gap: 11px;
    padding: 11px 13px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.14);
    text-align: left; color: inherit; min-width: 0;
  }
  .cvo-kpi.kpi-active { border-color: rgba(129, 140, 248, 0.42); background: linear-gradient(135deg, rgba(99, 102, 241, 0.12), rgba(15, 23, 42, 0.78)); }
  .cvo-kpi.kpi-ok { border-color: rgba(16, 185, 129, 0.28); }
  .cvo-kpi-btn { cursor: pointer; transition: border-color 0.14s ease, transform 0.14s ease; }
  .cvo-kpi-btn:hover { border-color: rgba(56, 189, 248, 0.45); transform: translateY(-1px); }

  .cvo-kpi-ic {
    width: 34px; height: 34px; border-radius: 10px; flex-shrink: 0;
    display: grid; place-items: center;
  }
  .ic-indigo { background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.3); }
  .ic-emerald { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.3); }
  .ic-amber { background: rgba(245, 158, 11, 0.15); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.3); }
  .ic-sky { background: rgba(56, 189, 248, 0.15); color: #7dd3fc; border: 1px solid rgba(56, 189, 248, 0.3); }

  .cvo-kpi-body { display: flex; flex-direction: column; gap: 2px; min-width: 0; flex: 1; }
  .cvo-kpi-top { display: flex; align-items: center; justify-content: space-between; gap: 4px; }
  .cvo-kpi-lbl { font-size: 0.66rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8; }
  .cvo-kpi-body strong { font-size: 0.94rem; font-weight: 800; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .saved-val { color: #6ee7b7 !important; }
  .cvo-kpi-sub { display: inline-flex; align-items: center; gap: 3px; font-size: 0.71rem; color: #94a3b8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .cvo-link-val {
    all: unset; cursor: pointer; font-size: 0.92rem; font-weight: 800; color: #f8fafc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .cvo-link-val:hover { color: #a5b4fc; }

  .cvo-codec-dots { display: flex; gap: 7px; flex-wrap: wrap; margin-top: 1px; }
  .cvo-cdot { display: inline-flex; align-items: center; gap: 4px; font-size: 0.67rem; font-weight: 700; color: #94a3b8; }
  .cvo-cdot i { width: 6px; height: 6px; border-radius: 50%; background: #475569; display: inline-block; }
  .cvo-cdot.hardware { color: #a7f3d0; }
  .cvo-cdot.hardware i { background: #10b981; }
  .cvo-cdot.software { color: #fde68a; }
  .cvo-cdot.software i { background: #f59e0b; }

  .cvo-presets-card { display: flex; flex-direction: column; gap: 12px; padding: 14px 16px; }
  .cvo-pr-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .cvo-pr-head-l { display: flex; flex-direction: column; gap: 2px; }
  .cvo-pr-head-l h3 { margin: 0; font-size: 0.94rem; font-weight: 700; color: #f8fafc; }
  .cvo-pr-sub { font-size: 0.75rem; color: #94a3b8; }
  .cvo-pr-head-r { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

  .cvo-seg {
    display: inline-flex; padding: 2px; border-radius: 8px;
    background: rgba(6, 10, 22, 0.78); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .cvo-seg button {
    display: inline-flex; align-items: center; gap: 4px;
    height: 24px; padding: 0 9px; border: none; border-radius: 6px;
    background: transparent; color: #94a3b8; font-size: 0.71rem; font-weight: 600; cursor: pointer;
  }
  .cvo-seg button.active { background: rgba(16, 185, 129, 0.22); color: #6ee7b7; }
  .cvo-seg button.warn.active { background: rgba(245, 158, 11, 0.22); color: #fcd34d; }

  .cvo-preset-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
    gap: 9px;
  }
  .cvo-preset-tile {
    display: flex; flex-direction: column; gap: 6px; text-align: left;
    padding: 11px 12px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.68); border: 1px solid rgba(148, 163, 184, 0.14);
    color: var(--text); cursor: pointer; transition: all 0.14s ease;
  }
  .cvo-preset-tile:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.48); background: rgba(30, 41, 59, 0.72); }
  .cvo-preset-tile.selected {
    border-color: rgba(251, 191, 36, 0.55);
    background: linear-gradient(135deg, rgba(245, 158, 11, 0.12), rgba(99, 102, 241, 0.15));
    box-shadow: inset 0 0 0 1px rgba(251, 191, 36, 0.2);
  }
  .cvo-preset-tile:disabled, .disabled-card { opacity: 0.5; cursor: not-allowed; }
  .cvo-preset-tile.custom { cursor: default; }
  .cvo-tile-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .cvo-tile-hit { all: unset; cursor: pointer; display: flex; flex-direction: column; gap: 3px; }
  .cvo-pr-ic {
    width: 28px; height: 28px; border-radius: 8px; flex-shrink: 0;
    display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.16); color: #c7d2fe;
  }
  .cvo-preset-tile.selected .cvo-pr-ic { background: rgba(245, 158, 11, 0.2); color: #fde68a; }
  .cvo-tile-title { font-size: 0.83rem; font-weight: 700; color: #f8fafc; line-height: 1.25; }
  .cvo-tile-meta { font-size: 0.72rem; color: #94a3b8; }
  .cvo-pr-acts { display: flex; gap: 4px; }

  .cvo-preview-card { display: flex; flex-direction: column; gap: 8px; padding: 12px 14px; }
  .cvo-prev-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.8rem; color: #e2e8f0; }
  .cvo-prev-acts { display: flex; align-items: center; gap: 6px; }
  .cvo-prev-list { display: flex; flex-direction: column; gap: 5px; }
  .cvo-prev-row {
    display: flex; align-items: center; gap: 8px; padding: 5px 8px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.55); font-size: 0.75rem;
  }
  .cvo-prev-name { flex: 1; min-width: 120px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; color: #f8fafc; }
  .cvo-prev-why { color: #94a3b8; font-size: 0.72rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 220px; }

  .xs-b { height: 28px; padding: 0 10px; font-size: 0.74rem; }
  .cvo-mini-ic {
    width: 22px; height: 22px; border-radius: 6px; border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(15, 23, 42, 0.72); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .cvo-mini-ic:hover { border-color: #818cf8; color: #fff; }
  .cvo-mini-ic.del:hover { border-color: #ef4444; color: #fca5a5; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px; flex-shrink: 0;
    font-size: 0.63rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }

  @media (max-width: 960px) {
    .cvo-kpi-strip { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  }
  @media (max-width: 560px) {
    .cvo-kpi-strip { grid-template-columns: 1fr; }
  }
</style>
