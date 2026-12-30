<script>
  import { Play, ExternalLink, ShieldCheck, Film, Tv, X, RefreshCw } from '@lucide/svelte';
  import { apiUrl } from '../lib/base.js';
  import { portal } from '../lib/portal.js';
  import { trapFocus } from '../lib/a11y.js';
  import { getLang, t } from '../lib/i18n.svelte.js';

  let {
    mediaType = 'movie',
    tmdbId = 0,
    title = '',
    year = 0,
    posterUrl = '',
    backdropUrl = '',
    initialTrailer = null,
    onClose = null,
  } = $props();

  const YT_KEY_RE = /^[A-Za-z0-9_-]{11}$/;

  let loading = $state(false);
  let errorMsg = $state('');
  let trailer = $state(null);
  let consentGranted = $state(false);
  let dialogEl = $state(null);
  let reqSeq = 0;

  function sanitizeTrailerPayload(raw) {
    if (!raw || typeof raw !== 'object') return null;
    const key = String(raw.key || '').trim();
    if (!YT_KEY_RE.test(key)) return null;
    return {
      key,
      name: String(raw.name || t('Official Trailer')).trim(),
      site: 'YouTube',
      embed_url: `https://www.youtube-nocookie.com/embed/${key}`,
      watch_url: `https://www.youtube.com/watch?v=${key}`,
    };
  }

  async function fetchTrailerMeta(mt, id) {
    const seq = ++reqSeq;
    consentGranted = false;
    errorMsg = '';

    const preloaded = sanitizeTrailerPayload(initialTrailer);
    if (preloaded) {
      trailer = preloaded;
      loading = false;
      return;
    }
    if (!id || Number(id) <= 0) {
      trailer = null;
      errorMsg = t('No trailer metadata is available for this title.');
      return;
    }

    loading = true;
    trailer = null;
    const cleanType = String(mt || 'movie').toLowerCase() === 'tv' ? 'tv' : 'movie';
    const lang = encodeURIComponent(getLang?.() || 'en');
    try {
      const res = await fetch(apiUrl(`/api/v1/discover/${cleanType}/${Number(id)}/trailer?lang=${lang}`));
      if (seq !== reqSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== reqSeq) return;
        errorMsg = d.detail || t('No official trailer is available for this title.');
        return;
      }
      const d = await res.json();
      if (seq !== reqSeq) return;
      const clean = sanitizeTrailerPayload(d);
      if (!clean) {
        errorMsg = t('No verified trailer link is available for this title.');
        return;
      }
      trailer = clean;
    } catch {
      if (seq === reqSeq) {
        errorMsg = t('Network error looking up trailer details.');
      }
    } finally {
      if (seq === reqSeq) loading = false;
    }
  }

  $effect(() => {
    const mt = mediaType;
    const id = Number(tmdbId) || 0;
    void fetchTrailerMeta(mt, id);
  });

  $effect(() => {
    const el = dialogEl;
    if (!el) return;
    const prev = document.activeElement;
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
      if (prev && typeof prev.focus === 'function' && prev.isConnected) prev.focus();
    };
  });

  const artworkUrl = $derived(backdropUrl || posterUrl || '');
  const playing = $derived(!loading && !errorMsg && Boolean(trailer) && consentGranted);
</script>

<div
  class="tpm-backdrop"
  use:portal
  role="presentation"
  onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
>
  <div
    bind:this={dialogEl}
    class="tpm-dialog"
    role="dialog"
    aria-modal="true"
    aria-labelledby="trailer-preview-modal-title"
    tabindex="-1"
    use:trapFocus
  >
    <header class="tpm-head">
      <div class="tpm-head-meta">
        <span class="tpm-pill">
          <ShieldCheck size={13} />
          <span>{t('Privacy-First Preview')}</span>
        </span>
        <h3 id="trailer-preview-modal-title">
          {title || t('Trailer Preview')}{#if year > 0} <span class="tpm-year tnum">({year})</span>{/if}
        </h3>
      </div>

      <div class="tpm-head-actions">
        {#if trailer?.watch_url}
          <a
            class="tpm-ext-link"
            href={trailer.watch_url}
            target="_blank"
            rel="noopener noreferrer"
          >
            <ExternalLink size={14} />
            <span>{t('Open on YouTube')}</span>
          </a>
        {/if}
        <button type="button" class="tpm-close" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={16} />
        </button>
      </div>
    </header>

    <div class="tpm-stage" class:is-playing={playing}>
      {#if loading}
        <div class="tpm-state" role="status">
          <RefreshCw size={24} class="tpm-spin" />
          <span>{t('Checking trailer availability…')}</span>
        </div>
      {:else if errorMsg || !trailer}
        <div class="tpm-state" role="alert">
          <strong>{t('Trailer unavailable')}</strong>
          <span>{errorMsg || t('No official trailer was found for this title.')}</span>
        </div>
      {:else if !consentGranted}
        <!-- Zero external requests happen until the viewer explicitly clicks below -->
        <div class="tpm-consent-card">
          {#if artworkUrl}
            <img class="tpm-bg-art" src={apiUrl(artworkUrl)} alt="" aria-hidden="true" />
          {/if}
          <div class="tpm-consent-overlay">
            <div class="tpm-poster-chip">
              {#if posterUrl}
                <img src={apiUrl(posterUrl)} alt={title || trailer.name} />
              {:else if String(mediaType).toLowerCase() === 'tv'}
                <Tv size={28} />
              {:else}
                <Film size={28} />
              {/if}
            </div>

            <strong class="tpm-tr-name">{trailer.name}</strong>
            <p class="tpm-privacy-note">
              {t('To protect your privacy, no external connection to YouTube is made until you choose to load the embedded player via youtube-nocookie.com.')}
            </p>

            <div class="tpm-consent-btns">
              <button
                type="button"
                class="tpm-load-btn"
                onclick={() => { consentGranted = true; }}
              >
                <Play size={16} fill="currentColor" />
                <span>{t('Load trailer from YouTube (Privacy-Enhanced Mode)')}</span>
              </button>

              <a
                class="tpm-fallback-btn"
                href={trailer.watch_url}
                target="_blank"
                rel="noopener noreferrer"
              >
                <ExternalLink size={14} />
                <span>{t('Open on YouTube')}</span>
              </a>
            </div>
          </div>
        </div>
      {:else}
        <div class="tpm-frame-wrap">
          <iframe
            class="tpm-iframe"
            src={trailer.embed_url}
            title={trailer.name || title || t('Trailer')}
            referrerpolicy="strict-origin-when-cross-origin"
            allow="accelerometer; autoplay; encrypted-media; gyroscope; picture-in-picture; fullscreen"
            allowfullscreen
          ></iframe>
        </div>
      {/if}
    </div>
  </div>
</div>

<style>
  .tpm-backdrop {
    position: fixed; inset: 0; z-index: 260;
    background: rgba(4, 7, 16, 0.85); backdrop-filter: blur(10px);
    display: flex; align-items: center; justify-content: center; padding: 16px;
  }
  .tpm-dialog {
    width: min(880px, 100%); border-radius: 18px; padding: 18px 20px 20px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.98), rgba(8, 12, 24, 0.99));
    border: 1px solid rgba(129, 140, 248, 0.28);
    box-shadow: 0 28px 72px rgba(0, 0, 0, 0.72);
    display: flex; flex-direction: column; gap: 14px; color: #f8fafc;
    max-height: calc(100dvh - 32px); overflow-y: auto;
  }
  .tpm-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .tpm-head-meta { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
  .tpm-pill {
    align-self: flex-start; display: inline-flex; align-items: center; gap: 5px;
    padding: 3px 9px; border-radius: 999px; font-size: 0.7rem; font-weight: 750;
    background: rgba(16, 185, 129, 0.18); border: 1px solid rgba(52, 211, 153, 0.45); color: #a7f3d0;
  }
  .tpm-head-meta h3 { margin: 0; font-size: 1.15rem; color: #f8fafc; overflow-wrap: anywhere; }
  .tpm-year { color: #94a3b8; font-weight: 600; font-size: 0.98rem; }

  .tpm-head-actions { display: flex; align-items: center; gap: 8px; }
  .tpm-ext-link {
    height: 34px; padding: 0 12px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.26); background: rgba(30, 41, 59, 0.7);
    color: #e2e8f0; font-size: 0.79rem; font-weight: 650; text-decoration: none;
    display: inline-flex; align-items: center; gap: 6px;
  }
  .tpm-ext-link:hover { border-color: rgba(165, 180, 252, 0.65); color: #fff; }
  .tpm-close {
    width: 34px; height: 34px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.24); background: rgba(15, 23, 42, 0.8);
    color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }

  :global(.tpm-spin) { animation: tpmRot 0.8s linear infinite; }
  @keyframes tpmRot { to { transform: rotate(360deg); } }

  .tpm-stage {
    position: relative; width: 100%; aspect-ratio: 16 / 9; border-radius: 14px;
    flex-shrink: 0;
    overflow: hidden; background: #090d1a; border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .tpm-state {
    width: 100%; height: 100%; display: flex; flex-direction: column;
    align-items: center; justify-content: center; gap: 8px; text-align: center;
    padding: 24px; color: #94a3b8; font-size: 0.86rem;
  }
  .tpm-state strong { color: #f8fafc; font-size: 1rem; }

  .tpm-consent-card { position: relative; width: 100%; height: 100%; display: grid; place-items: center; }
  .tpm-bg-art {
    position: absolute; inset: 0; width: 100%; height: 100%; object-fit: cover;
    filter: blur(12px) brightness(0.35); transform: scale(1.06);
  }
  .tpm-consent-overlay {
    position: relative; z-index: 1; max-width: 540px; padding: 24px;
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 11px;
  }
  .tpm-poster-chip {
    width: 72px; height: 104px; border-radius: 10px; overflow: hidden;
    background: rgba(30, 41, 59, 0.85); border: 1px solid rgba(255, 255, 255, 0.16);
    display: grid; place-items: center; color: #94a3b8;
    box-shadow: 0 12px 28px rgba(0, 0, 0, 0.55);
  }
  .tpm-poster-chip img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .tpm-tr-name { font-size: 1.05rem; color: #f8fafc; }
  .tpm-privacy-note { margin: 0; font-size: 0.81rem; line-height: 1.48; color: #cbd5e1; }

  .tpm-consent-btns { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; margin-top: 4px; }
  .tpm-load-btn {
    min-height: 40px; padding: 8px 16px; border-radius: 11px; border: none;
    background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff;
    font-size: 0.84rem; font-weight: 750; cursor: pointer;
    display: inline-flex; align-items: center; gap: 8px;
    box-shadow: 0 10px 26px rgba(99, 102, 241, 0.42);
  }
  .tpm-load-btn:hover { filter: brightness(1.08); }
  .tpm-fallback-btn {
    min-height: 40px; padding: 8px 14px; border-radius: 11px;
    border: 1px solid rgba(148, 163, 184, 0.34); background: rgba(15, 23, 42, 0.78);
    color: #e2e8f0; font-size: 0.82rem; font-weight: 650; text-decoration: none;
    display: inline-flex; align-items: center; gap: 6px;
  }
  .tpm-fallback-btn:hover { border-color: rgba(165, 180, 252, 0.7); color: #fff; }

  .tpm-frame-wrap, .tpm-iframe { width: 100%; height: 100%; border: 0; display: block; }

  @media (max-width: 900px) {
    .tpm-stage:not(.is-playing) { aspect-ratio: auto; min-height: 200px; display: grid; }
    .tpm-consent-card, .tpm-state { height: auto; }
  }
  @media (max-width: 640px) {
    .tpm-backdrop { padding: 10px; }
    .tpm-dialog { padding: 14px; max-height: calc(100dvh - 20px); }
    .tpm-close { width: 40px; height: 40px; }
    .tpm-ext-link { height: 40px; }
    .tpm-consent-overlay { padding: 18px 12px; }
    .tpm-load-btn, .tpm-fallback-btn { text-align: left; }
  }
</style>
