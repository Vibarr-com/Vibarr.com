<script>
  import { onDestroy, onMount } from 'svelte';
  import {
    AlertTriangle, CheckCircle2, CircleHelp, Globe, House, MinusCircle, RefreshCw, XCircle,
  } from '@lucide/svelte';
  import { t, tf, timeAgo, uiLocale } from '../lib/i18n.svelte.js';
  import { apiErrorMessage, apiGet, apiPost } from '../lib/api/client.js';
  import { router } from '../lib/stores/router.svelte.js';
  import {
    STATUS_LABELS, STATE_VIEW, checkLine, checkTitle, leadCheck, nextStep, normalizeReport,
  } from '../lib/remoteAccess.js';

  const ENDPOINT = '/api/v1/system/remote-access';
  const STATE_ICONS = { reachable: Globe, home_only: House, unreachable: XCircle, unknown: CircleHelp };
  const STATUS_ICONS = { ok: CheckCircle2, warn: AlertTriangle, fail: XCircle, skip: MinusCircle };

  let { initial = null, showProxySettings = true } = $props();

  // svelte-ignore state_referenced_locally
  let report = $state(initial ? normalizeReport(initial) : null);
  // svelte-ignore state_referenced_locally
  let loading = $state(!initial);
  let testing = $state(false);
  let error = $state('');
  let now = $state(Date.now());
  let card = $state(null);
  let alive = true;
  let clock;

  const view = $derived(STATE_VIEW[report?.state] || STATE_VIEW.unknown);
  const StateIcon = $derived(STATE_ICONS[report?.state] || CircleHelp);
  const tested = $derived(Boolean(report?.checkedAt));
  const known = $derived(tested || (report?.state || 'unknown') !== 'unknown');
  const lead = $derived(leadCheck(report));

  function ago(ms) {
    return timeAgo((now - ms) / 1000);
  }

  function fullTime(ms) {
    return new Date(ms).toLocaleString(uiLocale());
  }

  async function load() {
    loading = true;
    error = '';
    try {
      const data = await apiGet(ENDPOINT, { cache: 'no-store', timeoutMs: 20000 });
      if (alive) report = normalizeReport(data);
    } catch (err) {
      if (alive) error = apiErrorMessage(err, t('Could not load the outside connection test.'));
    } finally {
      if (alive) loading = false;
    }
  }

  async function runTest() {
    if (testing || loading) return;
    testing = true;
    error = '';
    try {
      const data = await apiPost(ENDPOINT, undefined, { timeoutMs: 90000 });
      if (!alive) return;
      report = normalizeReport(data);
      now = Date.now();
    } catch (err) {
      if (alive) error = apiErrorMessage(err, t('The test did not finish. Check that Vibarr is running, then test again.'));
    } finally {
      if (alive) testing = false;
    }
  }

  function goTo(id) {
    const el = document.getElementById(id);
    if (!el) return;
    el.scrollIntoView({ block: 'center' });
    if (el.matches('input, select, textarea, button')) el.focus({ preventScroll: true });
  }

  onMount(() => {
    clock = setInterval(() => (now = Date.now()), 30000);
    if (!initial) void load();
  });

  onDestroy(() => {
    alive = false;
    clearInterval(clock);
  });

  $effect(() => {
    if (card && !loading && router.params?.focus === 'remote-access') card.scrollIntoView({ block: 'start' });
  });
</script>

<section class="v-card ra-card" bind:this={card} aria-labelledby="remote-access-title" aria-busy={testing || loading}>
  <header class="ra-head">
    <div class="ra-head-copy">
      <h3 id="remote-access-title">{t('Remote Access')}</h3>
      <p class="ra-sub">{t('Shows whether people can open Vibarr from outside your home, and what to fix when they cannot.')}</p>
    </div>
    <button type="button" class="v-btn-ghost ra-btn" disabled={testing || loading} onclick={runTest}>
      <RefreshCw size={15} class={testing ? 'ra-spin' : ''} />
      <span>{testing ? t('Testing…') : tested ? t('Test again') : t('Test now')}</span>
    </button>
  </header>

  {#if error}
    <div class="ra-error" role="alert">
      <XCircle size={17} />
      <span>{error}</span>
      {#if !report}
        <button type="button" class="v-btn-ghost ra-btn" disabled={loading} onclick={load}>{t('Retry')}</button>
      {/if}
    </div>
  {/if}

  {#if loading && !report}
    <p class="ra-sub" role="status">{t('Loading…')}</p>
  {:else if report}
    <div class="ra-state {view.tone}" role="status">
      <span class="ra-state-icon"><StateIcon size={30} /></span>
      <div class="ra-state-copy">
        <strong>{known ? t(view.title) : t('Not tested yet')}</strong>
        <p>{known ? t(view.text) : t('Press "Test now" to check your outside connection. The test only contacts your own address.')}</p>
        {#if known && lead}
          <p class="ra-lead"><b>{t(checkTitle(lead.id))}:</b> {checkLine(lead, tf, ago)}</p>
        {/if}
        {#if report.publicUrl}
          <p class="ra-url">{tf('Address tested: {address}', { address: report.publicUrl })}</p>
        {/if}
        {#if tested}
          <p class="ra-time" title={fullTime(report.checkedAt)}>{tf('Last checked: {time}', { time: ago(report.checkedAt) })}</p>
        {/if}
      </div>
    </div>

    {#if report.checks.length}
      <ul class="ra-list" class:is-stale={testing}>
        {#each report.checks as check (check.id)}
          {@const Icon = STATUS_ICONS[check.status]}
          {@const step = nextStep(check)}
          <li class="ra-item st-{check.status}">
            <span class="ra-icon"><Icon size={18} /></span>
            <div class="ra-item-copy">
              <div class="ra-item-top">
                <strong>{t(checkTitle(check.id))}</strong>
                <span class="ra-status">{t(STATUS_LABELS[check.status])}</span>
              </div>
              <p>{checkLine(check, tf, ago)}</p>
              {#if step && (showProxySettings || step.target !== 'host-trusted-proxies')}
                <button type="button" class="v-btn-ghost ra-btn" onclick={() => goTo(step.target)}>{t(step.label)}</button>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
</section>

<style>
  .ra-card { display: flex; flex-direction: column; gap: 14px; min-width: 0; scroll-margin-top: 80px; }
  .ra-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .ra-head-copy { flex: 1 1 240px; min-width: 0; }
  .ra-head h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .ra-sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; max-width: 78ch; }
  .ra-btn { min-height: 40px; min-width: 40px; display: inline-flex; align-items: center; justify-content: center; gap: 7px; }

  .ra-state {
    display: flex; gap: 14px; align-items: flex-start; padding: 16px; border-radius: 13px;
    border: 1px solid var(--stroke); border-left-width: 5px; background: var(--canvas); color: var(--muted);
  }
  .ra-state.green { background: var(--emerald-soft); border-color: var(--emerald); color: var(--emerald-text); }
  .ra-state.amber { background: var(--gold-soft); border-color: var(--gold); color: var(--gold-text); }
  .ra-state.red { background: var(--coral-soft); border-color: var(--coral); color: var(--coral); }
  .ra-state-icon { flex-shrink: 0; line-height: 0; }
  .ra-state-copy { min-width: 0; max-width: 78ch; }
  .ra-state-copy strong { font-size: 1.2rem; line-height: 1.25; }
  .ra-state-copy p { margin: 5px 0 0; font-size: 0.88rem; line-height: 1.45; color: var(--text); overflow-wrap: anywhere; }
  .ra-state-copy .ra-url, .ra-state-copy .ra-time { font-size: 0.79rem; color: var(--text-secondary); }

  .ra-list {
    list-style: none; margin: 0; padding: 0; display: grid; gap: 8px;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr));
  }
  .ra-list.is-stale { opacity: 0.6; }
  .ra-item {
    display: flex; gap: 11px; align-items: flex-start; min-width: 0; padding: 12px 14px;
    border-radius: 11px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .ra-item.st-warn { border-color: var(--gold); }
  .ra-item.st-fail { border-color: var(--coral); }
  .ra-icon { flex-shrink: 0; margin-top: 1px; line-height: 0; color: var(--muted); }
  .st-ok .ra-icon, .st-ok .ra-status { color: var(--emerald-text); }
  .st-warn .ra-icon, .st-warn .ra-status { color: var(--gold-text); }
  .st-fail .ra-icon { color: var(--coral); }
  .ra-item-copy { flex: 1; min-width: 0; }
  .ra-item-top { display: flex; justify-content: space-between; align-items: baseline; gap: 4px 10px; flex-wrap: wrap; font-size: 0.89rem; }
  .ra-status { font-size: 0.77rem; font-weight: 700; color: var(--text-secondary); }
  .ra-item-copy p { margin: 3px 0 0; font-size: 0.83rem; line-height: 1.45; color: var(--text-secondary); overflow-wrap: anywhere; }
  .ra-item-copy .ra-btn { margin-top: 9px; }

  .ra-error {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap; padding: 11px 14px; border-radius: 10px;
    font-size: 0.85rem; background: var(--coral-soft); border: 1px solid var(--coral); color: var(--text);
  }
  .ra-error span { flex: 1 1 200px; min-width: 0; overflow-wrap: anywhere; }

  :global(.ra-spin) { animation: ra-spin 0.9s linear infinite; }
  @keyframes ra-spin { to { transform: rotate(360deg); } }
  @media (prefers-reduced-motion: reduce) { :global(.ra-spin) { animation: none; } }
  @media (max-width: 480px) {
    .ra-state { padding: 13px; gap: 11px; }
    .ra-head > .ra-btn { width: 100%; }
  }
</style>
