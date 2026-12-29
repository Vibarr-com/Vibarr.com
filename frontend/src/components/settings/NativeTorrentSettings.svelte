<script>
  import { onMount } from 'svelte';
  import SaveBar from '../appshell/SaveBar.svelte';
  import { mergeUntouched } from '../appshell/formSync.js';
  import { t } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import {
    Magnet, ShieldCheck, ShieldAlert, Play, Pause, RefreshCw, Trash2,
    Upload, Plus, SlidersHorizontal, Activity, CheckCircle2, AlertTriangle, ListX
  } from '@lucide/svelte';

  let { onRefresh, onNotice } = $props();

  let loading = $state(true);
  let saving = $state(false);
  let adding = $state(false);
  let busyHashes = $state({});
  let error = $state('');
  let loaded = $state(false);

  let config = $state({
    enabled: false,
    listen_port: 51413,
    max_peers_per_torrent: 50,
    max_active_downloads: 4,
    max_active_seeds: 8,
    download_limit_kbps: 0,
    upload_limit_kbps: 0,
    default_seed_ratio: 1.5,
    default_seed_minutes: 1440,
    stop_on_seed_limit: true,
    enable_pex: true,
    require_vpn: true,
    save_dir: '',
    private_only_no_pex: true,
  });

  let stats = $state({
    enabled: false,
    running: false,
    listening: false,
    listen_port: 0,
    torrents: 0,
    active: 0,
    downloading: 0,
    seeding: 0,
    peers: 0,
    download_rate: 0,
    upload_rate: 0,
    total_downloaded: 0,
    total_uploaded: 0,
    vpn_required: true,
    vpn_ok: false,
    vpn_reason: '',
  });

  let vpn = $state({ required: true, forced: false, ok: false, reason: '' });
  let torrents = $state([]);

  // Quick manual add form
  let addMagnet = $state('');
  let addTitle = $state('');
  let addCategory = $state('vibarr');
  let addFileName = $state('');
  let addFileBase64 = $state('');
  let fileInputEl = $state(null);

  let dirty = $state(false);

  const hasActiveTorrents = $derived(
    torrents.some((item) => ['downloading', 'seeding', 'checking', 'metadata'].includes(String(item.state || '').toLowerCase()))
  );

  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let idx = 0;
    let cur = v;
    while (cur >= 1024 && idx < units.length - 1) {
      cur /= 1024;
      idx += 1;
    }
    return `${cur >= 100 || idx === 0 ? cur.toFixed(0) : cur.toFixed(1)} ${units[idx]}`;
  }

  function fmtRate(bps) {
    const v = Number(bps) || 0;
    if (v <= 0) return '0 KB/s';
    if (v < 1024 * 1024) return `${(v / 1024).toFixed(0)} KB/s`;
    return `${(v / (1024 * 1024)).toFixed(2)} MB/s`;
  }

  let savedConfig = null;
  let loadedConfig = null;
  let stateSeq = 0;

  function applyPayload(data, overwriteConfig = false) {
    if (!data || typeof data !== 'object') return;
    if (data.config) {
      savedConfig = { ...data.config };
      if (overwriteConfig || !dirty) {
        config = { ...config, ...data.config };
      } else {
        config = mergeUntouched(config, loadedConfig, data.config);
      }
      loadedConfig = { ...data.config };
    }
    if (data.stats) stats = { ...stats, ...data.stats };
    if (data.vpn) vpn = { ...vpn, ...data.vpn };
    if (Array.isArray(data.torrents)) torrents = data.torrents;
  }

  function discardConfig() {
    if (savedConfig) config = { ...config, ...savedConfig };
    dirty = false;
  }

  async function loadState(overwriteConfig = false) {
    const seq = ++stateSeq;
    try {
      const res = await fetch('/api/v1/downloads/torrent/settings');
      if (seq !== stateSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        error = d.detail || t('Could not load built-in BitTorrent status.');
        return;
      }
      error = '';
      const data = await res.json();
      if (seq !== stateSeq) return;
      applyPayload(data, overwriteConfig);
      loaded = true;
    } catch (err) {
      if (seq === stateSeq) error = err?.message || t('Network error loading built-in BitTorrent status.');
    } finally {
      loading = false;
    }
  }

  // The speed limit menu and other screens write the same settings: read them again so a save sends
  // what is on the server for every field that was not edited here.
  async function syncBeforeSave() {
    try {
      const res = await fetch('/api/v1/downloads/torrent/settings');
      if (!res.ok) return;
      const live = (await res.json())?.config;
      if (!live) return;
      config = mergeUntouched(config, loadedConfig, live);
      savedConfig = { ...live };
      loadedConfig = { ...live };
    } catch {}
  }

  async function saveConfig(overridePatch = null, onlyOverride = false) {
    if (!loaded || saving) return false;
    saving = true;
    error = '';
    await syncBeforeSave();
    const seq = ++stateSeq;
    const base = onlyOverride && savedConfig ? { ...config, ...savedConfig } : { ...config };
    const next = overridePatch ? { ...base, ...overridePatch } : base;
    // Never start the engine with less protection than the page shows.
    const armVPN = onlyOverride && Boolean(next.enabled) && Boolean(config.require_vpn) && !next.require_vpn;
    if (armVPN) next.require_vpn = true;
    const body = {
      enabled: Boolean(next.enabled),
      listen_port: Number(next.listen_port) || 51413,
      max_peers_per_torrent: Number(next.max_peers_per_torrent) || 50,
      max_active_downloads: Number(next.max_active_downloads) || 4,
      max_active_seeds: Number(next.max_active_seeds) || 8,
      download_limit_kbps: Math.max(0, Number(next.download_limit_kbps) || 0),
      upload_limit_kbps: Math.max(0, Number(next.upload_limit_kbps) || 0),
      default_seed_ratio: Math.max(0, Number(next.default_seed_ratio) || 0),
      default_seed_minutes: Math.max(0, Number(next.default_seed_minutes) || 0),
      stop_on_seed_limit: Boolean(next.stop_on_seed_limit),
      enable_pex: Boolean(next.enable_pex),
      require_vpn: Boolean(next.require_vpn),
      save_dir: String(next.save_dir || '').trim(),
      private_only_no_pex: Boolean(next.private_only_no_pex),
    };
    try {
      const res = await fetch('/api/v1/downloads/torrent/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not save built-in BitTorrent settings.');
        onNotice?.(error);
        return false;
      }
      if (seq === stateSeq) {
        if (!onlyOverride) {
          dirty = false;
          applyPayload(data, true);
        } else {
          if (data.config) savedConfig = { ...data.config };
          config.enabled = Boolean(data.config?.enabled ?? next.enabled);
          if (loadedConfig) loadedConfig = { ...loadedConfig, enabled: config.enabled };
          if (armVPN && data.config) {
            loadedConfig = { ...loadedConfig, require_vpn: data.config.require_vpn };
            dirty = Object.keys(data.config).some((k) => config[k] !== data.config[k]);
          }
          if (data.stats) stats = { ...stats, ...data.stats };
          if (data.vpn) vpn = { ...vpn, ...data.vpn };
          if (Array.isArray(data.torrents)) torrents = data.torrents;
        }
      }
      onNotice?.(t('Built-in BitTorrent settings saved.'));
      await onRefresh?.();
      return true;
    } catch (err) {
      error = err?.message || t('Network error saving built-in BitTorrent settings.');
      onNotice?.(error);
      return false;
    } finally {
      saving = false;
    }
  }

  function onFilePicked(e) {
    const file = e.currentTarget?.files?.[0];
    if (!file) {
      addFileName = '';
      addFileBase64 = '';
      return;
    }
    if (file.size > 1024 * 1024) {
      error = t('Torrent file is too large (max 1 MB).');
      addFileName = '';
      addFileBase64 = '';
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      const result = String(reader.result || '');
      const comma = result.indexOf(',');
      addFileBase64 = comma >= 0 ? result.slice(comma + 1) : result;
      addFileName = file.name;
      addMagnet = '';
      error = '';
    };
    reader.onerror = () => {
      error = t('Could not read the selected .torrent file.');
    };
    reader.readAsDataURL(file);
  }

  async function submitTorrent(e) {
    e?.preventDefault();
    const magnet = addMagnet.trim();
    if (!magnet && !addFileBase64) {
      error = t('Paste a magnet link or choose a .torrent file first.');
      return;
    }
    adding = true;
    error = '';
    try {
      const payload = {
        category: addCategory.trim() || 'vibarr',
        title: addTitle.trim(),
      };
      if (addFileBase64) payload.torrent_base64 = addFileBase64;
      else payload.magnet = magnet;

      const res = await fetch('/api/v1/downloads/torrent/add', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not add torrent.');
        onNotice?.(error);
        return;
      }
      addMagnet = '';
      addTitle = '';
      addFileName = '';
      addFileBase64 = '';
      if (fileInputEl) fileInputEl.value = '';
      onNotice?.(t('Torrent added to Vibarr Built-In Engine.'));
      await loadState(false);
      await onRefresh?.();
    } catch (err) {
      error = err?.message || t('Network error adding torrent.');
      onNotice?.(error);
    } finally {
      adding = false;
    }
  }

  async function torrentAction(hash, action) {
    if (busyHashes[hash]) return;
    busyHashes = { ...busyHashes, [hash]: true };
    error = '';
    try {
      const res = await fetch(`/api/v1/downloads/torrent/${encodeURIComponent(hash)}/${action}`, { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Torrent action failed.');
        onNotice?.(error);
      } else {
        await loadState(false);
        await onRefresh?.();
      }
    } catch {
      error = t('Network error updating torrent.');
      onNotice?.(error);
    } finally {
      const next = { ...busyHashes };
      delete next[hash];
      busyHashes = next;
    }
  }

  async function removeTorrent(item, deleteFiles) {
    const h = item.info_hash;
    if (busyHashes[h]) return;
    const label = item.title || item.name || h.slice(0, 10);
    const ok = await confirmAction({
      title: deleteFiles ? t('Delete torrent and its downloaded files?') : t('Remove this torrent and keep its downloaded files?'),
      message: label,
      confirmLabel: deleteFiles ? t('Delete Files') : t('Remove'),
      tone: deleteFiles ? 'danger' : 'warning',
    });
    if (!ok || busyHashes[h]) return;
    busyHashes = { ...busyHashes, [h]: true };
    error = '';
    try {
      const res = await fetch(`/api/v1/downloads/torrent/${encodeURIComponent(h)}?delete_files=${deleteFiles ? '1' : '0'}`, {
        method: 'DELETE',
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not remove torrent.');
        onNotice?.(error);
      } else {
        onNotice?.(deleteFiles ? t('Torrent and files removed.') : t('Torrent removed.'));
        await loadState(false);
        await onRefresh?.();
      }
    } catch {
      error = t('Network error removing torrent.');
      onNotice?.(error);
    } finally {
      const next = { ...busyHashes };
      delete next[h];
      busyHashes = next;
    }
  }

  function stateTone(st) {
    const s = String(st || '').toLowerCase();
    if (s === 'seeding' || s === 'completed') return 'emerald';
    if (s === 'downloading' || s === 'metadata' || s === 'checking') return 'indigo';
    if (s === 'vpn_blocked' || s === 'error') return 'crimson';
    return 'amber';
  }

  onMount(() => {
    loadState(true);
    const timer = setInterval(() => {
      if (!document.hidden && !saving && (hasActiveTorrents || stats.running)) {
        loadState(false);
      }
    }, 3000);
    return () => clearInterval(timer);
  });
</script>

<section class="v-card nt-card">
  <div class="nt-head">
    <div class="nt-head-left">
      <div class="nt-ic"><Magnet size={18} /></div>
      <div class="nt-title-wrap">
        <div class="nt-title-row">
          <h3>{t('Vibarr Built-In BitTorrent Engine')}</h3>
          {#if !config.enabled}
            <span class="v-pill">{t('Idle · 0 MB RAM')}</span>
          {:else if vpn.required && !vpn.ok}
            <span class="v-pill crimson">{t('VPN Guard Locked')}</span>
          {:else if stats.running}
            <span class="v-pill emerald tnum">
              {t('Running')} · {stats.downloading} ↓ / {stats.seeding} ↑{#if stats.listen_port} · :{stats.listen_port}{/if}
            </span>
          {:else}
            <span class="v-pill indigo">{t('Ready · On Demand')}</span>
          {/if}
        </div>
        <p class="sub">
          {t('Native pure-Go BitTorrent downloader and seeder built straight into Vibarr with fail-closed VPN Guard, SHA-1 piece checks, and ratio limits.')}
        </p>
      </div>
    </div>

    <div class="nt-head-actions">
      <label class="nt-enable-wrap" for="nt-enabled">
        <span>{config.enabled ? t('Enabled') : t('Off')}</span>
        <span class="v-switch">
          <input
            id="nt-enabled"
            name="nt_enabled"
            type="checkbox"
            checked={config.enabled}
            disabled={saving || loading || !loaded}
            onchange={async (e) => {
              const prev = config.enabled;
              const checked = e.currentTarget.checked;
              config.enabled = checked;
              const ok = await saveConfig({ enabled: checked }, true);
              if (!ok) config.enabled = prev;
            }}
          />
          <span class="v-switch-track"></span>
        </span>
      </label>
      <button type="button" class="v-btn-ghost sm-act" onclick={() => loadState(false)} disabled={loading} title={t('Refresh')} aria-label={t('Refresh')}>
        <RefreshCw size={14} />
      </button>
    </div>
  </div>

  <!-- VPN Guard status banner -->
  {#if vpn.required}
    {#if vpn.ok}
      <div class="nt-vpn ok">
        <ShieldCheck size={15} />
        <span><strong>{t('VPN Guard Active')}</strong> — {t('All built-in torrent announces and peer traffic are protected by your VPN tunnel.')}</span>
      </div>
    {:else}
      <div class="nt-vpn locked">
        <ShieldAlert size={15} />
        <span>
          <strong>{t('VPN Guard Fail-Closed')}</strong> — {vpn.reason || t('VPN tunnel is not connected.')} {t('No trackers or peers will be contacted until your VPN is up.')}
        </span>
      </div>
    {/if}
  {:else}
    <div class="nt-vpn warn">
      <AlertTriangle size={15} />
      <span>{t('VPN Guard is disabled for Built-In Torrents. Only leave this off for legal open-source downloads.')}</span>
    </div>
  {/if}
  {#if vpn.forced && !config.require_vpn}
    <p class="sub" role="status">{t('Built-in torrents need the VPN because the VPN kill switch is on.')}</p>
  {:else if config.require_vpn !== (vpn.required && !vpn.forced)}
    <p class="sub" role="status">{t('Your VPN Guard change is not saved yet.')}</p>
  {/if}

  {#if error}
    <div class="nt-error" role="alert">{error}</div>
  {/if}

  <!-- Engine Settings Grid -->
  <div class="nt-grid">
    <!-- Column 1: Network & Privacy -->
    <div class="nt-group">
      <div class="nt-group-title"><ShieldCheck size={14} /> {t('Network & Privacy')}</div>

      <div class="nt-toggle-row">
        <div>
          <label for="nt-require-vpn" class="nt-lbl">{t('Require VPN Connection (Fail-Closed)')}</label>
          <p class="sub">{t('Block every tracker announce and peer connection whenever the VPN tunnel drops.')}</p>
        </div>
        <label class="v-switch">
          <input id="nt-require-vpn" name="nt_require_vpn" type="checkbox" bind:checked={config.require_vpn} onchange={() => { dirty = true; }} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="nt-toggle-row">
        <div>
          <label for="nt-enable-pex" class="nt-lbl">{t('Enable Peer Exchange (PEX)')}</label>
          <p class="sub">{t('Discover additional swarm peers faster on public torrents.')}</p>
        </div>
        <label class="v-switch">
          <input id="nt-enable-pex" name="nt_enable_pex" type="checkbox" bind:checked={config.enable_pex} onchange={() => { dirty = true; }} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="nt-toggle-row">
        <div>
          <label for="nt-private-no-pex" class="nt-lbl">{t('Auto-Disable PEX on Private Torrents')}</label>
          <p class="sub">{t('Strictly respects the private flag required by private trackers.')}</p>
        </div>
        <label class="v-switch">
          <input id="nt-private-no-pex" name="nt_private_no_pex" type="checkbox" bind:checked={config.private_only_no_pex} onchange={() => { dirty = true; }} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="nt-fields-2">
        <label class="nt-field" for="nt-listen-port">
          <span>{t('Listen Port')}</span>
          <input id="nt-listen-port" name="nt_listen_port" type="number" min="1024" max="65535" bind:value={config.listen_port} oninput={() => { dirty = true; }} />
        </label>
        <label class="nt-field" for="nt-max-peers">
          <span>{t('Max Peers / Torrent')}</span>
          <input id="nt-max-peers" name="nt_max_peers" type="number" min="10" max="200" bind:value={config.max_peers_per_torrent} oninput={() => { dirty = true; }} />
        </label>
      </div>

      <label class="nt-field" for="nt-save-dir">
        <span>{t('Download Staging Path (Optional)')}</span>
        <input id="nt-save-dir" name="nt_save_dir" type="text" placeholder={t('Default Vibarr Staging Folder')} bind:value={config.save_dir} oninput={() => { dirty = true; }} />
      </label>
    </div>

    <!-- Column 2: Queue, Bandwidth & Seeding -->
    <div class="nt-group">
      <div class="nt-group-title"><SlidersHorizontal size={14} /> {t('Queue, Speed & Seeding')}</div>

      <div class="nt-fields-2">
        <label class="nt-field" for="nt-max-dl">
          <span>{t('Max Active Downloads')}</span>
          <input id="nt-max-dl" name="nt_max_dl" type="number" min="1" max="16" bind:value={config.max_active_downloads} oninput={() => { dirty = true; }} />
        </label>
        <label class="nt-field" for="nt-max-seeds">
          <span>{t('Max Active Seeds')}</span>
          <input id="nt-max-seeds" name="nt_max_seeds" type="number" min="1" max="32" bind:value={config.max_active_seeds} oninput={() => { dirty = true; }} />
        </label>
      </div>

      <div class="nt-fields-2">
        <label class="nt-field" for="nt-dl-limit">
          <span>{t('Download Limit (KB/s, 0 = Unlimited)')}</span>
          <input id="nt-dl-limit" name="nt_dl_limit" type="number" min="0" max="10000000" bind:value={config.download_limit_kbps} oninput={() => { dirty = true; }} />
        </label>
        <label class="nt-field" for="nt-ul-limit">
          <span>{t('Upload Limit (KB/s, 0 = Unlimited)')}</span>
          <input id="nt-ul-limit" name="nt_ul_limit" type="number" min="0" max="10000000" bind:value={config.upload_limit_kbps} oninput={() => { dirty = true; }} />
        </label>
      </div>

      <div class="nt-fields-2">
        <label class="nt-field" for="nt-seed-ratio">
          <span>{t('Default Seed Ratio (0 = Unlimited)')}</span>
          <input id="nt-seed-ratio" name="nt_seed_ratio" type="number" min="0" max="50" step="0.1" bind:value={config.default_seed_ratio} oninput={() => { dirty = true; }} />
        </label>
        <label class="nt-field" for="nt-seed-min">
          <span>{t('Seed Time Limit (Minutes)')}</span>
          <input id="nt-seed-min" name="nt_seed_min" type="number" min="0" max="43200" bind:value={config.default_seed_minutes} oninput={() => { dirty = true; }} />
        </label>
      </div>

      <div class="nt-toggle-row">
        <div>
          <label for="nt-stop-seed" class="nt-lbl">{t('Auto-Stop When Seed Limit Is Reached')}</label>
          <p class="sub">{t('Automatically stops seeding once ratio or seed time target completes.')}</p>
        </div>
        <label class="v-switch">
          <input id="nt-stop-seed" name="nt_stop_seed" type="checkbox" bind:checked={config.stop_on_seed_limit} onchange={() => { dirty = true; }} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="nt-save-bar">
        <span class="sub tnum">
          {t('Session')}: ↓ {fmtBytes(stats.total_downloaded)} · ↑ {fmtBytes(stats.total_uploaded)} · {stats.peers} {t('peers')}
        </span>
      </div>
      <SaveBar {dirty} {saving} onSave={() => saveConfig()} onDiscard={discardConfig} />
    </div>
  </div>

  <!-- Quick Add Magnet / .torrent (Manual & Test) -->
  <form class="nt-add-box" onsubmit={submitTorrent}>
    <div class="nt-add-head">
      <span class="nt-group-title"><Plus size={14} /> {t('Add Magnet Link or .torrent File')}</span>
      <span class="sub">{t('Manual download or engine test (appears in your unified Downloads queue)')}</span>
    </div>
    <div class="nt-add-row">
      <input
        id="nt-add-magnet"
        name="nt_add_magnet"
        type="text"
        spellcheck="false"
        autocomplete="off"
        autocapitalize="off"
        class="nt-magnet-in"
        placeholder="magnet:?xt=urn:btih:…"
        bind:value={addMagnet}
        disabled={adding || !config.enabled}
        oninput={() => { if (addMagnet.trim()) { addFileBase64 = ''; addFileName = ''; } }}
      />
      <label class="v-btn-ghost sm-act nt-file-btn" for="nt-add-file">
        <Upload size={14} />
        <span>{addFileName || t('.torrent File')}</span>
        <input
          bind:this={fileInputEl}
          id="nt-add-file"
          name="nt_add_file"
          type="file"
          accept=".torrent,application/x-bittorrent"
          class="nt-sr-file"
          disabled={adding || !config.enabled}
          onchange={onFilePicked}
        />
      </label>
      <input
        id="nt-add-title"
        name="nt_add_title"
        type="text"
        class="nt-title-in"
        placeholder={t('Optional title')}
        bind:value={addTitle}
        disabled={adding || !config.enabled}
      />
      <button type="submit" class="v-btn sm-act" disabled={adding || !config.enabled || (!addMagnet.trim() && !addFileBase64)}>
        <Plus size={14} /> {adding ? t('Adding…') : t('Add Torrent')}
      </button>
    </div>
  </form>

  <!-- Active Built-In Torrents Table -->
  {#if torrents.length > 0}
    <div class="nt-list-wrap">
      <div class="nt-list-head">
        <span class="nt-group-title"><Activity size={14} /> {t('Built-In Torrents')} ({torrents.length})</span>
        <span class="sub tnum">↓ {fmtRate(stats.download_rate)} · ↑ {fmtRate(stats.upload_rate)}</span>
      </div>
      <div class="nt-table">
        {#each torrents as item (item.info_hash)}
          {@const busy = Boolean(busyHashes[item.info_hash])}
          {@const pct = Math.max(0, Math.min(100, (Number(item.progress) || 0) * 100))}
          <div class="nt-row">
            <div class="nt-row-main">
              <div class="nt-row-top">
                <strong class="nt-row-name" title={item.title || item.name}>{item.title || item.name || item.info_hash.slice(0, 12)}</strong>
                <span class="v-pill {item.vpn_blocked ? 'crimson' : stateTone(item.state)}">{item.vpn_blocked ? t('VPN Guard Locked') : item.state}</span>
                {#if item.private}<span class="v-pill">{t('Private')}</span>{/if}
              </div>
              <div class="nt-bar-wrap">
                <div class="nt-bar-track"><div class="nt-bar-fill" style="width: {pct.toFixed(1)}%"></div></div>
                <span class="nt-meta tnum">
                  {pct.toFixed(1)}% · {fmtBytes(item.done_bytes)} / {fmtBytes(item.total_bytes)} · ↓ {fmtRate(item.download_rate)} · ↑ {fmtRate(item.upload_rate)} · {item.peers} {t('peers')} · {t('Ratio')} {(Number(item.ratio) || 0).toFixed(2)}
                </span>
              </div>
              {#if item.error || item.tracker_error}
                <div class="nt-row-err">{item.error || item.tracker_error}</div>
              {/if}
            </div>
            <div class="nt-row-acts">
              {#if item.state === 'paused' || item.state === 'completed'}
                <button type="button" class="v-btn-ghost sm-act" disabled={busy} onclick={() => torrentAction(item.info_hash, 'resume')} title={t('Resume')} aria-label={t('Resume')}>
                  <Play size={13} />
                </button>
              {:else}
                <button type="button" class="v-btn-ghost sm-act" disabled={busy} onclick={() => torrentAction(item.info_hash, 'pause')} title={t('Pause')} aria-label={t('Pause')}>
                  <Pause size={13} />
                </button>
              {/if}
              <button type="button" class="v-btn-ghost sm-act" disabled={busy} onclick={() => torrentAction(item.info_hash, 'recheck')} title={t('Recheck')} aria-label={t('Recheck')}>
                <CheckCircle2 size={13} />
              </button>
              <button type="button" class="v-btn-ghost sm-act" disabled={busy} onclick={() => removeTorrent(item, false)} title={t('Remove, keep files')} aria-label={t('Remove, keep files')}>
                <ListX size={13} />
              </button>
              <button type="button" class="v-btn-danger sm-act" disabled={busy} onclick={() => removeTorrent(item, true)} title={t('Delete Files')} aria-label={t('Delete Files')}>
                <Trash2 size={13} />
              </button>
            </div>
          </div>
        {/each}
      </div>
    </div>
  {/if}
</section>

<style>
  .nt-card {
    padding: 18px;
    display: flex;
    flex-direction: column;
    gap: 14px;
    border-color: rgba(56, 189, 248, 0.24);
    background: linear-gradient(180deg, rgba(15, 23, 42, 0.88), rgba(10, 16, 30, 0.82));
  }
  .nt-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 14px;
    flex-wrap: wrap;
  }
  .nt-head-left { display: flex; align-items: flex-start; gap: 12px; min-width: 0; flex: 1; }
  .nt-ic {
    width: 36px; height: 36px; border-radius: 10px; flex-shrink: 0;
    display: inline-flex; align-items: center; justify-content: center;
    background: rgba(56, 189, 248, 0.16); color: #7dd3fc;
    border: 1px solid rgba(56, 189, 248, 0.32);
  }
  .nt-title-wrap { min-width: 0; }
  .nt-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .nt-title-row h3 { margin: 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .nt-head-actions { display: flex; align-items: center; gap: 10px; flex-shrink: 0; }
  .nt-enable-wrap { display: inline-flex; align-items: center; gap: 8px; font-size: 0.84rem; font-weight: 600; color: #e2e8f0; cursor: pointer; }

  .nt-vpn {
    display: flex; align-items: center; gap: 8px;
    padding: 9px 12px; border-radius: 9px; font-size: 0.82rem; line-height: 1.35;
  }
  .nt-vpn.ok { background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(52, 211, 153, 0.3); color: #a7f3d0; }
  .nt-vpn.locked { background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(251, 113, 133, 0.32); color: #fecdd3; }
  .nt-vpn.warn { background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(251, 191, 36, 0.3); color: #fde68a; }

  .nt-error {
    padding: 9px 12px; border-radius: 9px; font-size: 0.83rem;
    background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af;
  }

  .nt-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 14px;
  }
  .nt-group {
    display: flex; flex-direction: column; gap: 10px;
    padding: 13px; border-radius: 10px;
    background: rgba(9, 14, 28, 0.56);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .nt-group-title {
    display: inline-flex; align-items: center; gap: 6px;
    font-size: 0.78rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em; color: #94a3b8;
  }
  .nt-toggle-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px;
    padding: 4px 0;
  }
  .nt-lbl { display: block; font-size: 0.86rem; font-weight: 600; color: #f1f5f9; }
  .nt-fields-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  .nt-field { display: flex; flex-direction: column; gap: 4px; font-size: 0.79rem; color: #cbd5e1; }
  .nt-field input {
    height: 34px; padding: 0 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.9); border: 1px solid rgba(148, 163, 184, 0.22);
    color: #f8fafc; font-size: 0.86rem; width: 100%; box-sizing: border-box;
  }
  .nt-field input:focus { outline: none; border-color: rgba(129, 140, 248, 0.65); }

  .nt-save-bar {
    margin-top: auto; padding-top: 8px;
    border-top: 1px solid rgba(148, 163, 184, 0.12);
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
  }

  .nt-add-box {
    display: flex; flex-direction: column; gap: 8px;
    padding: 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .nt-add-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .nt-add-row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  .nt-magnet-in {
    flex: 1 1 260px; height: 34px; padding: 0 10px; border-radius: 8px;
    background: rgba(9, 14, 28, 0.9); border: 1px solid rgba(148, 163, 184, 0.22);
    color: #f8fafc; font-size: 0.85rem;
  }
  .nt-title-in {
    flex: 0 1 160px; height: 34px; padding: 0 10px; border-radius: 8px;
    background: rgba(9, 14, 28, 0.9); border: 1px solid rgba(148, 163, 184, 0.22);
    color: #f8fafc; font-size: 0.85rem;
  }
  .nt-file-btn { position: relative; overflow: hidden; cursor: pointer; max-width: 170px; }
  .nt-file-btn span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .nt-sr-file { position: absolute; width: 1px; height: 1px; opacity: 0; pointer-events: none; }

  .nt-list-wrap { display: flex; flex-direction: column; gap: 8px; }
  .nt-list-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .nt-table {
    display: flex; flex-direction: column;
    border-radius: 10px; overflow: hidden;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(9, 14, 28, 0.65);
  }
  .nt-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px;
    padding: 10px 12px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.1);
  }
  .nt-row:last-child { border-bottom: none; }
  .nt-row-main { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 5px; }
  .nt-row-top { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .nt-row-name { font-size: 0.88rem; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 48ch; }
  .nt-bar-wrap { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .nt-bar-track { flex: 0 0 120px; height: 6px; border-radius: 999px; background: rgba(148, 163, 184, 0.2); overflow: hidden; }
  .nt-bar-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, #38bdf8, #818cf8); transition: width 0.25s ease; }
  .nt-meta { font-size: 0.76rem; color: #94a3b8; }
  .nt-row-err { font-size: 0.76rem; color: #fda4af; }
  .nt-row-acts { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  @media (max-width: 820px) {
    .nt-grid { grid-template-columns: 1fr; }
    .nt-fields-2 { grid-template-columns: 1fr; }
  }
</style>
