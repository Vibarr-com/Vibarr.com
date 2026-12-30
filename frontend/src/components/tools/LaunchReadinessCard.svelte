<script>
  import { onMount } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { apiUrl } from '../../lib/base.js';
  import { router } from '../../lib/stores/router.svelte.js';
  import {
    ShieldCheck, AlertTriangle, ShieldAlert, CheckCircle2, RefreshCw, ArrowRight,
  } from '@lucide/svelte';

  let {
    report = null,
    endpoint = '/api/v1/system/launch-readiness',
    autoLoad = true,
    loading = false,
    isOwner = true,
    onNavigate = null,
    onRefresh = null,
  } = $props();

  let fetchedReport = $state(null);
  let fetching = $state(false);
  let fetchError = $state('');
  let reqSeq = 0;

  const ACTION_FALLBACK_ROUTES = {
    open_security: 'system-security',
    open_backups: 'system-backups',
    open_roots: 'config-folders',
    open_cleanup: 'guard-storage',
    open_storage: 'guard-storage',
    open_vpn: 'media-queue?tab=settings&sub=vpn',
    open_indexers: 'config-indexers',
    open_clients: 'media-queue?tab=settings',
    open_convert: 'convert-queue',
    open_general: 'system-general',
    open_settings: 'system-general',
  };

  const activeReport = $derived(report ?? fetchedReport);
  const busy = $derived(Boolean(loading || fetching));
  const score = $derived(Math.min(100, Math.max(0, Number(activeReport?.score ?? 0))));
  const grade = $derived(activeReport?.grade || 'warn');

  const gradeMeta = $derived.by(() => {
    if (grade === 'ready') {
      return { label: 'Ready for Production', tone: 'emerald' };
    }
    if (grade === 'action_needed') {
      return { label: 'Action Needed', tone: 'coral' };
    }
    return { label: 'Review Recommendations', tone: 'gold' };
  });

  const checks = $derived(Array.isArray(activeReport?.checks) ? activeReport.checks : []);

  async function fetchReadiness() {
    if (!isOwner || !endpoint) return;
    const seq = ++reqSeq;
    fetching = true;
    fetchError = '';
    try {
      const res = await fetch(apiUrl(endpoint), { cache: 'no-store' });
      if (seq !== reqSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (seq === reqSeq) fetchedReport = d;
      } else {
        const d = await res.json().catch(() => ({}));
        if (seq === reqSeq) fetchError = d?.detail || t('Could not load launch readiness report.');
      }
    } catch {
      if (seq === reqSeq) fetchError = t('Network error loading launch readiness report.');
    } finally {
      if (seq === reqSeq) fetching = false;
    }
  }

  onMount(() => {
    if (isOwner && !report && autoLoad) {
      void fetchReadiness();
    }
  });

  async function handleRefresh() {
    if (onRefresh) {
      await onRefresh();
    } else {
      await fetchReadiness();
    }
  }

  function targetRouteFor(chk) {
    if (!chk) return '';
    if (chk.route) return String(chk.route);
    if (chk.action && ACTION_FALLBACK_ROUTES[chk.action]) return ACTION_FALLBACK_ROUTES[chk.action];
    return '';
  }

  function navigateToFix(chk) {
    const dest = targetRouteFor(chk);
    if (!dest) return;
    if (onNavigate) {
      onNavigate(dest);
    } else {
      router.navigate(dest);
    }
  }

  function statusLabel(status) {
    if (status === 'pass') return t('Pass');
    if (status === 'action_needed') return t('Action Needed');
    return t('Warning');
  }
</script>

{#if isOwner}
  <section class="v-card lr-card" class:is-ready={grade === 'ready'} class:is-warn={grade === 'warn'} class:is-action={grade === 'action_needed'}>
    <header class="lr-head">
      <div class="lr-head-main">
        <span class="lr-icon-badge {gradeMeta.tone}">
          {#if grade === 'ready'}
            <ShieldCheck size={20} />
          {:else if grade === 'action_needed'}
            <ShieldAlert size={20} />
          {:else}
            <AlertTriangle size={20} />
          {/if}
        </span>

        <div class="lr-title-block">
          <div class="lr-title-row">
            <h3 class="lr-title">{t('Production Pre-Flight Readiness')}</h3>
            {#if activeReport}
              <span class="v-pill {gradeMeta.tone}">{t(gradeMeta.label)}</span>
            {/if}
          </div>
          <p class="lr-sub">
            {#if activeReport?.headline}
              {t(activeReport.headline)}
            {:else if busy}
              {t('Evaluating authentication, backups, storage, VPN guard, pipeline, and proxy posture…')}
            {:else}
              {t('7-point verification of sign-in, 2FA, backups, disk headroom, VPN posture, media tools, and HTTPS.')}
            {/if}
          </p>
        </div>
      </div>

      <div class="lr-head-right">
        {#if activeReport}
          <div class="lr-score-pill tnum {gradeMeta.tone}" aria-label={`${t('Readiness score')}: ${score} / 100`}>
            <strong>{score}</strong><span>/ 100</span>
          </div>
        {/if}
        <button type="button" class="v-btn-ghost lr-refresh" disabled={busy} onclick={handleRefresh}>
          <RefreshCw size={13} class={busy ? 'spin' : ''} />
          <span>{busy ? t('Checking…') : t('Re-check')}</span>
        </button>
      </div>
    </header>

    {#if fetchError}
      <p class="lr-err" role="alert">{fetchError}</p>
    {/if}

    {#if activeReport}
      <div class="lr-meter-wrap">
        <div
          class="lr-meter"
          role="progressbar"
          aria-label={t('Production readiness score')}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={score}
        >
          <span class="lr-meter-fill {gradeMeta.tone}" style="width: {score}%"></span>
        </div>
        <div class="lr-counts tnum">
          <span class="cnt-pass">{activeReport.pass_count ?? 0} {t('Passed')}</span>
          <span>·</span>
          <span class="cnt-warn">{activeReport.warn_count ?? 0} {t('Warnings')}</span>
          <span>·</span>
          <span class="cnt-act">{activeReport.action_count ?? 0} {t('Action Needed')}</span>
        </div>
      </div>

      <ul class="lr-list">
        {#each checks as chk (chk.id || chk.name)}
          {@const dest = targetRouteFor(chk)}
          <li
            class="lr-item"
            class:st-pass={chk.status === 'pass'}
            class:st-warn={chk.status === 'warn'}
            class:st-act={chk.status === 'action_needed'}
          >
            <div class="lr-item-left">
              <span class="lr-st-ic">
                {#if chk.status === 'pass'}
                  <CheckCircle2 size={16} />
                {:else if chk.status === 'action_needed'}
                  <ShieldAlert size={16} />
                {:else}
                  <AlertTriangle size={16} />
                {/if}
              </span>
              <div class="lr-item-copy">
                <div class="lr-item-top">
                  <strong>{t(chk.name)}</strong>
                  {#if typeof chk.max_points === 'number' && chk.max_points > 0}
                    <span class="lr-pts tnum">{chk.points ?? 0}/{chk.max_points}</span>
                  {/if}
                </div>
                <p class="lr-summary">{t(chk.summary)}</p>
                {#if chk.recommendation && chk.status !== 'pass'}
                  <p class="lr-rec">{t(chk.recommendation)}</p>
                {/if}
              </div>
            </div>

            <div class="lr-item-right">
              {#if chk.id === 'remote_exposure'}
                <button type="button" class="v-btn-ghost lr-outside-btn" onclick={() => (onNavigate || router.navigate)('system-security?focus=remote-access')}>
                  {t('Test outside access')}
                </button>
              {/if}
              {#if chk.status !== 'pass' && dest}
                <button
                  type="button"
                  class={chk.status === 'action_needed' ? 'v-btn lr-fix-btn' : 'v-btn-ghost lr-fix-btn'}
                  onclick={() => navigateToFix(chk)}
                >
                  <span>{t(chk.action_label || 'Fix Now')}</span>
                  <ArrowRight size={12} />
                </button>
              {/if}
              <span
                class="v-pill"
                class:emerald={chk.status === 'pass'}
                class:gold={chk.status === 'warn'}
                class:coral={chk.status === 'action_needed'}
              >
                {statusLabel(chk.status)}
              </span>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

<style>
  .lr-card {
    display: flex;
    flex-direction: column;
    gap: 14px;
    margin-bottom: 14px;
    border: 1px solid var(--stroke, rgba(148, 163, 184, 0.18));
  }
  .lr-card.is-ready { border-color: rgba(16, 185, 129, 0.32); }
  .lr-card.is-warn { border-color: rgba(245, 158, 11, 0.32); }
  .lr-card.is-action { border-color: rgba(244, 63, 94, 0.38); }

  .lr-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
  }
  .lr-head-main {
    display: flex;
    align-items: center;
    gap: 12px;
    min-width: 0;
    flex: 1 1 280px;
  }
  .lr-icon-badge {
    width: 38px;
    height: 38px;
    border-radius: 11px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    background: rgba(99, 102, 241, 0.15);
    color: #c7d2fe;
    border: 1px solid rgba(129, 140, 248, 0.32);
  }
  .lr-icon-badge.emerald {
    background: rgba(16, 185, 129, 0.15);
    color: #6ee7b7;
    border-color: rgba(16, 185, 129, 0.34);
  }
  .lr-icon-badge.gold {
    background: rgba(245, 158, 11, 0.15);
    color: #fcd34d;
    border-color: rgba(245, 158, 11, 0.36);
  }
  .lr-icon-badge.coral {
    background: rgba(244, 63, 94, 0.15);
    color: #fda4af;
    border-color: rgba(244, 63, 94, 0.38);
  }

  .lr-title-block { min-width: 0; }
  .lr-title-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .lr-title {
    margin: 0;
    font-size: 1.02rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .lr-sub {
    margin: 3px 0 0;
    font-size: 0.82rem;
    color: var(--muted, #94a3b8);
    line-height: 1.4;
  }

  .lr-head-right {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .lr-score-pill {
    display: inline-flex;
    align-items: baseline;
    gap: 3px;
    padding: 5px 11px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.24);
    color: #e2e8f0;
  }
  .lr-score-pill strong { font-size: 1.05rem; font-weight: 800; }
  .lr-score-pill span { font-size: 0.74rem; color: #94a3b8; }
  .lr-score-pill.emerald { border-color: rgba(16, 185, 129, 0.4); color: #6ee7b7; }
  .lr-score-pill.gold { border-color: rgba(245, 158, 11, 0.4); color: #fcd34d; }
  .lr-score-pill.coral { border-color: rgba(244, 63, 94, 0.44); color: #fda4af; }

  .lr-refresh {
    height: 30px;
    padding: 0 11px;
    font-size: 0.76rem;
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }

  .lr-meter-wrap {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .lr-meter {
    height: 8px;
    border-radius: 999px;
    background: rgba(51, 65, 85, 0.68);
    overflow: hidden;
  }
  .lr-meter-fill {
    display: block;
    height: 100%;
    border-radius: 999px;
    transition: width 0.25s ease;
    background: linear-gradient(90deg, #6366f1, #34d399);
  }
  .lr-meter-fill.gold { background: linear-gradient(90deg, #f59e0b, #fbbf24); }
  .lr-meter-fill.coral { background: linear-gradient(90deg, #ef4444, #fb7185); }

  .lr-counts {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 0.75rem;
    color: #94a3b8;
    flex-wrap: wrap;
  }
  .cnt-pass { color: #6ee7b7; font-weight: 600; }
  .cnt-warn { color: #fcd34d; font-weight: 600; }
  .cnt-act { color: #fda4af; font-weight: 600; }

  .lr-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .lr-item {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    padding: 10px 12px;
    border-radius: 10px;
    background: var(--canvas, rgba(15, 23, 42, 0.56));
    border: 1px solid var(--stroke, rgba(148, 163, 184, 0.16));
  }
  .lr-item.st-warn { border-color: rgba(245, 158, 11, 0.32); }
  .lr-item.st-act { border-color: rgba(244, 63, 94, 0.4); background: rgba(244, 63, 94, 0.04); }

  .lr-item-left {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    min-width: 0;
    flex: 1 1 240px;
  }
  .lr-st-ic {
    margin-top: 2px;
    flex-shrink: 0;
    color: #94a3b8;
  }
  .st-pass .lr-st-ic { color: #34d399; }
  .st-warn .lr-st-ic { color: #fbbf24; }
  .st-act .lr-st-ic { color: #fb7185; }

  .lr-item-copy { min-width: 0; flex: 1; }
  .lr-item-top {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    font-size: 0.86rem;
    color: #f8fafc;
  }
  .lr-pts {
    font-size: 0.7rem;
    font-weight: 700;
    padding: 1px 6px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.14);
    color: #cbd5e1;
  }
  .lr-summary {
    margin: 2px 0 0;
    font-size: 0.8rem;
    color: #cbd5e1;
    line-height: 1.4;
  }
  .lr-rec {
    margin: 4px 0 0;
    font-size: 0.76rem;
    color: #94a3b8;
    line-height: 1.4;
  }

  .lr-item-right {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-shrink: 0;
    flex-wrap: wrap;
    justify-content: flex-end;
  }
  .lr-fix-btn {
    height: 28px;
    padding: 0 10px;
    font-size: 0.75rem;
    display: inline-flex;
    align-items: center;
    gap: 5px;
    white-space: nowrap;
  }
  .lr-outside-btn { min-height: 40px; font-size: 0.75rem; }
  .lr-err {
    margin: 0;
    font-size: 0.8rem;
    color: #fda4af;
  }
  :global(.spin) {
    animation: lr-spin 0.9s linear infinite;
  }
  @keyframes lr-spin {
    to { transform: rotate(360deg); }
  }
</style>
