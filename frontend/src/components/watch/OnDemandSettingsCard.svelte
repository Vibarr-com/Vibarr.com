<script>
  import { onMount } from 'svelte';
  import { Zap, Shield, ShieldAlert, Save, RotateCcw, Square, HardDrive } from '@lucide/svelte';
  import { t } from '../../lib/i18n.svelte.js';

  let { onNotice = null, onSettingsPatched = null } = $props();

  let deliveryMode = $state('both');
  let cacheCapMB = $state(2048);
  let maxConcurrent = $state(3);
  let preferProtocol = $state('auto');
  let streamQuality = $state('1080p_fast');
  let autoPlayBest = $state(true);
  let prewarmNext = $state(true);
  let autoFailover = $state(true);
  let vpn = $state({ connected: false, kill_switch_enabled: false, status: 'unconfigured', country: '' });
  let sessions = $state([]);
  let loading = $state(true);
  let loaded = $state(false);
  let saving = $state(false);
  let stoppingId = $state('');
  let err = $state('');

  async function load() {
    loading = true;
    err = '';
    try {
      const res = await fetch('/api/v1/ondemand/settings');
      if (res.ok) {
        const d = await res.json();
        const c = d.config || {};
        deliveryMode = c.delivery_mode || 'both';
        cacheCapMB = Number(c.cache_cap_mb) || 2048;
        maxConcurrent = Number(c.max_concurrent_streams) || 3;
        preferProtocol = c.prefer_protocol || 'auto';
        streamQuality = c.stream_quality || '1080p_fast';
        autoPlayBest = c.auto_play_best !== false;
        prewarmNext = c.prewarm_next_episode !== false;
        autoFailover = c.auto_failover !== false;
        vpn = d.vpn || vpn;
        sessions = d.active_sessions || [];
        loaded = true;
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not load Watch on Demand settings.');
      }
    } catch {
      err = t('Could not load Watch on Demand settings.');
    } finally {
      loading = false;
    }
  }

  async function refreshSessions() {
    try {
      const res = await fetch('/api/v1/ondemand/settings');
      if (res.ok) {
        const d = await res.json();
        vpn = d.vpn || vpn;
        sessions = d.active_sessions || [];
      }
    } catch {}
  }

  async function save(e) {
    e.preventDefault();
    if (!loaded || saving) return;
    saving = true;
    err = '';
    try {
      const res = await fetch('/api/v1/ondemand/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          delivery_mode: deliveryMode,
          cache_cap_mb: Number(cacheCapMB) || 2048,
          max_concurrent_streams: Number(maxConcurrent) || 3,
          prefer_protocol: preferProtocol,
          stream_quality: streamQuality,
          auto_play_best: autoPlayBest,
          prewarm_next_episode: prewarmNext,
          auto_failover: autoFailover,
        }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not save Watch on Demand settings.');
        return;
      }
      const d = await res.json();
      vpn = d.vpn || vpn;
      sessions = d.active_sessions || [];
      if (onSettingsPatched) {
        const sRes = await fetch('/api/v1/settings').catch(() => null);
        if (sRes?.ok) {
          const fullSettings = await sRes.json().catch(() => null);
          if (fullSettings) onSettingsPatched(fullSettings);
        }
      }
      onNotice?.(t('Watch on Demand settings saved.'));
    } catch {
      err = t('Network error saving Watch on Demand settings.');
    } finally {
      saving = false;
    }
  }

  async function resetVPNWarning() {
    err = '';
    try {
      const res = await fetch('/api/v1/ondemand/vpn-warning-pref', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ dismissed: false }),
      });
      if (res.ok) {
        onNotice?.(t('Torrent VPN warning re-enabled for your account.'));
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not reset Torrent VPN warning.');
      }
    } catch {
      err = t('Network error resetting Torrent VPN warning.');
    }
  }

  async function stopSession(id) {
    if (!id || stoppingId) return;
    stoppingId = id;
    err = '';
    try {
      const res = await fetch(`/api/v1/ondemand/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(t('On-demand stream stopped and rolling cache swept.'));
        await refreshSessions();
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not stop on-demand stream.');
      }
    } catch {
      err = t('Network error stopping on-demand stream.');
    } finally {
      stoppingId = '';
    }
  }

  onMount(load);
</script>

<section class="v-card od-card">
  <div class="od-head">
    <div>
      <h3><Zap size={16} /> {t('Watch on Demand (Usenet & Torrents)')}</h3>
      <p class="od-sub">
        {t('Stream approved Library titles directly using a bounded rolling chunk cache (no FUSE/Rclone mounts, no paid debrid). Members & guests require per-user permission in Users.')}
      </p>
    </div>
    <span class="v-pill" class:emerald={vpn.connected} class:amber={!vpn.connected}>
      {#if vpn.connected}
        <Shield size={12} /> {t('VPN Protected')}{vpn.country ? ` (${vpn.country})` : ''}
      {:else}
        <ShieldAlert size={12} /> {t('No Active VPN')}
      {/if}
    </span>
  </div>

  {#if err}<div class="od-err" role="alert">{err}</div>{/if}

  <form class="od-form" onsubmit={save}>
    <div class="od-grid">
      <label class="v-field">
        <span class="v-field-label">{t('Delivery Mode')}</span>
        <select id="od-delivery-mode" name="od_delivery_mode" class="v-input" bind:value={deliveryMode} disabled={loading}>
          <option value="both">{t('Stream on Demand + Download & Keep (Recommended)')}</option>
          <option value="ondemand">{t('Stream on Demand Only (Zero Storage)')}</option>
          <option value="download">{t('Download & Keep Only (Traditional Server)')}</option>
        </select>
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Rolling Cache Cap per Stream (MB)')}</span>
        <input id="od-cache-cap" name="od_cache_cap" class="v-input" type="number" min="256" max="32768" step="256" bind:value={cacheCapMB} disabled={loading || deliveryMode === 'download'} />
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Max Concurrent On-Demand Streams')}</span>
        <input id="od-max-streams" name="od_max_streams" class="v-input" type="number" min="1" max="12" bind:value={maxConcurrent} disabled={loading || deliveryMode === 'download'} />
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Preferred Streaming Protocol')}</span>
        <select id="od-prefer-proto" name="od_prefer_proto" class="v-input" bind:value={preferProtocol} disabled={loading || deliveryMode === 'download'}>
          <option value="auto">{t('Auto (Usenet Store-RAR first, then Torrents)')}</option>
          <option value="usenet">{t('Usenet First')}</option>
          <option value="torrent">{t('Torrents First')}</option>
        </select>
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Auto-Pick Streaming Quality')}</span>
        <select id="od-stream-quality" name="od_stream_quality" class="v-input" bind:value={streamQuality} disabled={loading || deliveryMode === 'download'}>
          <option value="1080p_fast">{t('Fastest Start · 1080p Direct-Play (Recommended)')}</option>
          <option value="4k_best">{t('Best Quality · 4K / HDR')}</option>
          <option value="720p_saver">{t('Data Saver · 720p Compact')}</option>
        </select>
      </label>
    </div>

    {#if deliveryMode !== 'download'}
      <div class="od-toggles">
        <div class="od-trow">
          <div>
            <strong>{t('1-Click Smart Auto-Play')}</strong>
            <p class="odm-hint-sub od-sub">{t('Automatically pick and health-check the best stream on click (like Plex/Debrid). Guests never see raw release filenames or indexer details.')}</p>
          </div>
          <label class="v-switch">
            <input id="od-auto-play-best" name="od_auto_play_best" type="checkbox" aria-label={t('1-Click Smart Auto-Play')} bind:checked={autoPlayBest} />
            <span class="v-switch-track"></span>
          </label>
        </div>
      </div>
    {/if}

    <div class="od-acts">
      <button type="button" class="v-btn-ghost sm-b" onclick={resetVPNWarning}>
        <RotateCcw size={13} /> {t('Reset My Torrent VPN Warning')}
      </button>
      <button type="submit" class="v-btn sm-b" disabled={loading || !loaded || saving}>
        <Save size={14} /> {saving ? t('Saving…') : t('Save On-Demand Settings')}
      </button>
    </div>
  </form>

  {#if sessions.length > 0}
    <div class="od-sess-wrap">
      <span class="v-kicker">{t('ACTIVE ON-DEMAND SESSIONS')} ({sessions.length})</span>
      {#each sessions as s (s.id)}
        <div class="od-sess-row">
          <div class="od-sess-meta">
            <strong>{s.file_name || s.release_title}</strong>
            <span class="od-sub">
              {s.username} · {s.protocol.toUpperCase()}{s.is_rar ? ` ${t('(Store RAR)')}` : ''} ·
              <HardDrive size={11} /> {s.cache_used_mb} / {s.cache_cap_mb} MB
              {#if s.protocol === 'torrent'} · {s.peers || 0} {t('peers')}{/if}
            </span>
          </div>
          <button type="button" class="v-btn-ghost xs-b" disabled={stoppingId === s.id} onclick={() => stopSession(s.id)}>
            <Square size={12} /> {stoppingId === s.id ? t('Stopping…') : t('Stop')}
          </button>
        </div>
      {/each}
    </div>
  {/if}
</section>

<style>
  .od-card { display: flex; flex-direction: column; gap: 14px; }
  .od-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .od-head h3 { display: inline-flex; align-items: center; gap: 7px; margin: 2px 0 4px; font-size: 1.05rem; font-weight: 700; }
  .od-sub { margin: 0; font-size: 0.82rem; color: var(--muted); line-height: 1.45; }
  .od-err {
    padding: 9px 12px; border-radius: 9px; font-size: 0.82rem; font-weight: 600;
    background: var(--coral-soft); border: 1px solid rgba(235, 87, 87, 0.35); color: var(--coral);
  }
  .od-form { display: flex; flex-direction: column; gap: 12px; }
  .od-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .od-toggles { display: flex; flex-direction: column; gap: 10px; }
  .od-trow {
    display: flex; justify-content: space-between; align-items: center; gap: 14px;
    padding: 11px 14px; border-radius: 11px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .od-acts { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .od-sess-wrap { display: flex; flex-direction: column; gap: 8px; padding-top: 8px; border-top: 1px solid var(--stroke); }
  .od-sess-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 10px 12px; border-radius: 10px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .od-sess-meta { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .od-sess-meta strong { font-size: 0.85rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
</style>
