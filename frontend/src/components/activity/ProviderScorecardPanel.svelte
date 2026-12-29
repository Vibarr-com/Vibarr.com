<script>
  import { onMount } from 'svelte';
  import { t, fmtNum, uiLocale } from '../../lib/i18n.svelte.js';
  import { Server, RefreshCw, ShieldCheck, AlertTriangle, CheckCircle2 } from '@lucide/svelte';

  let providers = $state([]);
  let loading = $state(true);
  let error = $state('');

  async function loadStats() {
    loading = true;
    error = '';
    try {
      const res = await fetch('/api/v1/downloads/providers/stats');
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        error = t(d.detail || 'Could not load provider statistics.');
        return;
      }
      const data = await res.json().catch(() => ({}));
      providers = Array.isArray(data.providers) ? data.providers : [];
    } catch {
      error = t('Network error loading provider statistics.');
    } finally {
      loading = false;
    }
  }

  onMount(loadStats);

  function fmtBytes(b) {
    const n = Number(b) || 0;
    if (n >= 1024 * 1024 * 1024) return `${fmtNum((n / (1024 * 1024 * 1024)), 2)} GB`;
    if (n >= 1024 * 1024) return `${fmtNum((n / (1024 * 1024)), 1)} MB`;
    if (n >= 1024) return `${fmtNum((n / 1024), 0)} KB`;
    return `${n} B`;
  }

  function fmtSpeed(bps) {
    const n = Number(bps) || 0;
    if (n <= 0) return '—';
    if (n >= 1024 * 1024) return `${fmtNum((n / (1024 * 1024)), 1)} MB/s`;
    return `${Math.round(n / 1024)} KB/s`;
  }

  function hitRate(p) {
    const ok = Number(p.articles_ok) || 0;
    const miss = Number(p.articles_missing) || 0;
    const tot = ok + miss;
    if (tot === 0) return null;
    return Math.round((ok / tot) * 1000) / 10;
  }
</script>

<section class="ps-wrap" aria-label={t('Usenet Provider Scorecard')}>
  <div class="ps-head">
    <div>
      <h3><Server size={15} /> {t('Usenet Provider Scorecard')}</h3>
      <p>{t('Live session statistics per configured Usenet server — completion rate, throughput, missing articles (430), and connection health.')}</p>
    </div>
    <button type="button" class="v-btn-ghost sm-b" disabled={loading} onclick={loadStats}>
      <RefreshCw size={13} /> {loading ? t('Refreshing…') : t('Refresh')}
    </button>
  </div>

  {#if error}
    <div class="ps-err" role="alert">{error}</div>
  {:else if loading && providers.length === 0}
    <p class="ps-muted">{t('Loading provider statistics…')}</p>
  {:else if providers.length === 0}
    <div class="ps-empty">
      <p>{t('No built-in Usenet providers configured yet.')}</p>
      <span>{t('Add a Usenet provider in Settings to track completion rate, speed, and missing-article stats here.')}</span>
    </div>
  {:else}
    <div class="ps-grid">
      {#each providers as p (p.client_id)}
        {@const rate = hitRate(p)}
        {@const errs = (p.auth_errors || 0) + (p.connection_errors || 0)}
        <article class="ps-card" class:disabled={!p.enabled}>
          <header class="ps-card-top">
            <div class="ps-title">
              <strong>{p.name || p.host}</strong>
              <code>{p.host}:{p.port}</code>
            </div>
            <div class="ps-pills">
              <span class="ps-pill" class:backup={p.backup}>{p.backup ? t('Backup') : t('Primary')}</span>
              {#if p.tls}<span class="ps-pill tls"><ShieldCheck size={11} /> TLS</span>{/if}
              {#if !p.enabled}<span class="ps-pill off">{t('Paused')}</span>{/if}
            </div>
          </header>

          <div class="ps-metrics tnum">
            <div class="ps-m">
              <span>{t('Downloaded')}</span>
              <strong>{fmtBytes(p.bytes_downloaded)}</strong>
            </div>
            <div class="ps-m">
              <span>{t('Avg Speed / Conn')}</span>
              <strong>{fmtSpeed(p.avg_bytes_per_sec)}</strong>
            </div>
            <div class="ps-m">
              <span>{t('Articles OK')}</span>
              <strong>{(p.articles_ok || 0).toLocaleString(uiLocale())}</strong>
            </div>
            <div class="ps-m">
              <span>{t('Missing (430)')}</span>
              <strong class:warn={(p.articles_missing || 0) > 0}>{(p.articles_missing || 0).toLocaleString(uiLocale())}</strong>
            </div>
          </div>

          <div class="ps-bar-row">
            <span class="ps-bar-lbl">
              {#if rate === null}
                {t('No articles fetched yet this session')}
              {:else}
                {t('Completion Rate')}: <strong class="tnum">{rate}%</strong>
              {/if}
            </span>
            {#if errs > 0}
              <span class="ps-err-chip tnum"><AlertTriangle size={11} /> {errs} {t('Errors')} ({p.auth_errors || 0} {t('Auth')} / {p.connection_errors || 0} {t('Conn')})</span>
            {:else if rate !== null}
              <span class="ps-ok-chip"><CheckCircle2 size={11} /> {t('Healthy')}</span>
            {/if}
          </div>
          {#if rate !== null}
            <div class="ps-bar"><span class:warn={rate < 90} style="width: {Math.min(100, Math.max(0, rate))}%"></span></div>
          {/if}
        </article>
      {/each}
    </div>
  {/if}
</section>

<style>
  .ps-wrap { display: flex; flex-direction: column; gap: 14px; }
  .ps-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }
  .ps-head h3 {
    margin: 0;
    display: inline-flex;
    align-items: center;
    gap: 7px;
    font-size: 0.98rem;
    color: #f8fafc;
  }
  .ps-head p { margin: 4px 0 0; font-size: 0.8rem; color: #94a3b8; }
  .ps-err {
    padding: 10px 12px;
    border-radius: 10px;
    background: rgba(244, 63, 94, 0.14);
    border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af;
    font-size: 0.82rem;
  }
  .ps-muted { margin: 0; color: #94a3b8; font-size: 0.84rem; }
  .ps-empty {
    padding: 18px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px dashed rgba(148, 163, 184, 0.24);
  }
  .ps-empty p { margin: 0; font-weight: 600; color: #e2e8f0; font-size: 0.86rem; }
  .ps-empty span { display: block; margin-top: 4px; color: #94a3b8; font-size: 0.78rem; }

  .ps-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(320px, 100%), 1fr));
    gap: 12px;
  }
  .ps-card {
    padding: 14px 15px;
    border-radius: 13px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(129, 140, 248, 0.22);
    display: flex;
    flex-direction: column;
    gap: 11px;
  }
  .ps-card.disabled { opacity: 0.68; }
  .ps-card-top {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 10px;
  }
  .ps-title { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .ps-title strong { font-size: 0.9rem; color: #f8fafc; }
  .ps-title code { font-size: 0.72rem; color: #94a3b8; }
  .ps-pills { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
  .ps-pill {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 7px;
    border-radius: 999px;
    font-size: 0.68rem;
    font-weight: 700;
    background: rgba(99, 102, 241, 0.2);
    color: #c7d2fe;
  }
  .ps-pill.backup { background: rgba(245, 158, 11, 0.18); color: #fde68a; }
  .ps-pill.tls { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; }
  .ps-pill.off { background: rgba(148, 163, 184, 0.18); color: #cbd5e1; }

  .ps-metrics {
    display: grid;
    grid-template-columns: repeat(2, 1fr);
    gap: 8px;
  }
  .ps-m {
    padding: 8px 10px;
    border-radius: 9px;
    background: rgba(8, 13, 26, 0.62);
    border: 1px solid rgba(148, 163, 184, 0.12);
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .ps-m span { font-size: 0.68rem; color: #94a3b8; text-transform: uppercase; letter-spacing: 0.04em; }
  .ps-m strong { font-size: 0.88rem; color: #f1f5f9; }
  .ps-m strong.warn { color: #fbbf24; }

  .ps-bar-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    font-size: 0.75rem;
    color: #94a3b8;
    flex-wrap: wrap;
  }
  .ps-bar-lbl strong { color: #e2e8f0; }
  .ps-ok-chip { display: inline-flex; align-items: center; gap: 4px; color: #34d399; font-weight: 600; }
  .ps-err-chip { display: inline-flex; align-items: center; gap: 4px; color: #fda4af; font-weight: 600; }
  .ps-bar {
    height: 5px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.18);
    overflow: hidden;
  }
  .ps-bar span {
    display: block;
    height: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, #10b981, #38bdf8);
  }
  .ps-bar span.warn { background: linear-gradient(90deg, #f59e0b, #ef4444); }
</style>
