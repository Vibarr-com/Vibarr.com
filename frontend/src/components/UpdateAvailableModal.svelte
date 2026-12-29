<script>
  import { onDestroy } from 'svelte';
  import {
    ArrowUpCircle,
    ShieldAlert,
    CheckCircle2,
    RefreshCw,
    Copy,
    Check,
    ExternalLink,
    Terminal,
    X,
  } from '@lucide/svelte';
  import { t, tf, uiLocale } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';
  import { apiGet, apiPost, ApiError, apiErrorMessage } from '../lib/api/client.js';
  import { copyText } from './settings/clipboard.js';

  let {
    open = false,
    status = null,
    onClose,
    onStatusChange,
    onNotice,
  } = $props();

  let localStatus = $state(null);
  let loading = $state(false);
  let checking = $state(false);
  let checkMessage = $state('');
  let checkError = $state('');
  let copiedCmd = $state(false);
  let copyTimer;

  const effective = $derived(localStatus || status || null);
  const currentVer = $derived(effective?.current_version || '—');
  const latestVer = $derived(effective?.latest_version || effective?.current_version || '—');
  const updateAvailable = $derived(Boolean(effective?.update_available));
  const securityUrgent = $derived(Boolean(effective?.security_urgent));
  const installMethod = $derived(String(effective?.install_method || 'binary'));
  const upgradeCommand = $derived(String(effective?.upgrade_command || '').trim());
  const upgradeInstructions = $derived(String(effective?.upgrade_instructions || '').trim());
  const summaryText = $derived(String(effective?.summary || '').trim());
  const releaseNotesUrl = $derived(safeHttpsUrl(effective?.release_notes_url) || 'https://github.com/Vibarr-com/Vibarr.com/releases/latest');
  const releaseDownloadUrl = $derived(safeHttpsUrl(effective?.release_url) || 'https://vibarr.com/download/');

  function safeHttpsUrl(val) {
    if (typeof val !== 'string') return '';
    const trimmed = val.trim();
    if (!trimmed.startsWith('https://')) return '';
    try {
      const u = new URL(trimmed);
      if (u.protocol !== 'https:' || u.username || u.password || u.port) return '';
      const host = u.hostname.toLowerCase();
      const projectSite = host === 'vibarr.com' || host === 'www.vibarr.com';
      const projectReleases = host === 'github.com' && u.pathname.toLowerCase().startsWith('/vibarr-com/');
      return projectSite || projectReleases ? u.toString() : '';
    } catch {
      return '';
    }
  }

  function checkedWhen(stamp) {
    const at = new Date(stamp || '');
    if (Number.isNaN(at.getTime())) return '';
    return new Intl.DateTimeFormat(uiLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(at);
  }

  function installMethodLabel(kind) {
    switch (kind) {
      case 'docker':
        return t('Docker Container');
      case 'macos':
        return t('macOS');
      case 'windows':
        return t('Windows');
      case 'deb':
        return t('Debian / Ubuntu Package');
      case 'rpm':
        return t('RPM Package');
      case 'systemd':
        return t('Linux systemd Service');
      default:
        return t('Standalone Binary');
    }
  }

  $effect(() => {
    if (status) {
      localStatus = status;
    }
  });

  $effect(() => {
    if (!open) return;
    checkMessage = '';
    checkError = '';
    if (localStatus || status) return;
    let cancelled = false;
    loading = true;
    apiGet('/api/v1/system/update-status')
      .then((data) => {
        if (cancelled || !data) return;
        localStatus = data;
        onStatusChange?.(data);
      })
      .catch((err) => {
        if (cancelled) return;
        checkError = apiErrorMessage(err, t('Could not load update status.'));
      })
      .finally(() => {
        if (!cancelled) loading = false;
      });
    return () => {
      cancelled = true;
    };
  });

  async function runCheckNow() {
    if (checking) return;
    checking = true;
    checkError = '';
    checkMessage = '';
    try {
      const fresh = await apiPost('/api/v1/system/update-check', {});
      if (fresh) {
        localStatus = fresh;
        onStatusChange?.(fresh);
        checkMessage = fresh.update_available
          ? tf('Version {ver} is available.', { ver: fresh.latest_version })
          : t('You are running the latest version of Vibarr.');
      }
    } catch (err) {
      if (err instanceof ApiError && err.body?.status) {
        localStatus = err.body.status;
        onStatusChange?.(err.body.status);
      }
      checkError = apiErrorMessage(err, t('Could not check for updates right now.'));
    } finally {
      checking = false;
    }
  }

  async function handleCopyCommand() {
    if (!upgradeCommand) return;
    const ok = await copyText(upgradeCommand, onNotice);
    if (ok) {
      copiedCmd = true;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedCmd = false;
      }, 2000);
      onNotice?.(t('Upgrade command copied to clipboard.'));
    }
  }

  function close() {
    onClose?.();
  }

  onDestroy(() => {
    clearTimeout(copyTimer);
  });
</script>

<svelte:window onkeydown={(e) => { if (open && e.key === 'Escape') close(); }} />

{#if open}
  <div
    class="up-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) close(); }}
  >
    <div
      class="v-card up-modal"
      class:urgent={securityUrgent}
      role="dialog"
      aria-modal="true"
      aria-labelledby="vibarr-update-modal-title"
    >
      <header class="up-head">
        <div class="up-head-left">
          <span class="v-kicker">{t('SOFTWARE UPDATE')}</span>
          {#if securityUrgent}
            <span class="up-sec-badge">
              <ShieldAlert size={13} />
              {t('Security Update Recommended')}
            </span>
          {/if}
        </div>
        <button type="button" class="up-close" aria-label={t('Close')} onclick={close}>
          <X size={16} />
        </button>
      </header>

      <div class="up-hero">
        <div class="up-icon" class:urgent={securityUrgent} class:ok={!updateAvailable}>
          {#if securityUrgent}
            <ShieldAlert size={24} />
          {:else if updateAvailable}
            <ArrowUpCircle size={24} />
          {:else}
            <CheckCircle2 size={24} />
          {/if}
        </div>
        <div>
          <h3 id="vibarr-update-modal-title">
            {#if loading}
              {t('Checking update status…')}
            {:else if updateAvailable}
              {tf('Vibarr {ver} is Available', { ver: latestVer })}
            {:else}
              {t('Vibarr is Up to Date')}
            {/if}
          </h3>
          <p class="up-sub">
            {t('Zero-telemetry check — Vibarr fetches a static release manifest without sending your version, OS, or server identity.')}
          </p>
        </div>
      </div>

      <div class="up-versions">
        <div class="up-ver-box">
          <span class="up-ver-lbl">{t('Installed Version')}</span>
          <strong class="up-ver-val">v{currentVer}</strong>
        </div>
        <div class="up-ver-box" class:highlight={updateAvailable}>
          <span class="up-ver-lbl">{t('Latest Release')}</span>
          <strong class="up-ver-val">v{latestVer}</strong>
        </div>
        <div class="up-ver-box">
          <span class="up-ver-lbl">{t('Install Type')}</span>
          <strong class="up-ver-val">{installMethodLabel(installMethod)}</strong>
        </div>
      </div>

      {#if summaryText}
        <div class="up-summary">
          <span class="up-sec-lbl">{t('Release Summary')}</span>
          <p>{summaryText}</p>
        </div>
      {/if}

      {#if upgradeCommand || upgradeInstructions}
        <div class="up-cmd-block">
          {#if upgradeCommand}
            <div class="up-cmd-head">
              <span class="up-sec-lbl">
                <Terminal size={13} />
                {t('Upgrade Command')}
              </span>
              <button type="button" class="v-btn-ghost sm-btn" onclick={handleCopyCommand}>
                {#if copiedCmd}
                  <Check size={14} /> {t('Copied')}
                {:else}
                  <Copy size={14} /> {t('Copy Command')}
                {/if}
              </button>
            </div>
            <pre class="up-cmd-pre"><code>{upgradeCommand}</code></pre>
          {/if}
          {#if upgradeInstructions}
            <p class="up-instr">{t(upgradeInstructions)}</p>
          {/if}
        </div>
      {/if}

      {#if checkError}
        <p class="up-alert err" role="alert">{t(checkError)}</p>
      {:else if checkMessage}
        <p class="up-alert ok" role="status">{checkMessage}</p>
      {/if}

      <footer class="up-foot">
        <div class="up-foot-left">
          <button
            type="button"
            class="v-btn-ghost sm-btn"
            disabled={checking || loading}
            onclick={runCheckNow}
          >
            <RefreshCw size={14} class={checking ? 'spin' : ''} />
            {checking ? t('Checking…') : t('Check Now')}
          </button>
          {#if checkedWhen(effective?.checked_at)}
            <span class="up-checked">{tf('Checked {when}', { when: checkedWhen(effective.checked_at) })}</span>
          {/if}
        </div>

        <div class="up-foot-right">
          {#if releaseNotesUrl}
            <a
              class="v-btn-ghost sm-btn up-link"
              href={releaseNotesUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              {t('Release Notes')} <ExternalLink size={13} />
            </a>
          {/if}
          {#if releaseDownloadUrl}
            <a
              class="v-btn sm-btn up-link"
              href={releaseDownloadUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              {t('Download Page')} <ExternalLink size={13} />
            </a>
          {/if}
        </div>
      </footer>
    </div>
  </div>
{/if}

<style>
  .up-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1250;
    background: rgba(2, 6, 23, 0.78);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 16px;
  }
  .up-modal {
    width: min(580px, 100%);
    max-height: calc(100vh - 32px);
    overflow-y: auto;
    padding: 22px 24px;
    border-radius: 18px;
    background: rgba(13, 20, 36, 0.97);
    border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.74);
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .up-modal.urgent {
    border-color: rgba(248, 113, 113, 0.52);
  }
  .up-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
  }
  .up-head-left {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .up-sec-badge {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 3px 9px;
    border-radius: 999px;
    font-size: 0.74rem;
    font-weight: 700;
    background: rgba(239, 68, 68, 0.18);
    border: 1px solid rgba(248, 113, 113, 0.45);
    color: #fecaca;
  }
  .up-close {
    width: 34px;
    height: 34px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
  }
  .up-close:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #ffffff;
  }
  .up-hero {
    display: flex;
    align-items: flex-start;
    gap: 14px;
  }
  .up-icon {
    width: 48px;
    height: 48px;
    flex-shrink: 0;
    border-radius: 14px;
    display: grid;
    place-items: center;
    background: rgba(99, 102, 241, 0.16);
    border: 1px solid rgba(129, 140, 248, 0.4);
    color: #a5b4fc;
  }
  .up-icon.urgent {
    background: rgba(239, 68, 68, 0.16);
    border-color: rgba(248, 113, 113, 0.48);
    color: #fca5a5;
  }
  .up-icon.ok {
    background: rgba(16, 185, 129, 0.15);
    border-color: rgba(52, 211, 153, 0.4);
    color: #6ee7b7;
  }
  .up-hero h3 {
    margin: 0 0 4px;
    font-size: 1.14rem;
    color: #f8fafc;
  }
  .up-sub {
    margin: 0;
    font-size: 0.83rem;
    line-height: 1.48;
    color: #94a3b8;
  }
  .up-versions {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 10px;
  }
  .up-ver-box {
    padding: 10px 12px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .up-ver-box.highlight {
    border-color: rgba(129, 140, 248, 0.45);
    background: rgba(49, 46, 129, 0.25);
  }
  .up-ver-lbl {
    font-size: 0.73rem;
    color: #94a3b8;
  }
  .up-ver-val {
    font-size: 0.92rem;
    color: #f8fafc;
    word-break: break-word;
  }
  .up-summary,
  .up-cmd-block {
    padding: 12px 14px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.76);
    border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .up-sec-lbl {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.76rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .up-summary p {
    margin: 0;
    font-size: 0.88rem;
    line-height: 1.52;
    color: #e2e8f0;
    overflow-wrap: anywhere;
  }
  .up-cmd-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .up-cmd-pre {
    margin: 0;
    padding: 10px 12px;
    border-radius: 9px;
    background: rgba(2, 6, 23, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.16);
    color: #e2e8f0;
    font-size: 0.8rem;
    line-height: 1.45;
    overflow-x: auto;
    white-space: pre-wrap;
    word-break: break-all;
  }
  .up-instr {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: #94a3b8;
  }
  .up-alert {
    margin: 0;
    padding: 9px 12px;
    border-radius: 10px;
    font-size: 0.82rem;
  }
  .up-alert.err {
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(248, 113, 113, 0.35);
    color: #fecaca;
  }
  .up-alert.ok {
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.35);
    color: #a7f3d0;
  }
  .up-foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 12px;
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    flex-wrap: wrap;
  }
  .up-foot-left,
  .up-foot-right {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .up-checked {
    font-size: 0.75rem;
    color: #64748b;
  }
  .sm-btn {
    height: 35px;
    padding: 0 12px;
    font-size: 0.81rem;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    text-decoration: none;
  }
  :global(.spin) {
    animation: up-spin 0.9s linear infinite;
  }
  @keyframes up-spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (max-width: 540px) {
    .up-versions {
      grid-template-columns: 1fr;
    }
  }
</style>
