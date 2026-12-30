<script>
  import { onMount } from 'svelte';
  import {
    LifeBuoy, Download, RefreshCw, X, ShieldCheck, FileText,
    CheckCircle2, AlertTriangle, XCircle
  } from '@lucide/svelte';
  import { portal } from '../lib/portal.js';
  import { trapFocus } from '../lib/a11y.js';
  import { formatBytes } from '../lib/format.js';
  import { apiGet, apiFetch, apiErrorMessage } from '../lib/api/client.js';
  import { t } from '../lib/i18n.svelte.js';

  let { onClose, onNotice } = $props();

  let loading = $state(true);
  let downloading = $state(false);
  let error = $state('');
  let preview = $state(null);
  let activeTab = $state('overview');

  const tabs = [
    { id: 'overview', label: 'Overview' },
    { id: 'doctor', label: 'Doctor Checks' },
    { id: 'settings', label: 'Redacted Settings' },
    { id: 'logs', label: 'Scrubbed Logs' },
    { id: 'runtime', label: 'Runtime Stats' },
  ];

  const totalBytes = $derived.by(() => {
    if (!preview?.files?.length) return 0;
    return preview.files.reduce((sum, f) => sum + Number(f.size_bytes || 0), 0);
  });

  async function loadPreview() {
    loading = true;
    error = '';
    try {
      preview = await apiGet('/api/v1/diagnostics/support-bundle/preview');
    } catch (err) {
      error = t(apiErrorMessage(err, 'Could not build the support bundle preview.'));
    } finally {
      loading = false;
    }
  }

  function extractFilename(disposition) {
    if (!disposition) return '';
    const match = /filename="?([^";]+)"?/i.exec(disposition);
    return match ? match[1].trim() : '';
  }

  async function downloadBundle() {
    downloading = true;
    error = '';
    try {
      const res = await apiFetch('/api/v1/diagnostics/support-bundle', { method: 'POST' });
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        error = t(data?.detail || 'Could not download the support bundle.');
        return;
      }
      const blob = await res.blob();
      const filename =
        extractFilename(res.headers.get('Content-Disposition')) ||
        `vibarr_support_bundle_${new Date().toISOString().slice(0, 10)}.zip`;
      const url = URL.createObjectURL(blob);
      try {
        const a = document.createElement('a');
        a.href = url;
        a.download = filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
      } finally {
        setTimeout(() => URL.revokeObjectURL(url), 1000);
      }
      onNotice?.(t('Support bundle downloaded ({name}).').replace('{name}', filename));
    } catch {
      error = t('Network error while downloading the support bundle.');
    } finally {
      downloading = false;
    }
  }

  function statusTone(st) {
    if (st === 'error') return 'err';
    if (st === 'warn') return 'warn';
    return 'ok';
  }

  onMount(() => {
    loadPreview();
  });
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && !downloading) onClose?.(); }} />

<div
  class="sb-backdrop"
  use:portal
  role="presentation"
  onclick={(e) => { if (e.target === e.currentTarget && !downloading) onClose?.(); }}
>
  <div
    class="v-card sb-dialog"
    use:trapFocus
    role="dialog"
    aria-modal="true"
    aria-labelledby="support-bundle-title"
  >
    <div class="sb-header">
      <div class="sb-title-wrap">
        <span class="sb-icon"><LifeBuoy size={18} /></span>
        <div>
          <h3 id="support-bundle-title">{t('Diagnostic Support Bundle')}</h3>
          <p class="sb-subtitle">{t('Inspect every file on screen before downloading a secret-scrubbed .zip archive.')}</p>
        </div>
      </div>
      <div class="sb-header-actions">
        <button
          type="button"
          class="v-btn v-btn-ghost sb-refresh"
          onclick={loadPreview}
          disabled={loading || downloading}
          aria-label={t('Refresh')}
          title={t('Refresh')}
        >
          <RefreshCw size={14} />
          <span>{t('Refresh')}</span>
        </button>
        <button
          type="button"
          class="sb-close"
          aria-label={t('Close')}
          onclick={() => onClose?.()}
          disabled={downloading}
        >
          <X size={16} />
        </button>
      </div>
    </div>

    {#if error}
      <div class="sb-alert err" role="alert">
        <AlertTriangle size={15} />
        <span>{error}</span>
      </div>
    {/if}

    <div class="sb-tabs" role="tablist" aria-label={t('Support bundle sections')}>
      {#each tabs as tab (tab.id)}
        <button
          type="button"
          role="tab"
          id={`sb-tab-${tab.id}`}
          aria-selected={activeTab === tab.id}
          aria-controls={`sb-panel-${tab.id}`}
          tabindex={activeTab === tab.id ? 0 : -1}
          class="sb-tab"
          class:active={activeTab === tab.id}
          onclick={() => { activeTab = tab.id; }}
        >
          {t(tab.label)}
        </button>
      {/each}
    </div>

    <div class="sb-body" id={`sb-panel-${activeTab}`} role="tabpanel" aria-labelledby={`sb-tab-${activeTab}`}>
      {#if loading}
        <div class="sb-empty">{t('Building redacted diagnostic preview…')}</div>
      {:else if !preview}
        <div class="sb-empty">{t('Preview unavailable.')}</div>
      {:else if activeTab === 'overview'}
        <div class="sb-guarantees">
          <div class="sb-guard-head">
            <ShieldCheck size={16} />
            <strong>{t('Automatic Privacy & Secret Scrubbing')}</strong>
          </div>
          <ul>
            {#each preview.excluded_guarantees || [] as item, idx (idx)}
              <li>{t(item)}</li>
            {/each}
          </ul>
        </div>

        <div class="sb-files-head">
          <span>{t('Allowlisted files in archive')}</span>
          <span class="sb-total">{t('Uncompressed size')}: {formatBytes(totalBytes)}</span>
        </div>
        <div class="sb-file-list">
          {#each preview.files || [] as f (f.name)}
            <div class="sb-file-row">
              <span class="sb-file-ic"><FileText size={15} /></span>
              <div class="sb-file-meta">
                <code>{f.name}</code>
                <span>{t(f.description || '')}</span>
              </div>
              <span class="sb-file-size">{formatBytes(f.size_bytes || 0)}</span>
            </div>
          {/each}
        </div>
      {:else if activeTab === 'doctor'}
        <div class="sb-checks">
          {#each preview.doctor?.checks || [] as chk, idx (idx)}
            <div class={`sb-check ${statusTone(chk.status)}`}>
              <span class="sb-check-ic">
                {#if chk.status === 'error'}
                  <XCircle size={15} />
                {:else if chk.status === 'warn'}
                  <AlertTriangle size={15} />
                {:else}
                  <CheckCircle2 size={15} />
                {/if}
              </span>
              <div class="sb-check-body">
                <strong>{chk.name}</strong>
                <p>{chk.detail}</p>
              </div>
            </div>
          {:else}
            <div class="sb-empty">{t('No health checks to show.')}</div>
          {/each}
        </div>
      {:else if activeTab === 'settings'}
        <pre class="sb-pre">{JSON.stringify(preview.settings_redacted || {}, null, 2)}</pre>
      {:else if activeTab === 'logs'}
        <div class="sb-log-meta">
          {t('Showing {shown} of {total} scrubbed recent log lines')
            .replace('{shown}', String((preview.logs_sample || []).length))
            .replace('{total}', String(preview.logs_total_lines || 0))}
        </div>
        <pre class="sb-pre">{(preview.logs_sample || []).join('\n') || t('No recent log entries.')}</pre>
      {:else if activeTab === 'runtime'}
        <pre class="sb-pre">{JSON.stringify(preview.runtime_stats || {}, null, 2)}</pre>
      {/if}
    </div>

    <div class="sb-footer">
      <button type="button" class="v-btn v-btn-ghost" onclick={() => onClose?.()} disabled={downloading}>
        {t('Cancel')}
      </button>
      <button
        type="button"
        class="v-btn v-btn-primary sb-download-btn"
        onclick={downloadBundle}
        disabled={loading || downloading}
      >
        <Download size={15} />
        <span>{downloading ? t('Preparing .zip…') : t('Download Support Bundle (.zip)')}</span>
      </button>
    </div>
  </div>
</div>

<style>
  .sb-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1200;
    background: rgba(8, 10, 16, 0.76);
    backdrop-filter: blur(6px);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 1.25rem;
  }

  .sb-dialog {
    width: min(820px, 100%);
    max-height: min(86vh, 780px);
    display: flex;
    flex-direction: column;
    overflow: hidden;
    padding: 0;
  }

  .sb-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
    padding: 1.1rem 1.25rem 0.9rem;
    border-bottom: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
  }

  .sb-title-wrap {
    display: flex;
    align-items: flex-start;
    gap: 0.75rem;
  }

  .sb-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 34px;
    height: 34px;
    border-radius: 9px;
    background: rgba(56, 189, 248, 0.14);
    color: var(--accent, #38bdf8);
    flex-shrink: 0;
  }

  .sb-header h3 {
    margin: 0;
    font-size: 1.02rem;
    font-weight: 600;
  }

  .sb-subtitle {
    margin: 0.2rem 0 0;
    font-size: 0.82rem;
    color: var(--text-muted, rgba(255, 255, 255, 0.65));
  }

  .sb-header-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  .sb-refresh {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    font-size: 0.8rem;
    padding: 0.35rem 0.65rem;
  }

  .sb-close {
    background: transparent;
    border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.1));
    color: var(--text-muted, rgba(255, 255, 255, 0.72));
    border-radius: 7px;
    width: 30px;
    height: 30px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
  }

  .sb-alert.err {
    margin: 0.75rem 1.25rem 0;
    padding: 0.6rem 0.85rem;
    border-radius: 8px;
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(239, 68, 68, 0.35);
    color: #fca5a5;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.84rem;
  }

  .sb-tabs {
    display: flex;
    gap: 0.25rem;
    padding: 0.65rem 1.25rem 0;
    border-bottom: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
    overflow-x: auto;
  }

  .sb-tab {
    background: transparent;
    border: none;
    border-bottom: 2px solid transparent;
    color: var(--text-muted, rgba(255, 255, 255, 0.65));
    padding: 0.45rem 0.75rem 0.6rem;
    font-size: 0.83rem;
    font-weight: 500;
    cursor: pointer;
    white-space: nowrap;
  }

  .sb-tab.active {
    color: var(--text-primary, #fff);
    border-bottom-color: var(--accent, #38bdf8);
  }

  .sb-body {
    flex: 1;
    overflow-y: auto;
    padding: 1rem 1.25rem;
    min-height: 260px;
  }

  .sb-empty {
    padding: 2.5rem 1rem;
    text-align: center;
    color: var(--text-muted, rgba(255, 255, 255, 0.6));
    font-size: 0.88rem;
  }

  .sb-guarantees {
    padding: 0.85rem 1rem;
    border-radius: 10px;
    background: rgba(16, 185, 129, 0.09);
    border: 1px solid rgba(16, 185, 129, 0.26);
    margin-bottom: 1rem;
  }

  .sb-guard-head {
    display: flex;
    align-items: center;
    gap: 0.45rem;
    color: #6ee7b7;
    font-size: 0.86rem;
    margin-bottom: 0.45rem;
  }

  .sb-guarantees ul {
    margin: 0;
    padding-left: 1.2rem;
    font-size: 0.82rem;
    color: var(--text-secondary, rgba(255, 255, 255, 0.84));
    display: grid;
    gap: 0.25rem;
  }

  .sb-files-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    font-size: 0.8rem;
    font-weight: 600;
    color: var(--text-muted, rgba(255, 255, 255, 0.65));
    margin-bottom: 0.5rem;
  }

  .sb-file-list {
    display: grid;
    gap: 0.45rem;
  }

  .sb-file-row {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    padding: 0.65rem 0.8rem;
    border-radius: 8px;
    background: rgba(255, 255, 255, 0.03);
    border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.07));
  }

  .sb-file-ic {
    color: var(--accent, #38bdf8);
    display: inline-flex;
  }

  .sb-file-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
  }

  .sb-file-meta code {
    font-size: 0.83rem;
    font-weight: 600;
  }

  .sb-file-meta span {
    font-size: 0.78rem;
    color: var(--text-muted, rgba(255, 255, 255, 0.62));
  }

  .sb-file-size {
    font-size: 0.78rem;
    font-variant-numeric: tabular-nums;
    color: var(--text-muted, rgba(255, 255, 255, 0.7));
  }

  .sb-checks {
    display: grid;
    gap: 0.5rem;
  }

  .sb-check {
    display: flex;
    align-items: flex-start;
    gap: 0.6rem;
    padding: 0.65rem 0.8rem;
    border-radius: 8px;
    border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
    background: rgba(255, 255, 255, 0.025);
  }

  .sb-check.ok .sb-check-ic { color: #34d399; }
  .sb-check.warn .sb-check-ic { color: #fbbf24; }
  .sb-check.err .sb-check-ic { color: #f87171; }

  .sb-check-body strong {
    display: block;
    font-size: 0.84rem;
    margin-bottom: 0.15rem;
  }

  .sb-check-body p {
    margin: 0;
    font-size: 0.79rem;
    color: var(--text-muted, rgba(255, 255, 255, 0.72));
    word-break: break-word;
  }

  .sb-log-meta {
    font-size: 0.78rem;
    color: var(--text-muted, rgba(255, 255, 255, 0.65));
    margin-bottom: 0.45rem;
  }

  .sb-pre {
    margin: 0;
    padding: 0.8rem;
    border-radius: 8px;
    background: rgba(0, 0, 0, 0.36);
    border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
    font-size: 0.76rem;
    line-height: 1.45;
    overflow: auto;
    max-height: 360px;
    white-space: pre-wrap;
    word-break: break-word;
  }

  .sb-footer {
    display: flex;
    justify-content: flex-end;
    align-items: center;
    gap: 0.6rem;
    padding: 0.85rem 1.25rem;
    border-top: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
  }

  .sb-download-btn {
    display: inline-flex;
    align-items: center;
    gap: 0.45rem;
  }

  @media (max-width: 640px) {
    .sb-backdrop { padding: 0.6rem; }
    .sb-dialog { max-height: calc(100dvh - 1.2rem); }
    .sb-header { flex-wrap: wrap; padding: 0.9rem 0.9rem 0.75rem; }
    .sb-header-actions { margin-left: auto; }
    .sb-refresh { height: 40px; }
    .sb-close { width: 40px; height: 40px; }
    .sb-tabs { padding: 0.4rem 0.9rem 0; }
    .sb-tab { min-height: 40px; }
    .sb-body { padding: 0.9rem; }
    .sb-files-head { flex-wrap: wrap; gap: 0.25rem 0.75rem; }
    .sb-file-meta code { overflow-wrap: anywhere; }
    .sb-footer { flex-wrap: wrap; padding: 0.75rem 0.9rem; }
    .sb-footer button { flex: 1 1 auto; height: auto; white-space: normal; min-height: 40px; padding-top: 6px; padding-bottom: 6px; }
  }

  @media (max-height: 560px) {
    .sb-body { min-height: 96px; }
  }
</style>
