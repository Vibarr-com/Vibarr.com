<script>
  import { onDestroy } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import {
    Maximize2, FolderOpen, RefreshCw, Smartphone, Cast, Power, Cpu, CheckCircle2,
  } from '@lucide/svelte';
  import LiveTranscodeSettings from './LiveTranscodeSettings.svelte';
  import OnDemandSettingsCard from './OnDemandSettingsCard.svelte';

  let {
    autoFullscreen = true,
    mediaDir = '',
    convertEnabled = false,
    onSettingsPatched,
    onOpenRoots,
    onOpenDevices,
    onOpenConvert,
    onRescan,
    onNotice,
  } = $props();

  let fullscreenVal = $state(true);
  let busyKeys = $state({});
  let confirmDisable = $state(false);
  let confirmTimer = null;
  let savedBanner = $state('');
  let errBanner = $state('');

  onDestroy(() => {
    if (confirmTimer) clearTimeout(confirmTimer);
  });

  $effect(() => {
    fullscreenVal = autoFullscreen !== false;
  });

  async function patchSetting(key, patch, message, notifyShell = false) {
    if (busyKeys[key]) return false;
    busyKeys = { ...busyKeys, [key]: true };
    savedBanner = '';
    errBanner = '';
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errBanner = d.detail || t('Could not save setting.');
        return false;
      }
      const updated = await res.json().catch(() => null);
      if (updated) onSettingsPatched?.(updated);
      if (notifyShell) onNotice?.(message);
      else savedBanner = message;
      return true;
    } catch {
      errBanner = t('Network error. Please try again.');
      return false;
    } finally {
      const next = { ...busyKeys };
      delete next[key];
      busyKeys = next;
    }
  }

  async function toggleAutoFullscreen(checked) {
    fullscreenVal = checked;
    const ok = await patchSetting(
      'fullscreen',
      { player_auto_fullscreen: checked },
      checked ? t('Auto-fullscreen enabled for Watch.') : t('Auto-fullscreen turned off — videos open inline.')
    );
    if (!ok) fullscreenVal = !checked;
  }

  async function disableWatchModule() {
    if (!confirmDisable) {
      confirmDisable = true;
      if (confirmTimer) clearTimeout(confirmTimer);
      confirmTimer = setTimeout(() => {
        confirmDisable = false;
        confirmTimer = null;
      }, 5000);
      return;
    }
    if (confirmTimer) {
      clearTimeout(confirmTimer);
      confirmTimer = null;
    }
    confirmDisable = false;
    await patchSetting(
      'disable',
      { module_web_player: false },
      t('Watch module turned off. Re-enable anytime from Workspace Mode & Tools.'),
      true
    );
  }
</script>

<div class="ws-wrap">
  <div class="ws-head">
    <div>
      <p class="v-kicker">{t('WATCH CONFIGURATION')}</p>
      <h2>{t('Watch Settings')}</h2>
      <p class="ws-sub">{t('Playback defaults, library roots, casting, and module controls for the built-in Web Player.')}</p>
    </div>
    {#if errBanner}
      <div class="ws-err" role="alert">{errBanner}</div>
    {:else if savedBanner}
      <div class="ws-saved" role="status"><CheckCircle2 size={14} /> {savedBanner}</div>
    {/if}
  </div>

  <div class="ws-grid">
    <section class="v-card ws-card">
      <div class="ws-sec-bar">
        <span class="ws-sec-ic indigo"><Maximize2 size={15} /></span>
        <span class="ws-sec-cap">{t('PLAYBACK BEHAVIOR')}</span>
      </div>
      <div class="ws-toggle-row">
        <div>
          <strong>{t('Auto-Fullscreen Web Player on Play')}</strong>
          <p class="ws-desc">{t('Automatically enter fullscreen mode when clicking Play on a movie or episode. Turn off to open the web player inline.')}</p>
        </div>
        <label class="v-switch">
          <input
            id="watch-settings-auto-fullscreen"
            name="watch_settings_auto_fullscreen"
            type="checkbox"
            aria-label={t('Auto-Fullscreen Web Player on Play')}
            checked={fullscreenVal}
            disabled={!!busyKeys.fullscreen}
            onchange={(e) => toggleAutoFullscreen(e.currentTarget.checked)}
          />
          <span class="v-switch-track"></span>
        </label>
      </div>
    </section>

    <section class="v-card ws-card">
      <div class="ws-sec-bar">
        <span class="ws-sec-ic cyan"><FolderOpen size={15} /></span>
        <span class="ws-sec-cap">{t('MEDIA LIBRARY ROOTS')}</span>
      </div>
      <p class="ws-desc">
        {t('Watch streams directly from your configured Media Library roots with instant subtitle sync and resume tracking.')}
      </p>
      {#if mediaDir}
        <div class="ws-path-box">
          <span class="ws-path-lbl">{t('Primary Root')}</span>
          <code>{mediaDir}</code>
        </div>
      {/if}
      <div class="ws-acts">
        {#if onOpenRoots}
          <button type="button" class="v-btn sm-p" onclick={() => onOpenRoots?.()}>
            <FolderOpen size={14} /> {t('Root Folders & Paths')}
          </button>
        {/if}
        {#if onRescan}
          <button type="button" class="v-btn-ghost sm-p" onclick={() => onRescan?.()}>
            <RefreshCw size={14} /> {t('Rescan')}
          </button>
        {/if}
      </div>
    </section>

    <section class="v-card ws-card">
      <div class="ws-sec-bar">
        <span class="ws-sec-ic emerald"><Cast size={15} /></span>
        <span class="ws-sec-cap">{t('APPLE, AIRPLAY & CHROMECAST')}</span>
      </div>
      <p class="ws-desc">
        {t('Pair iPhone, iPad, or Apple TV with a quick QR code or cast directly from Safari (AirPlay) and Chrome/Edge (Chromecast) with automatic container remuxing when needed.')}
      </p>
      <div class="ws-acts">
        {#if onOpenDevices}
          <button type="button" class="v-btn-ghost sm-p" onclick={() => onOpenDevices?.()}>
            <Smartphone size={14} /> {t('Apple & Devices')}
          </button>
        {/if}
        {#if convertEnabled && onOpenConvert}
          <button type="button" class="v-btn-ghost sm-p" onclick={() => onOpenConvert?.()}>
            <Cpu size={14} /> {t('Media Convert')}
          </button>
        {/if}
      </div>
    </section>

    <section class="v-card ws-card ws-danger-card">
      <div class="ws-sec-bar">
        <span class="ws-sec-ic rose"><Power size={15} /></span>
        <span class="ws-sec-cap">{t('MODULE VISIBILITY')}</span>
      </div>
      <p class="ws-desc">
        {t('Turn off Watch if you only use external media players. This hides the Watch workspace (including Devices and Library Exchange) until re-enabled; your media files and watch history stay preserved.')}
      </p>
      <div class="ws-acts">
        <button
          type="button"
          class={confirmDisable ? 'v-btn-danger sm-p' : 'v-btn-ghost sm-p'}
          disabled={!!busyKeys.disable}
          onclick={disableWatchModule}
        >
          <Power size={14} />
          {confirmDisable ? t('Click Again to Turn Off Watch') : t('Turn Off Watch Module')}
        </button>
      </div>
    </section>
  </div>

  <LiveTranscodeSettings {onNotice} />
  <OnDemandSettingsCard {onNotice} {onSettingsPatched} />
</div>

<style>
  .ws-wrap {
    display: flex;
    flex-direction: column;
    gap: 18px;
    width: 100%;
  }
  .ws-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
  }
  .ws-head h2 {
    margin: 2px 0 4px;
    font-size: 1.35rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .ws-sub {
    margin: 0;
    font-size: 0.86rem;
    color: #94a3b8;
  }
  .ws-saved {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 7px 12px;
    border-radius: 9px;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.35);
    color: #6ee7b7;
    font-size: 0.82rem;
    font-weight: 600;
  }
  .ws-err {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 7px 12px;
    border-radius: 9px;
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(248, 113, 113, 0.38);
    color: #fca5a5;
    font-size: 0.82rem;
    font-weight: 600;
  }
  .ws-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
  }
  .ws-card {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .ws-sec-bar {
    display: flex;
    align-items: center;
    gap: 9px;
  }
  .ws-sec-ic {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  .ws-sec-ic.indigo { background: rgba(99, 102, 241, 0.18); color: #a5b4fc; }
  .ws-sec-ic.cyan { background: rgba(6, 182, 212, 0.18); color: #67e8f9; }
  .ws-sec-ic.emerald { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .ws-sec-ic.rose { background: rgba(244, 63, 94, 0.16); color: #fda4af; }
  .ws-sec-cap {
    font-size: 0.74rem;
    font-weight: 700;
    letter-spacing: 0.08em;
    color: #cbd5e1;
  }
  .ws-toggle-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
  }
  .ws-toggle-row strong {
    display: block;
    font-size: 0.92rem;
    color: #f1f5f9;
    margin-bottom: 3px;
  }
  .ws-desc {
    margin: 0;
    font-size: 0.83rem;
    color: #94a3b8;
    line-height: 1.45;
  }
  .ws-path-box {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 9px 12px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.7);
    border: 1px solid rgba(148, 163, 184, 0.14);
    flex-wrap: wrap;
  }
  .ws-path-lbl {
    font-size: 0.76rem;
    font-weight: 600;
    color: #94a3b8;
  }
  .ws-path-box code {
    font-size: 0.8rem;
    color: #e2e8f0;
    word-break: break-all;
  }
  .ws-acts {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    margin-top: auto;
    padding-top: 4px;
  }
  .ws-danger-card {
    border-color: rgba(244, 63, 94, 0.18);
  }
  @media (max-width: 860px) {
    .ws-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
