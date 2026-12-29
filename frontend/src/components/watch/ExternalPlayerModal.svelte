<script>
  import {
    ExternalLink, Copy, Check, Download, X, Loader2, RefreshCw, Play, Clock, ShieldCheck,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    file = null,
    relPath = '',
    rootId = '',
    title = '',
    onClose = null,
    onNotice = null,
  } = $props();

  let dialogEl = $state(null);
  let loading = $state(true);
  let errorMsg = $state('');
  let links = $state(null);
  let copied = $state(false);
  let copyTimer = null;
  let reqSeq = 0;

  const effectivePath = $derived(
    String(relPath || file?.rel_path || file?.file_path || file?.path || '').trim(),
  );
  const effectiveRootId = $derived(
    String(rootId || file?.root_id || '').trim(),
  );
  const effectiveTitle = $derived(
    String(title || file?.title || file?.name || effectivePath.split('/').pop() || t('Selected Video')).trim(),
  );

  const resolvedStreamUrl = $derived.by(() => {
    if (!links) return '';
    if (links.full_stream_url) return String(links.full_stream_url);
    const rel = apiUrl(links.stream_url || '');
    if (!rel) return '';
    if (typeof window !== 'undefined' && window.location?.origin) {
      return `${window.location.origin}${rel}`;
    }
    return rel;
  });

  const resolvedM3uHref = $derived(links?.m3u_url ? apiUrl(links.m3u_url) : '');

  const expiryLabel = $derived.by(() => {
    if (!links?.expires_at) return t('Expires in 6 hours');
    const ts = Date.parse(links.expires_at);
    if (!Number.isFinite(ts)) return t('Expires in 6 hours');
    try {
      const timeText = new Intl.DateTimeFormat(undefined, {
        hour: 'numeric',
        minute: '2-digit',
      }).format(new Date(ts));
      return t('Valid until {time}').replace('{time}', timeText);
    } catch {
      return t('Expires in 6 hours');
    }
  });

  const playerTargets = $derived.by(() => {
    if (!links) return [];
    return [
      {
        key: 'vlc',
        name: 'VLC',
        hint: t('iOS, Android, macOS, Windows, Linux'),
        href: links.vlc_url || '',
      },
      {
        key: 'infuse',
        name: 'Infuse',
        hint: t('iPhone, iPad, Mac, Apple TV'),
        href: links.infuse_url || '',
      },
      {
        key: 'iina',
        name: 'IINA',
        hint: t('macOS native player'),
        href: links.iina_url || '',
      },
      {
        key: 'mpv',
        name: 'mpv',
        hint: t('Desktop direct stream'),
        href: links.mpv_url || '',
      },
    ].filter((entry) => Boolean(entry.href));
  });

  async function mintExternalLink() {
    const pathVal = effectivePath;
    if (!pathVal) {
      loading = false;
      links = null;
      errorMsg = t('No playable video file is selected.');
      return;
    }

    const seq = ++reqSeq;
    loading = true;
    errorMsg = '';
    copied = false;

    const payload = {
      path: pathVal,
      title: effectiveTitle,
    };
    if (effectiveRootId) {
      payload.root_id = effectiveRootId;
    }

    try {
      const res = await fetch(apiUrl('/api/v1/player/external-link'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (seq !== reqSeq) return;
      if (!res.ok) {
        errorMsg = data.detail || data.error || `${t('Could not create external playback link')} (HTTP ${res.status})`;
        links = null;
        return;
      }
      links = data;
    } catch {
      if (seq === reqSeq) {
        errorMsg = t('Network error creating external playback link.');
        links = null;
      }
    } finally {
      if (seq === reqSeq) {
        loading = false;
      }
    }
  }

  async function copyStreamLink() {
    const urlText = resolvedStreamUrl;
    if (!urlText) return;
    try {
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(urlText);
      } else if (typeof document !== 'undefined') {
        const input = document.getElementById('ext-player-stream-url');
        if (input && typeof input.select === 'function') {
          input.focus();
          input.select();
          document.execCommand('copy');
        }
      }
      copied = true;
      onNotice?.(t('External stream link copied to clipboard.'));
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copied = false;
      }, 2200);
    } catch {
      onNotice?.(t('Could not copy automatically — select the link field below.'));
    }
  }

  let lastMintKey = '';
  $effect(() => {
    const key = `${effectiveRootId}::${effectivePath}`;
    if (key === lastMintKey) return;
    lastMintKey = key;
    void mintExternalLink();
  });

  $effect(() => {
    const el = dialogEl;
    if (!el) return;
    const prev = typeof document !== 'undefined' ? document.activeElement : null;
    el.focus();
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault();
        onClose?.();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      if (copyTimer) clearTimeout(copyTimer);
      if (prev && typeof prev.focus === 'function' && prev.isConnected) {
        prev.focus();
      }
    };
  });
</script>

<div
  class="epm-backdrop"
  use:portal
  role="presentation"
  onclick={(e) => {
    if (e.target === e.currentTarget) onClose?.();
  }}
>
  <div
    bind:this={dialogEl}
    class="epm-dialog"
    role="dialog"
    aria-modal="true"
    aria-labelledby="ext-player-modal-title"
    tabindex="-1"
    use:trapFocus
  >
    <header class="epm-head">
      <div class="epm-head-left">
        <span class="epm-icon" aria-hidden="true"><ExternalLink size={18} /></span>
        <div class="epm-titles">
          <p class="epm-kicker">{t('DIRECT PLAYBACK')}</p>
          <h3 id="ext-player-modal-title">{t('Open in External Player')}</h3>
        </div>
      </div>

      <button
        type="button"
        class="epm-close"
        aria-label={t('Close')}
        title={t('Close')}
        onclick={() => onClose?.()}
      >
        <X size={16} />
      </button>
    </header>

    <div class="epm-body">
      <div class="epm-item-bar">
        <span class="epm-item-title" title={effectiveTitle}>{effectiveTitle}</span>
        {#if links}
          <span class="epm-ttl-badge">
            <Clock size={12} />
            <span>{expiryLabel}</span>
          </span>
        {/if}
      </div>

      {#if loading}
        <div class="epm-state" role="status">
          <Loader2 size={20} class="epm-spin" />
          <span>{t('Preparing signed stream link…')}</span>
        </div>
      {:else if errorMsg}
        <div class="epm-error" role="alert">
          <p>{errorMsg}</p>
          <button type="button" class="epm-btn-sec" onclick={() => mintExternalLink()}>
            <RefreshCw size={14} />
            <span>{t('Try Again')}</span>
          </button>
        </div>
      {:else if links}
        <p class="epm-note">
          <ShieldCheck size={14} />
          <span>{t('Scoped to this single file for your account. Supports full-bitrate direct play, HDR, and HTTP byte-range seeking.')}</span>
        </p>

        <div class="epm-grid" role="group" aria-label={t('External video players')}>
          {#each playerTargets as target (target.key)}
            <a
              class="epm-player-card"
              href={target.href}
              rel="noopener noreferrer"
            >
              <span class="epm-play-badge" aria-hidden="true"><Play size={14} fill="currentColor" /></span>
              <span class="epm-player-meta">
                <strong>{target.name}</strong>
                <small>{target.hint}</small>
              </span>
              <ExternalLink size={14} class="epm-ext-ic" />
            </a>
          {/each}
        </div>

        <div class="epm-url-box">
          <label class="epm-url-lbl" for="ext-player-stream-url">{t('Signed Stream URL')}</label>
          <div class="epm-url-row">
            <input
              id="ext-player-stream-url"
              name="external_stream_url"
              class="epm-url-input"
              type="text"
              readonly
              value={resolvedStreamUrl}
              onclick={(e) => e.currentTarget.select()}
            />
            <button
              type="button"
              class="epm-btn-copy"
              class:copied
              onclick={copyStreamLink}
            >
              {#if copied}
                <Check size={14} />
                <span>{t('Copied')}</span>
              {:else}
                <Copy size={14} />
                <span>{t('Copy')}</span>
              {/if}
            </button>
          </div>
        </div>

        <footer class="epm-foot">
          {#if resolvedM3uHref}
            <a
              class="epm-btn-sec"
              href={resolvedM3uHref}
              download="vibarr-stream.m3u"
              rel="noopener noreferrer"
            >
              <Download size={14} />
              <span>{t('Download .M3U Playlist')}</span>
            </a>
          {/if}
          <button type="button" class="epm-btn-ghost" onclick={() => onClose?.()}>
            {t('Done')}
          </button>
        </footer>
      {/if}
    </div>
  </div>
</div>

<style>
  .epm-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1200;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
    background: rgba(5, 8, 15, 0.78);
    backdrop-filter: blur(8px);
  }

  .epm-dialog {
    width: min(520px, 100%);
    max-height: calc(100vh - 32px);
    overflow-y: auto;
    border-radius: 16px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: linear-gradient(180deg, #111827 0%, #0b101b 100%);
    color: #f8fafc;
    box-shadow: 0 24px 60px rgba(0, 0, 0, 0.55);
    outline: none;
  }

  .epm-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 16px 18px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.12);
  }

  .epm-head-left {
    display: flex;
    align-items: center;
    gap: 12px;
    min-width: 0;
  }

  .epm-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 36px;
    height: 36px;
    border-radius: 10px;
    background: rgba(99, 102, 241, 0.16);
    color: #a5b4fc;
    flex-shrink: 0;
  }

  .epm-kicker {
    margin: 0;
    font-size: 0.68rem;
    font-weight: 700;
    letter-spacing: 0.09em;
    text-transform: uppercase;
    color: #818cf8;
  }

  .epm-titles h3 {
    margin: 2px 0 0;
    font-size: 1.02rem;
    font-weight: 700;
    color: #f8fafc;
  }

  .epm-close {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 40px;
    height: 40px;
    flex-shrink: 0;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(30, 41, 59, 0.5);
    color: #cbd5e1;
    cursor: pointer;
    transition: background 0.15s ease, color 0.15s ease;
  }

  .epm-close:hover {
    background: rgba(51, 65, 85, 0.8);
    color: #ffffff;
  }

  .epm-body {
    padding: 16px 18px 18px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .epm-item-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 10px 12px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.12);
  }

  .epm-item-title {
    font-size: 0.88rem;
    font-weight: 600;
    color: #e2e8f0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 100%;
  }

  .epm-ttl-badge {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.74rem;
    font-weight: 600;
    color: #93c5fd;
    background: rgba(37, 99, 235, 0.16);
    padding: 3px 8px;
    border-radius: 999px;
  }

  .epm-state {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 10px;
    padding: 28px 12px;
    font-size: 0.88rem;
    color: #cbd5e1;
  }

  :global(.epm-spin) {
    animation: epm-rotate 0.9s linear infinite;
  }

  @keyframes epm-rotate {
    to {
      transform: rotate(360deg);
    }
  }

  .epm-error {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 10px;
    padding: 12px 14px;
    border-radius: 10px;
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.32);
    color: #fecaca;
    font-size: 0.85rem;
  }

  .epm-error p {
    margin: 0;
  }

  .epm-note {
    margin: 0;
    display: flex;
    align-items: flex-start;
    gap: 8px;
    font-size: 0.79rem;
    line-height: 1.45;
    color: #94a3b8;
  }

  .epm-note :global(svg) {
    flex-shrink: 0;
    margin-top: 2px;
    color: #34d399;
  }

  .epm-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
  }

  @media (max-width: 460px) {
    .epm-grid {
      grid-template-columns: 1fr;
    }
  }

  .epm-player-card {
    display: flex;
    align-items: center;
    gap: 10px;
    min-height: 40px;
    padding: 11px 12px;
    border-radius: 11px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(30, 41, 59, 0.45);
    color: #f8fafc;
    text-decoration: none;
    transition: border-color 0.15s ease, background 0.15s ease, transform 0.12s ease;
  }

  .epm-player-card:hover {
    border-color: rgba(129, 140, 248, 0.55);
    background: rgba(49, 46, 129, 0.32);
    transform: translateY(-1px);
  }

  .epm-play-badge {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 30px;
    height: 30px;
    border-radius: 8px;
    background: rgba(99, 102, 241, 0.2);
    color: #c7d2fe;
    flex-shrink: 0;
  }

  .epm-player-meta {
    display: flex;
    flex-direction: column;
    min-width: 0;
    flex: 1;
  }

  .epm-player-meta strong {
    font-size: 0.88rem;
    font-weight: 700;
    color: #f8fafc;
  }

  .epm-player-meta small {
    font-size: 0.72rem;
    color: #94a3b8;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  :global(.epm-ext-ic) {
    color: #64748b;
    flex-shrink: 0;
  }

  .epm-url-box {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .epm-url-lbl {
    font-size: 0.74rem;
    font-weight: 600;
    color: #94a3b8;
  }

  .epm-url-row {
    display: flex;
    align-items: stretch;
    gap: 8px;
  }

  .epm-url-input {
    flex: 1;
    min-width: 0;
    padding: 8px 10px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.85);
    color: #cbd5e1;
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 0.76rem;
  }

  .epm-btn-copy {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 40px;
    padding: 0 12px;
    border-radius: 9px;
    border: 1px solid rgba(129, 140, 248, 0.4);
    background: rgba(79, 70, 229, 0.25);
    color: #e0e7ff;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
  }

  .epm-btn-copy:hover {
    background: rgba(79, 70, 229, 0.4);
  }

  .epm-btn-copy.copied {
    border-color: rgba(52, 211, 153, 0.45);
    background: rgba(16, 185, 129, 0.22);
    color: #a7f3d0;
  }

  .epm-foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding-top: 4px;
  }

  .epm-btn-sec {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 40px;
    padding: 8px 12px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.65);
    color: #e2e8f0;
    font-size: 0.8rem;
    font-weight: 600;
    text-decoration: none;
    cursor: pointer;
  }

  .epm-btn-sec:hover {
    background: rgba(51, 65, 85, 0.85);
    color: #ffffff;
  }

  .epm-btn-ghost {
    min-height: 40px;
    padding: 8px 14px;
    border-radius: 9px;
    border: 1px solid transparent;
    background: transparent;
    color: #94a3b8;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
    margin-left: auto;
  }

  .epm-btn-ghost:hover {
    color: #f8fafc;
    background: rgba(30, 41, 59, 0.5);
  }
</style>
