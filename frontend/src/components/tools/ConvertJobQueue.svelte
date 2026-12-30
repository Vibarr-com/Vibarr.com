<script>
  import { t } from '../../lib/i18n.svelte.js';
  import {
    RefreshCw, Info, CheckCircle2, Zap, AlertTriangle, Square, Clock,
    FolderOpen, GitBranch, History, ScanSearch, ChevronLeft, ChevronRight,
  } from '@lucide/svelte';
  import { baseName, fmtSize, fmtETA } from './convert.js';

  let {
    mode = 'active', // 'active' | 'history'
    transcodes = [],
    historyCount = 0,
    presetName,
    onReload,
    onCancel,
    onOpenLibrary = null,
    onOpenFlows = null,
    onOpenHistory = null,
    onInspectFile = null,
  } = $props();

  const ACTIVE_STATES = new Set(['queued', 'running', 'paused']);

  let historyFilter = $state('all'); // 'all' | 'completed' | 'issues' | 'kept'
  let page = $state(1);
  const PAGE_SIZE = 15;

  const activeJobs = $derived(transcodes.filter((tc) => ACTIVE_STATES.has(tc.state)));
  const historyJobs = $derived(transcodes.filter((tc) => !ACTIVE_STATES.has(tc.state)));

  const historyCounts = $derived.by(() => {
    let completed = 0, issues = 0, kept = 0;
    for (const tc of historyJobs) {
      if (tc.state === 'completed' && tc.outcome === 'original_kept') kept++;
      else if (tc.state === 'completed') completed++;
      else if (tc.state === 'failed' || tc.state === 'cancelled') issues++;
    }
    return { all: historyJobs.length, completed, issues, kept };
  });

  const visibleHistory = $derived.by(() => {
    if (historyFilter === 'completed') return historyJobs.filter((tc) => tc.state === 'completed' && tc.outcome !== 'original_kept');
    if (historyFilter === 'kept') return historyJobs.filter((tc) => tc.state === 'completed' && tc.outcome === 'original_kept');
    if (historyFilter === 'issues') return historyJobs.filter((tc) => tc.state === 'failed' || tc.state === 'cancelled');
    return historyJobs;
  });

  const totalPages = $derived(Math.max(1, Math.ceil(visibleHistory.length / PAGE_SIZE)));
  $effect(() => {
    if (page > totalPages) page = totalPages;
  });
  const pagedHistory = $derived(visibleHistory.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE));

  function jobState(state, outcome) {
    if (state === 'completed' && outcome === 'original_kept') return { cls: 'st-slate', label: 'Original kept', look: 'kept' };
    switch (state) {
      case 'completed': return { cls: 'st-green', label: 'Done' };
      case 'running': return { cls: 'st-indigo', label: 'Converting' };
      case 'paused': return { cls: 'st-amber', label: 'Paused' };
      case 'failed': return { cls: 'st-red', label: 'Failed' };
      case 'cancelled': return { cls: 'st-slate', label: 'Cancelled' };
      default: return { cls: 'st-slate', label: 'Waiting' };
    }
  }
</script>

{#if mode === 'active'}
  {#if activeJobs.length === 0}
    <!-- Razor-Compact Single-Row Idle Bar (zero wasted vertical space) -->
    <section class="v-card q-idle-strip" aria-label={t('Active Conversions')}>
      <div class="q-idle-left">
        <span class="q-idle-dot" aria-hidden="true"></span>
        <strong>{t('No active conversions')}</strong>
        <span class="q-idle-sub">{t('Queue shows only running, waiting, or paused jobs. Finished jobs & notes live in History.')}</span>
      </div>
      <div class="q-idle-acts">
        {#if historyCount > 0 && onOpenHistory}
          <button type="button" class="v-btn-ghost xs-b" onclick={onOpenHistory}>
            <History size={12} /> {t('History')} ({historyCount})
          </button>
        {/if}
        {#if onOpenLibrary}
          <button type="button" class="v-btn xs-b" onclick={onOpenLibrary}>
            <FolderOpen size={12} /> {t('Browse Library')}
          </button>
        {/if}
        {#if onOpenFlows}
          <button type="button" class="v-btn-ghost xs-b" onclick={onOpenFlows}>
            <GitBranch size={12} /> {t('Flows')}
          </button>
        {/if}
      </div>
    </section>
  {:else}
    <section class="v-card q-shell" aria-label={t('Active Conversions')}>
      <header class="q-head">
        <div class="q-head-l">
          <h3 class="q-title">{t('Active Queue')}</h3>
          <span class="st-pill st-indigo tnum">{activeJobs.length} {t('Active')}</span>
        </div>
        <div class="q-head-r">
          {#if historyCount > 0 && onOpenHistory}
            <button type="button" class="v-btn-ghost xs-b" onclick={onOpenHistory}>
              <History size={12} /> {t('History')} ({historyCount})
            </button>
          {/if}
          <button type="button" class="v-btn-ghost xs-b" onclick={onReload} aria-label={t('Refresh')} title={t('Refresh')}>
            <RefreshCw size={12} /> {t('Refresh')}
          </button>
        </div>
      </header>

      <div class="job-list">
        {#each activeJobs as tc (tc.id)}
          {@const js = jobState(tc.state, tc.outcome)}
          {@const look = js.look || tc.state}
          <article class="job-row {look}">
            <div class="job-top">
              <span class="job-ic {look}">
                {#if tc.state === 'running'}<Zap size={14} />{:else}<Clock size={14} />{/if}
              </span>
              <div class="job-title">
                <strong title={tc.rel_path}>{baseName(tc.rel_path)}</strong>
                <span class="job-sub">{presetName(tc.preset_id)}{#if tc.sample_duration_s > 0} · {Math.round(tc.sample_duration_s)}s {t('Sample')}{/if}</span>
              </div>
              <div class="job-prog-inline">
                <div class="tc-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(Math.min(100, Math.max(0, tc.progress_pct || 0)))}>
                  <div class="tc-fill {look}" style="width: {Math.min(100, Math.max(2, tc.progress_pct || 0))}%"></div>
                </div>
                <span class="job-pct tnum">{Math.min(100, Math.max(0, tc.progress_pct || 0)).toFixed(0)}%</span>
              </div>
              <div class="job-meta-inline tnum">
                {#if tc.state === 'running' && tc.fps > 0}
                  <span>{tc.fps.toFixed(0)} fps</span>
                  {#if tc.speed > 0}<span>{tc.speed.toFixed(1)}×</span>{/if}
                  {#if tc.eta_s > 0}<span>{fmtETA(tc.eta_s)}</span>{/if}
                {:else if tc.size_before_bytes > 0}
                  <span>{fmtSize(tc.size_before_bytes)}</span>
                {/if}
                {#if tc.encoder_used}<span class="enc">{tc.encoder_used}</span>{/if}
              </div>
              <div class="job-badges">
                <span class="st-pill {js.cls}">{t(js.label)}</span>
                <button type="button" class="v-btn-ghost xs-b" onclick={() => onCancel(tc.id)} title={t('Cancel')}>
                  <Square size={10} /> {t('Cancel')}
                </button>
              </div>
            </div>
          </article>
        {/each}
      </div>
    </section>
  {/if}
{:else}
  <!-- Dedicated Conversion History, Outcomes & File Notes / Issues -->
  <section class="v-card q-shell" aria-label={t('Conversion History')}>
    <header class="q-head">
      <div class="q-head-l">
        <h3 class="q-title">{t('Conversion History & Notes')}</h3>
        <div class="q-filters" role="tablist" aria-label={t('History filter')}>
          <button type="button" role="tab" aria-selected={historyFilter === 'all'} class="q-fbtn" class:active={historyFilter === 'all'} onclick={() => { historyFilter = 'all'; page = 1; }}>
            {t('All')} <span class="tnum">{historyCounts.all}</span>
          </button>
          <button type="button" role="tab" aria-selected={historyFilter === 'completed'} class="q-fbtn" class:active={historyFilter === 'completed'} onclick={() => { historyFilter = 'completed'; page = 1; }}>
            {t('Completed')} <span class="tnum">{historyCounts.completed}</span>
          </button>
          <button type="button" role="tab" aria-selected={historyFilter === 'issues'} class="q-fbtn" class:active={historyFilter === 'issues'} class:warn-tab={historyCounts.issues > 0} onclick={() => { historyFilter = 'issues'; page = 1; }}>
            {t('Issues')} <span class="tnum">{historyCounts.issues}</span>
          </button>
          <button type="button" role="tab" aria-selected={historyFilter === 'kept'} class="q-fbtn" class:active={historyFilter === 'kept'} onclick={() => { historyFilter = 'kept'; page = 1; }}>
            {t('Original Kept')} <span class="tnum">{historyCounts.kept}</span>
          </button>
        </div>
      </div>
      <button type="button" class="v-btn-ghost xs-b" onclick={onReload} aria-label={t('Refresh')} title={t('Refresh')}>
        <RefreshCw size={12} /> {t('Refresh')}
      </button>
    </header>

    {#if visibleHistory.length === 0}
      <div class="hist-empty">
        <History size={22} />
        <strong>{historyJobs.length === 0 ? t('No conversion history yet') : t('No matching history entries')}</strong>
        <p>{t('Completed conversions, space savings, original-kept notes, and any FFmpeg error logs will be recorded here.')}</p>
      </div>
    {:else}
      <div class="job-list">
        {#each pagedHistory as tc (tc.id)}
          {@const js = jobState(tc.state, tc.outcome)}
          {@const look = js.look || tc.state}
          <article class="job-row {look}">
            <div class="job-top">
              <span class="job-ic {look}">
                {#if look === 'kept'}<Info size={14} />{:else if tc.state === 'completed'}<CheckCircle2 size={14} />{:else if tc.state === 'failed'}<AlertTriangle size={14} />{:else}<Square size={12} />{/if}
              </span>
              <div class="job-title">
                <strong title={tc.rel_path}>{baseName(tc.rel_path)}</strong>
                <span class="job-sub">{presetName(tc.preset_id)}{#if tc.sample_duration_s > 0} · {Math.round(tc.sample_duration_s)}s {t('Sample')}{/if}</span>
              </div>
              <div class="job-meta-inline tnum">
                {#if tc.size_after_bytes > 0 && look !== 'kept'}
                  <span class="saved">{fmtSize(tc.size_before_bytes)} → {fmtSize(tc.size_after_bytes)} ({Math.round(((tc.size_after_bytes - tc.size_before_bytes) / Math.max(1, tc.size_before_bytes)) * 100)}%)</span>
                {:else if tc.size_before_bytes > 0}
                  <span>{fmtSize(tc.size_before_bytes)}</span>
                {/if}
                {#if tc.encoder_used}<span class="enc">{tc.encoder_used}</span>{/if}
              </div>
              <div class="job-badges">
                {#if tc.sample_duration_s > 0}
                  <span class="st-pill st-amber">{Math.round(tc.sample_duration_s)}s</span>
                {/if}
                <span class="st-pill {js.cls}">{t(js.label)}</span>
                {#if onInspectFile && tc.rel_path}
                  <button type="button" class="v-btn-ghost xs-b" title={t('Inspect streams')} onclick={() => onInspectFile(tc.rel_path)}>
                    <ScanSearch size={12} /> {t('Inspect')}
                  </button>
                {/if}
              </div>
            </div>

            {#if tc.error}
              <div class="hist-note" class:is-err={tc.state === 'failed'}>
                <div class="hist-note-head">
                  {#if tc.state === 'failed'}<AlertTriangle size={13} />{:else}<Info size={13} />{/if}
                  <strong>{look === 'kept' ? t('Note — Original Kept') : t('Issue / Error Note')}</strong>
                </div>
                <pre>{tc.error}</pre>
              </div>
            {/if}
          </article>
        {/each}
      </div>

      {#if totalPages > 1}
        <footer class="q-pager tnum">
          <span>{(page - 1) * PAGE_SIZE + 1}–{Math.min(visibleHistory.length, page * PAGE_SIZE)} / {visibleHistory.length}</span>
          <div class="q-pager-btns">
            <button type="button" class="v-btn-ghost xs-b" disabled={page <= 1} onclick={() => (page = Math.max(1, page - 1))} aria-label={t('Previous')}>
              <ChevronLeft size={13} />
            </button>
            <span class="q-pg-num">{page} / {totalPages}</span>
            <button type="button" class="v-btn-ghost xs-b" disabled={page >= totalPages} onclick={() => (page = Math.min(totalPages, page + 1))} aria-label={t('Next')}>
              <ChevronRight size={13} />
            </button>
          </div>
        </footer>
      {/if}
    {/if}
  </section>
{/if}

<style>
  .q-idle-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 12px 16px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .q-idle-left { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
  .q-idle-dot {
    width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0;
    background: #10b981; box-shadow: 0 0 8px rgba(16, 185, 129, 0.55);
  }
  .q-idle-left strong { font-size: 0.86rem; color: #f8fafc; white-space: nowrap; }
  .q-idle-sub { font-size: 0.76rem; color: #94a3b8; }
  .q-idle-acts { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

  .q-shell { display: flex; flex-direction: column; gap: 11px; padding: 14px 16px; }
  .q-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .q-head-l, .q-head-r { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; }
  .q-title { margin: 0; font-size: 0.94rem; font-weight: 700; color: #f8fafc; }

  .q-filters {
    display: inline-flex; padding: 2px; border-radius: 8px;
    background: rgba(6, 10, 22, 0.72); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .q-fbtn {
    display: inline-flex; align-items: center; gap: 5px; height: 25px; padding: 0 9px;
    border: none; border-radius: 6px; background: transparent; color: #94a3b8;
    font-size: 0.73rem; font-weight: 600; cursor: pointer;
  }
  .q-fbtn:hover { color: #e2e8f0; }
  .q-fbtn.active { background: rgba(99, 102, 241, 0.25); color: #f8fafc; }
  .q-fbtn.warn-tab { color: #fda4af; }
  .q-fbtn span { opacity: 0.8; font-size: 0.69rem; }

  .xs-b { height: 28px; padding: 0 10px; font-size: 0.74rem; }

  .job-list { display: flex; flex-direction: column; gap: 8px; }
  .job-row {
    padding: 10px 13px; border-radius: 10px; display: flex; flex-direction: column; gap: 8px;
    background: rgba(15, 23, 42, 0.68); border: 1px solid rgba(148, 163, 184, 0.13);
  }
  .job-row.running { border-color: rgba(129, 140, 248, 0.42); background: rgba(30, 41, 59, 0.54); }
  .job-row.completed { border-color: rgba(16, 185, 129, 0.22); }
  .job-row.failed { border-color: rgba(244, 63, 94, 0.34); }

  .job-top { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
  .job-ic {
    display: grid; place-items: center; width: 28px; height: 28px; border-radius: 8px; flex-shrink: 0;
    background: rgba(100, 116, 139, 0.18); color: #cbd5e1;
  }
  .job-ic.running { background: rgba(99, 102, 241, 0.22); color: #c7d2fe; }
  .job-ic.completed { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .job-ic.failed { background: rgba(244, 63, 94, 0.16); color: #fca5a5; }
  .job-ic.kept { background: rgba(148, 163, 184, 0.16); color: #cbd5e1; }
  .job-title { display: flex; flex-direction: column; gap: 1px; flex: 1 1 220px; min-width: 0; }
  .job-title strong { font-size: 0.84rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .job-sub { font-size: 0.72rem; color: #94a3b8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }

  .job-prog-inline { display: flex; align-items: center; gap: 8px; flex: 0 1 200px; min-width: 130px; }
  .tc-bar { flex: 1; height: 6px; border-radius: 999px; background: rgba(30, 41, 59, 0.92); overflow: hidden; }
  .tc-fill { height: 100%; background: linear-gradient(90deg, #6366f1, #38bdf8); transition: width 0.3s; }
  .tc-fill.paused { background: #f59e0b; }
  .job-pct { font-size: 0.74rem; font-weight: 700; color: #e2e8f0; min-width: 34px; text-align: right; }

  .job-meta-inline { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.74rem; color: #94a3b8; }
  .job-meta-inline .saved { color: #6ee7b7; font-weight: 600; }
  .job-meta-inline .enc {
    padding: 2px 6px; border-radius: 5px;
    background: rgba(99, 102, 241, 0.14); color: #a5b4fc;
    font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.69rem;
  }
  .job-badges { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  .hist-note {
    padding: 8px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.8); border: 1px solid rgba(148, 163, 184, 0.2);
    color: #cbd5e1; font-size: 0.74rem;
  }
  .hist-note.is-err {
    background: rgba(244, 63, 94, 0.08); border-color: rgba(244, 63, 94, 0.32); color: #fda4af;
  }
  .hist-note-head { display: flex; align-items: center; gap: 6px; margin-bottom: 4px; font-size: 0.72rem; }
  .hist-note pre { margin: 0; white-space: pre-wrap; word-break: break-word; font-size: 0.71rem; line-height: 1.45; }

  .hist-empty {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 7px;
    padding: 36px 16px; border-radius: 10px; color: #94a3b8;
    background: rgba(15, 23, 42, 0.44); border: 1px dashed rgba(148, 163, 184, 0.18);
  }
  .hist-empty strong { font-size: 0.9rem; color: #f8fafc; }
  .hist-empty p { margin: 0; max-width: 440px; font-size: 0.78rem; line-height: 1.45; }

  .q-pager {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding-top: 8px; border-top: 1px solid rgba(148, 163, 184, 0.12);
    font-size: 0.74rem; color: #94a3b8;
  }
  .q-pager-btns { display: flex; align-items: center; gap: 6px; }
  .q-pg-num { font-size: 0.73rem; color: #cbd5e1; min-width: 44px; text-align: center; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px;
    font-size: 0.64rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }
</style>
