<script>
  import { t, tf } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { onMount } from 'svelte';
  import { registerUnsaved } from '../lib/unsavedGuard.js';
  import {
    ArrowLeft, FolderOpen, HardDrive, Link2, AlertTriangle,
    CheckCircle2, Save, FileInput, RefreshCw, Plus, Trash2, ArrowRight, Sparkles, Route
  } from '@lucide/svelte';
  import FolderPicker from './FolderPicker.svelte';
  import PathBrowserModal from './PathBrowserModal.svelte';
  import LibraryFoldersPanel from './LibraryFoldersPanel.svelte';


  let { workspaceProfile = null, downloadClients = [], onBack, onOpenImport, onNotice } = $props();

  const usingBuiltInOnly = $derived(
    (downloadClients || []).every((c) => c.kind === 'vibarr_usenet' || c.kind === 'vibarr_torrent')
  );
  let showRemotePathMaps = $state(false);

  let savedMedia = $state('/data/media');
  let savedStaging = $state('/data/staging');
  let mediaDir = $state('/data/media');
  let stagingDir = $state('/data/staging');
  let diskFloorGB = $state(10);

  let autoImportEnabled = $state(true);
  let savingAutoImport = $state(false);
  let pathMaps = $state([]);
  let selectedPreset = $state('custom');
  let defaultMedia = $state('/data/media');
  let defaultStaging = $state('/data/staging');
  let newRemote = $state('');
  let newLocal = $state('');
  let browseLocalOpen = $state(false);

  const REMOTE_PATH_PRESETS = [
    { id: 'custom', label: 'Custom Remote Path…', remote: '' },
    { id: 'trash-usenet', label: 'Unified Container Stack — Usenet (/data/usenet)', remote: '/data/usenet' },
    { id: 'trash-torrents', label: 'Unified Container Stack — Torrents (/data/torrents)', remote: '/data/torrents' },
    { id: 'downloads-root', label: 'Shared Downloads Folder (/downloads)', remote: '/downloads' },
  ];

  function applyPathPreset(presetId) {
    selectedPreset = presetId;
    mapError = '';
    const hit = REMOTE_PATH_PRESETS.find((p) => p.id === presetId);
    if (hit && hit.remote) {
      newRemote = hit.remote;
      testPath = `${hit.remote}/Movie.2026.2160p/Movie.mkv`;
      if (pathMaps.some((m) => normalizeSlash(m.remote) === normalizeSlash(hit.remote))) {
        mapError = tf('A mapping for {path} already exists — remove it first or pick a different path.', { path: hit.remote });
      }
    }
  }
  let mapError = $state('');
  let loadError = $state('');
  let settingsLoaded = $state(false);
  let savingMaps = $state(false);
  let removingIdx = $state(-1);
  let testPath = $state('/downloads/complete/Movie.2026.2160p/Movie.mkv');

  let folderHints = $state(null);
  // In a container only mapped folders are offered; elsewhere this install's own default comes first.
  const withDefault = (list, dflt) => [...new Set([...(folderHints?.in_container || !dflt ? [] : [dflt]), ...(list || [])])];
  const mediaPresets = $derived(withDefault(folderHints?.media, defaultMedia));
  const stagingPresets = $derived(withDefault(folderHints?.staging, defaultStaging));
  const noMountedFolders = $derived(!!folderHints?.in_container && (folderHints.mounts || []).length === 0);
  const lockedMounts = $derived((folderHints?.mounts || []).filter((m) => !m.writable));

  async function loadFolderHints() {
    try {
      const res = await fetch('/api/v1/system/path/suggestions');
      if (res.ok) folderHints = await res.json();
    } catch {}
  }

  let mediaCheck = $state(null);
  let stagingCheck = $state(null);
  let checking = $state(false);
  let saving = $state(false);
  let pathDiag = $state(null);
  let diagLoading = $state(false);

  const dirty = $derived(mediaDir.trim() !== savedMedia || stagingDir.trim() !== savedStaging);
  const canSave = $derived(
    settingsLoaded && dirty && !saving &&
    !(mediaCheck?.path === mediaDir.trim() && mediaCheck?.status === 'error') &&
    !(stagingCheck?.path === stagingDir.trim() && stagingCheck?.status === 'error')
  );

  function normalizeSlash(p) {
    let s = (p || '').trim().replace(/\\/g, '/');
    if (s.startsWith('//?/')) s = s.slice(4);
    const isUNC = s.startsWith('//');
    s = s.replace(/\/+$/, '');
    return isUNC ? '//' + s.replace(/^\/+/, '') : s;
  }

  function applyPathMapsPreview(raw, maps) {
    const trimmed = (raw || '').trim();
    if (!trimmed || !maps?.length) return trimmed;
    let slashRaw = trimmed.replace(/\\/g, '/');
    if (slashRaw.startsWith('//?/')) slashRaw = slashRaw.slice(4);
    let bestLen = -1;
    let bestLocal = '';
    let bestRest = '';
    for (const m of maps) {
      const rem = normalizeSlash(m.remote);
      const loc = normalizeSlash(m.local);
      if (!rem || !loc) continue;
      const winCase = rem.startsWith('//') || /^[a-zA-Z]:\//.test(rem + '/');
      const cand = winCase ? slashRaw : trimmed;
      const matchExact = winCase ? cand.toLowerCase() === rem.toLowerCase() : cand === rem;
      const matchPrefix = winCase
        ? cand.toLowerCase().startsWith((rem + '/').toLowerCase())
        : cand.startsWith(rem + '/');
      if (matchExact && rem.length > bestLen) {
        bestLen = rem.length;
        bestLocal = loc;
        bestRest = '';
      } else if (matchPrefix && rem.length > bestLen) {
        bestLen = rem.length;
        bestLocal = loc;
        bestRest = cand.slice(rem.length + 1);
      }
    }
    if (bestLen < 0) return trimmed;
    return bestRest ? `${bestLocal}/${bestRest}` : bestLocal;
  }

  const mappedPreview = $derived(applyPathMapsPreview(testPath, pathMaps));
  const previewInsideStaging = $derived.by(() => {
    const m = normalizeSlash(mappedPreview);
    const s = normalizeSlash(stagingDir);
    if (!m || !s) return false;
    return m === s || m.startsWith(s + '/');
  });

  function diskPct(check) {
    if (!check || !check.total_disk_gb || check.total_disk_gb <= 0) return 0;
    const used = Math.max(0, check.total_disk_gb - (check.free_disk_gb || 0));
    return Math.min(100, Math.round((used / check.total_disk_gb) * 100));
  }

  function diskTone(check) {
    if (!check) return 'ok';
    const free = check.free_disk_gb || 0;
    if (free < diskFloorGB) return 'err';
    if (free < diskFloorGB * 2) return 'warn';
    return 'ok';
  }

  async function loadSettings() {
    loadError = '';
    try {
      const res = await fetch('/api/v1/settings');
      if (res.ok) {
        const s = await res.json();
        defaultMedia = s.media_dir_default || '/data/media';
        defaultStaging = s.staging_dir_default || '/data/staging';
        savedMedia = s.media_dir || defaultMedia;
        savedStaging = s.staging_dir || defaultStaging;
        mediaDir = savedMedia;
        stagingDir = savedStaging;
        diskFloorGB = Number(s.disk_floor_gb ?? 10);
        autoImportEnabled = s.auto_import_enabled !== false;
        pathMaps = Array.isArray(s.remote_path_maps) ? s.remote_path_maps : [];
        if (!newLocal) newLocal = savedStaging;
        settingsLoaded = true;
      } else {
        const d = await res.json().catch(() => ({}));
        loadError = d.detail || tf('Unable to load storage settings (HTTP {status}).', { status: res.status });
        return;
      }
    } catch {
      loadError = t('Network error loading root folders and path mappings.');
      return;
    }
    await validateBoth();
  }

  let validateSeq = 0;

  async function validateBoth(mPathOverride = null, sPathOverride = null) {
    const seq = ++validateSeq;
    checking = true;
    try {
      const mPath = (mPathOverride ?? mediaDir).trim();
      const sPath = (sPathOverride ?? stagingDir).trim();
      const [mRes, sRes] = await Promise.all([
        fetch('/api/v1/system/path/validate', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ path: mPath, create_if_missing: false }),
        }),
        fetch('/api/v1/system/path/validate', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ path: sPath, pair_with: mPath, create_if_missing: false }),
        }),
      ]);
      if (seq !== validateSeq) return;
      const [mData, sData] = await Promise.all([
        mRes.json().catch(() => ({})),
        sRes.json().catch(() => ({})),
      ]);
      if (seq !== validateSeq) return;
      if (mRes.ok) {
        mediaCheck = { ...mData, path: mPath };
      } else {
        mediaCheck = { status: 'error', path: mPath, detail: mData.detail || t('Media root path validation failed.') };
        onNotice?.(mediaCheck.detail);
      }
      if (sRes.ok) {
        stagingCheck = { ...sData, path: sPath };
      } else {
        stagingCheck = { status: 'error', path: sPath, detail: sData.detail || t('Staging root path validation failed.') };
        onNotice?.(stagingCheck.detail);
      }
    } catch {
      if (seq === validateSeq) {
        mediaCheck = { status: 'error', path: mediaDir.trim(), detail: t('Network error checking folder paths.') };
        stagingCheck = { status: 'error', path: stagingDir.trim(), detail: t('Network error checking folder paths.') };
        onNotice?.(t('Network error checking folder paths.'));
      }
    } finally {
      if (seq === validateSeq) {
        checking = false;
      }
    }
  }

  let libraryReload = $state(0);

  async function saveRoots(e) {
    e.preventDefault();
    if (!settingsLoaded || !canSave) return;
    const mPath = mediaDir.trim();
    const sPath = stagingDir.trim();
    saving = true;
    try {
      // Re-validate the exact snapshot being saved if it was edited since the last check.
      if (mediaCheck?.path !== mPath || stagingCheck?.path !== sPath) {
        await validateBoth(mPath, sPath);
        if (mediaCheck?.path !== mPath || mediaCheck?.status === 'error' || stagingCheck?.path !== sPath || stagingCheck?.status === 'error') {
          onNotice?.(t('Fix the highlighted path error before saving root folders.'));
          return;
        }
      }
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ media_dir: mPath, staging_dir: sPath }),
      });
      if (res.ok) {
        savedMedia = mPath;
        savedStaging = sPath;
        libraryReload += 1;
        onNotice?.(t('Root folders saved and verified.'));
        await validateBoth();
      } else {
        const err = await res.json().catch(() => ({}));
        onNotice?.(err.detail || t('Failed to save root folders.'));
      }
    } catch {
      onNotice?.(t('Network error saving root folders.'));
    } finally {
      saving = false;
    }
  }

  async function toggleAutoImport(nextVal) {
    if (savingAutoImport) return;
    const prev = autoImportEnabled;
    autoImportEnabled = nextVal;
    savingAutoImport = true;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ auto_import_enabled: Boolean(nextVal) }),
      });
      if (res.ok) {
        const updated = await res.json();
        autoImportEnabled = updated.auto_import_enabled !== false;
        onNotice?.(autoImportEnabled ? t('Auto-import enabled during disk sweeps.') : t('Auto-import paused (manual Import Now still available).'));
      } else {
        autoImportEnabled = prev;
        const err = await res.json().catch(() => ({}));
        onNotice?.(err.detail || t('Failed to update auto-import setting.'));
      }
    } catch {
      autoImportEnabled = prev;
      onNotice?.(t('Network error updating auto-import.'));
    } finally {
      savingAutoImport = false;
    }
  }

  async function savePathMaps(nextMaps, okMsg) {
    savingMaps = true;
    mapError = '';
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ remote_path_maps: nextMaps }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        mapError = data.detail || t('Invalid path mapping.');
        return false;
      }
      pathMaps = Array.isArray(data.remote_path_maps) ? data.remote_path_maps : nextMaps;
      if (Array.isArray(data.warnings) && data.warnings.length > 0) {
        onNotice?.(data.warnings[0]);
      } else {
        onNotice?.(okMsg);
      }
      return true;
    } catch (err) {
      mapError = err?.message || t('Network error saving path mappings.');
      return false;
    } finally {
      savingMaps = false;
    }
  }

  async function addPathMap(e) {
    e.preventDefault();
    if (savingMaps) return;
    if (!settingsLoaded) {
      mapError = t('Wait for storage settings to load before editing path mappings.');
      return;
    }
    const rem = newRemote.trim();
    const loc = newLocal.trim();
    if (!rem || !loc) {
      mapError = t('Enter both a Remote Container Path and a Local Host Path.');
      return;
    }
    if (pathMaps.some((m) => normalizeSlash(m.remote) === normalizeSlash(rem))) {
      mapError = tf('A mapping for {path} already exists.', { path: rem });
      return;
    }
    if (pathMaps.length >= 10) {
      mapError = t('Maximum 10 remote path mappings allowed.');
      return;
    }
    const ok = await savePathMaps([...pathMaps, { remote: rem, local: loc }], t('Docker / NAS path mapping added.'));
    if (ok) {
      newRemote = '';
      newLocal = '';
      selectedPreset = 'custom';
    }
  }

  async function removePathMap(idx) {
    const target = pathMaps[idx];
    if (!settingsLoaded || !target || savingMaps) return;
    const ok = await confirmAction({
      title: t('Remove Remote Path Mapping'),
      message: tf('Remove remote path mapping “{from} → {to}”?', { from: target.remote, to: target.local }),
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    removingIdx = idx;
    try {
      const next = pathMaps.filter((_, i) => i !== idx);
      await savePathMaps(next, t('Path mapping removed.'));
    } finally {
      removingIdx = -1;
    }
  }

  async function diagnoseClientPaths(silent = false) {
    if (diagLoading) return;
    diagLoading = true;
    try {
      const res = await fetch('/api/v1/downloads/path-diagnostics');
      if (res.ok) {
        pathDiag = await res.json();
      } else if (!silent) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || tf('Client path check failed (HTTP {status}).', { status: res.status }));
      }
    } catch {
      if (!silent) onNotice?.(t('Network error querying download client paths.'));
    } finally {
      diagLoading = false;
    }
  }

  async function applySuggestedMapping(suggestion) {
    if (!settingsLoaded || !suggestion?.remote || !suggestion?.local || savingMaps) return;
    if (pathMaps.some((m) => normalizeSlash(m.remote) === normalizeSlash(suggestion.remote))) {
      onNotice?.(tf('A mapping for {path} already exists.', { path: suggestion.remote }));
      return;
    }
    const ok = await savePathMaps([...pathMaps, { remote: suggestion.remote, local: suggestion.local }], tf('Mapped {from} → {to}.', { from: suggestion.remote, to: suggestion.local }));
    if (ok) await diagnoseClientPaths(true);
  }

  function diagStatusLabel(st) {
    const map = {
      ok: 'Ready to Import',
      unmapped_missing: 'Needs Mapping',
      mapped_missing: 'Mapped Path Missing',
      staging_missing: 'Staging Missing',
      outside_staging: 'Outside Staging',
      relative: 'Relative Path',
      client_error: 'Client Error',
    };
    return t(map[st] || st);
  }

  onMount(() => {
    loadFolderHints();
    loadSettings().then(() => diagnoseClientPaths(true));
    return registerUnsaved(() => dirty);
  });
</script>

<div class="rf-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><FolderOpen size={14} class="c-ic" /> {t('Sources & Folders')} <span class="c-sep">›</span> <strong>{t('Root Folders & Paths')}</strong></span>
    </div>
    <div class="rf-top-acts">
      <button type="button" class="v-btn-ghost sm-b" onclick={() => validateBoth()} disabled={checking}>
        <RefreshCw size={13} /> {checking ? 'Checking…' : 'Re-Check Paths'}
      </button>
      {#if onOpenImport}
        <button type="button" class="v-btn-ghost sm-b" onclick={onOpenImport}>
          <FileInput size={13} /> Scan Local Media
        </button>
      {/if}
    </div>
  </div>

  {#if loadError}
    <section class="v-card err-load-card" role="alert">
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost sm-b" onclick={loadSettings}>Retry</button>
    </section>
  {/if}

  <!-- Hardlink Pairing Banner -->
  {#if stagingCheck?.hardlink_ok === true}
    <div class="pair-banner ok" role="status">
      <Link2 size={17} />
      <div>
        <strong>Same Filesystem — Instant Zero-Copy Hardlinks Active</strong>
        <span>{stagingCheck.hardlink_message || 'Downloads move from staging into your library instantly without doubling disk I/O.'}</span>
      </div>
    </div>
  {:else if stagingCheck?.hardlink_ok === false}
    <div class="pair-banner warn" role="status">
      <AlertTriangle size={17} />
      <div>
        <strong>Hardlink Check Warning — Copy Fallback Active</strong>
        <span>{stagingCheck.hardlink_message || 'Place both Staging and Media folders under one shared mount (e.g. /data/staging and /data/media) for instant atomic hardlinks.'}</span>
      </div>
    </div>
  {/if}

  {#if noMountedFolders}
    <div class="pair-banner warn" role="status">
      <AlertTriangle size={17} />
      <div>
        <strong>{t('No folders from your server are mapped into this container yet')}</strong>
        <span>{t('Vibarr runs in Docker, so it only sees folders you map into the container. Add a path in your Docker or Unraid settings (for example your media share → /data), restart the container, then choose a folder inside it here. Anything saved inside the container itself is erased when it is updated.')}</span>
      </div>
    </div>
  {:else if folderHints?.in_container && (folderHints.mounts || []).length}
    <p class="mount-line">
      {t('Folders mapped into this container:')}
      {#each folderHints.mounts as m (m.path)}
        <span class="mount-item"><code>{m.path}</code>{#if m.total_gb > 0}<span class="tnum"> {Number(m.free_gb).toFixed(0)} {t('GB free')}</span>{/if}{#if !m.writable}<span class="mount-ro">· {t('read-only for Vibarr')}</span>{/if}</span>
      {/each}
    </p>
    {#if lockedMounts.length}
      <div class="pair-banner warn" role="status">
        <AlertTriangle size={17} />
        <div>
          <strong>{t('Vibarr cannot write to a mapped folder')}</strong>
          <span>{tf('Vibarr runs as user {id}. On your server, give that user write access to the folder, or set PUID and PGID to the owner of the folder, then restart the container.', { id: folderHints.run_as || '?' })}</span>
        </div>
      </div>
    {/if}
  {/if}

  <form class="rf-stack" onsubmit={saveRoots}>
    <!-- Media Root Card -->
    <section class="v-card">
      <div class="rf-card-head">
        <div class="rf-title">
          <HardDrive size={16} class="c-ic" />
          <div>
            <h3>Media Library Root</h3>
            <p class="sub">{t('Where your movies, TV shows, sports and creator videos are kept.')}</p>
          </div>
        </div>
        {#if mediaCheck?.total_disk_gb > 0}
          <span class="v-pill tnum" class:emerald={diskTone(mediaCheck) === 'ok'} class:amber={diskTone(mediaCheck) === 'warn'} class:crimson={diskTone(mediaCheck) === 'err'}>
            {Number(mediaCheck.free_disk_gb ?? 0).toFixed(1)} {t('GB free /')} {Number(mediaCheck.total_disk_gb ?? 0).toFixed(0)} GB
          </span>
        {/if}
      </div>

      <FolderPicker
        label="Media Library Path"
        inputId="roots-media-dir"
        inputName="media_dir"
        placeholder={defaultMedia}
        bind:value={mediaDir}
      />
      {#if mediaPresets.length}
      <div class="qp-chips">
        <span class="qp-lbl">Quick Presets:</span>
        {#each mediaPresets as qp (qp)}
          <button type="button" class="qp-chip" class:active={mediaDir === qp} aria-pressed={mediaDir === qp} onclick={() => { mediaDir = qp; validateBoth(); }}>{qp}</button>
        {/each}
      </div>
      {/if}

      {#if mediaCheck?.total_disk_gb > 0}
        <div class="gauge-row">
          <div class="gauge-track" role="meter" aria-label={t('Media root disk usage')} aria-valuemin="0" aria-valuemax="100" aria-valuenow={diskPct(mediaCheck)}>
            <div class="gauge-fill {diskTone(mediaCheck)}" style="width: {diskPct(mediaCheck)}%;"></div>
          </div>
          <span class="gauge-lbl tnum">{diskPct(mediaCheck)}{t('% used · Low-disk brake floor:')} {diskFloorGB} GB</span>
        </div>
      {/if}
    </section>

    <!-- Staging Root Card -->
    <section class="v-card">
      <div class="rf-card-head">
        <div class="rf-title">
          <CheckCircle2 size={16} class="c-ic" />
          <div>
            <h3>{t('Staging Root')}</h3>
            <p class="sub">{t('Where downloads land and are unpacked before they move into your library. A fast disk (SSD) helps.')}</p>
          </div>
        </div>
        {#if stagingCheck?.total_disk_gb > 0}
          <span class="v-pill tnum" class:emerald={diskTone(stagingCheck) === 'ok'} class:amber={diskTone(stagingCheck) === 'warn'} class:crimson={diskTone(stagingCheck) === 'err'}>
            {Number(stagingCheck.free_disk_gb ?? 0).toFixed(1)} {t('GB free /')} {Number(stagingCheck.total_disk_gb ?? 0).toFixed(0)} GB
          </span>
        {/if}
      </div>

      <FolderPicker
        label="Staging / Downloads Path"
        inputId="roots-staging-dir"
        inputName="staging_dir"
        placeholder={defaultStaging}
        pairWith={mediaDir}
        bind:value={stagingDir}
      />
      {#if stagingPresets.length}
      <div class="qp-chips">
        <span class="qp-lbl">Quick Presets:</span>
        {#each stagingPresets as qp (qp)}
          <button type="button" class="qp-chip" class:active={stagingDir === qp} aria-pressed={stagingDir === qp} onclick={() => { stagingDir = qp; validateBoth(); }}>{qp}</button>
        {/each}
      </div>
      {/if}

      {#if stagingCheck?.total_disk_gb > 0}
        <div class="gauge-row">
          <div class="gauge-track" role="meter" aria-label={t('Staging root disk usage')} aria-valuemin="0" aria-valuemax="100" aria-valuenow={diskPct(stagingCheck)}>
            <div class="gauge-fill {diskTone(stagingCheck)}" style="width: {diskPct(stagingCheck)}%;"></div>
          </div>
          <span class="gauge-lbl tnum">{diskPct(stagingCheck)}{t('% used · Paired against Media Library Root')}</span>
        </div>
      {/if}
    </section>

    <div class="rf-foot">
      <button type="submit" class="v-btn" disabled={!canSave}>
        <Save size={15} /> {saving ? 'Saving…' : dirty ? 'Save Root Folders' : 'Saved'}
      </button>
    </div>
  </form>

  <LibraryFoldersPanel reloadKey={libraryReload} {onNotice} />

  <!-- Auto-Import & Docker / NAS Remote Path Mappings Card -->
  <section class="v-card map-card">
    <div class="rf-card-head">
      <div class="rf-title">
        <Route size={16} class="c-ic" />
        <div>
          <h3>Auto-Import &amp; Docker / NAS Remote Path Mappings</h3>
          <p class="sub">Translate container or remote download-client paths (e.g. <code>/downloads/complete</code>) into your host Staging path so automatic hardlink imports work cleanly across Docker, Unraid, and TrueNAS.</p>
        </div>
      </div>
      <span class="v-pill tnum" class:emerald={autoImportEnabled} class:amber={!autoImportEnabled}>
        <Sparkles size={11} /> {autoImportEnabled ? 'Auto-Import On' : 'Auto-Import Paused'}
      </span>
    </div>

    <div class="auto-row">
      <div>
        <strong>Auto-Import Completed Downloads</strong>
        <p class="sub">Poll connected clients during scheduled disk sweeps and hardlink verified video payloads into your Media Library.</p>
      </div>
      <label class="v-switch">
        <input
          id="roots-auto-import"
          name="roots_auto_import"
          type="checkbox"
          aria-label={t('Auto-import completed downloads')}
          checked={autoImportEnabled}
          disabled={savingAutoImport}
          onchange={(e) => toggleAutoImport(e.currentTarget.checked)}
        />
        <span class="v-switch-track"></span>
      </label>
    </div>

    <div class="map-divider"></div>

    {#if usingBuiltInOnly && pathMaps.length === 0 && !showRemotePathMaps}
      <div class="map-guide-bar" style="border-color: rgba(34, 197, 94, 0.35); background: rgba(34, 197, 94, 0.08);">
        <div class="map-guide-copy">
          <strong style="color:#bbf7d0;">{t('No Remote Path Mappings Needed (Vibarr Built-In Downloader)')}</strong>
          <span>{t('Vibarr downloads directly into your Staging folder')} (<code>{stagingDir}</code>), {t('so automatic hardlink imports work out of the box with zero Docker/NAS path translation.')}</span>
        </div>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => (showRemotePathMaps = true)}>
          {t('Configure External Path Maps…')}
        </button>
      </div>
    {:else}
    <!-- Step 0: Plain-English explainer + Live Client Auto-Detect -->
    <div class="map-guide-bar">
      <div class="map-guide-copy">
        <strong>Do you need a path mapping?</strong>
        <span>Only if another container or NAS mount reports a different folder name (like <code>/downloads</code>) than what Vibarr sees on this machine (<code>{stagingDir}</code>).</span>
      </div>
      <button type="button" class="v-btn-ghost sm-b" disabled={diagLoading} onclick={() => diagnoseClientPaths(false)}>
        <RefreshCw size={13} class={diagLoading ? 'spin' : ''} /> {diagLoading ? 'Checking…' : 'Check Connected Clients'}
      </button>
    </div>

    {#if pathDiag && ((pathDiag.clients || []).length > 0 || pathDiag.hardlink)}
      <div class="preview-box diag-box">
        <div class="preview-head">
          <span class="map-lbl">CONNECTED CLIENT PATH STATUS</span>
          <span class="map-note">Live check against your enabled download clients</span>
        </div>
        {#if pathDiag?.hardlink}
          {@const hl = pathDiag.hardlink}
          <div class="diag-row hl-row" class:diag-ok={hl.ok} class:diag-warn={!hl.ok}>
            <div class="diag-main">
              <div class="diag-top">
                {#if hl.ok}<CheckCircle2 size={15} class="hl-ok-ic" />{:else}<AlertTriangle size={15} class="hl-warn-ic" />{/if}
                <strong>Staging → Media Hardlinks</strong>
                <span class="v-pill" class:emerald={hl.ok} class:amber={!hl.ok}>
                  {hl.ok ? 'Hardlinks Working' : hl.checked ? 'Copies Only' : 'Not Checked'}
                </span>
              </div>
              <div class="map-note">{hl.reason}</div>
              {#if hl.hint}<div class="map-note hl-hint">{hl.hint}</div>{/if}
            </div>
          </div>
        {/if}
        {#if (pathDiag.clients || []).length > 0}
          <div class="diag-list">
            {#each pathDiag.clients as cl (cl.client_id)}
              <div class="diag-row" class:diag-ok={cl.status === 'ok'} class:diag-warn={cl.status !== 'ok'}>
                <div class="diag-main">
                  <div class="diag-top">
                    <strong>{cl.client_name}</strong>
                    <span class="v-pill slate">{String(cl.kind || 'client').toUpperCase()}</span>
                    <span class="v-pill" class:emerald={cl.status === 'ok'} class:amber={cl.status !== 'ok' && cl.status !== 'client_error'} class:coral={cl.status === 'client_error'}>
                      {diagStatusLabel(cl.status)}
                    </span>
                  </div>
                  {#if cl.reported_dir}
                    <div class="diag-paths mono">
                      <span>Client reports: <code>{cl.reported_dir}</code></span>
                      {#if cl.mapped_dir && cl.mapped_dir !== cl.reported_dir}
                        <span>→ <code>{cl.mapped_dir}</code></span>
                      {/if}
                    </div>
                  {/if}
                  <div class="map-note">{cl.detail}</div>
                </div>
                {#if cl.suggestion}
                  <button
                    type="button"
                    class="v-btn sm-b"
                    disabled={savingMaps}
                    onclick={() => applySuggestedMapping(cl.suggestion)}
                  >
                    <Plus size={13} /> Apply Suggested Mapping
                  </button>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {/if}

    <div class="map-list-head">
      <span class="v-kicker">{t('ACTIVE PATH MAPPINGS (')}{pathMaps.length} / 10)</span>
      <span class="map-note">Most specific folder matches first · Root <code>/</code> is blocked for safety</span>
    </div>

    {#if pathMaps.length === 0}
      <div class="map-empty">
        No remote path mappings yet. If your download clients run on this same machine with matching folder paths, you can leave this empty.
      </div>
    {:else}
      <div class="map-list">
        {#each pathMaps as pm, i (`${i}:${pm.remote}:${pm.local}`)}
          <div class="map-row">
            <div class="map-pair">
              <span class="map-chip remote mono">{pm.remote}</span>
              <ArrowRight size={14} class="map-arr" />
              <span class="map-chip local mono">{pm.local}</span>
            </div>
            <button
              type="button"
              class="v-btn-ghost sm-b danger-b"
              disabled={savingMaps}
              onclick={() => removePathMap(i)}
              aria-label="Remove mapping for {pm.remote}"
            >
              <Trash2 size={13} /> {removingIdx === i ? 'Removing…' : 'Remove'}
            </button>
          </div>
        {/each}
      </div>
    {/if}

    <!-- Symmetrical Guided Add-Mapping Card -->
    <form class="map-builder" onsubmit={addPathMap}>
      <div class="map-builder-top">
        <div>
          <span class="map-lbl">ADD A PATH MAPPING</span>
          <p class="map-note" style="margin:2px 0 0;">Pick a common Docker preset or type your own folder pair below.</p>
        </div>
        <div class="preset-inline">
          <label class="preset-lbl" for="roots-map-preset">Quick Preset</label>
          <select
            id="roots-map-preset"
            name="roots_map_preset"
            class="v-input preset-select"
            value={selectedPreset}
            onchange={(e) => applyPathPreset(e.currentTarget.value)}
          >
            {#each REMOTE_PATH_PRESETS as preset (preset.id)}
              <option value={preset.id}>{t(preset.label)}</option>
            {/each}
          </select>
        </div>
      </div>

      <div class="map-pair-grid">
        <div class="map-col">
          <div class="map-col-head">
            <label class="map-lbl" for="roots-map-new-remote"><span class="step-dot">1</span> Folder Your Download Client Reports</label>
          </div>
          <input
            id="roots-map-new-remote"
            name="roots_map_new_remote"
            class="v-input mono map-ctrl"
            type="text"
            placeholder="/downloads/complete"
            bind:value={newRemote}
          />
          <span class="map-help">Exact path reported by the remote container or mount point.</span>
        </div>

        <div class="map-arrow-col" aria-hidden="true">
          <span class="map-arrow-badge"><ArrowRight size={16} /></span>
        </div>

        <div class="map-col">
          <div class="map-col-head">
            <label class="map-lbl" for="roots-map-new-local"><span class="step-dot">2</span> Same Folder on This Machine</label>
            {#if stagingDir}
              <button type="button" class="qp-chip" onclick={() => (newLocal = stagingDir)}>Use Staging Path</button>
            {/if}
          </div>
          <div class="map-local-row">
            <input
              id="roots-map-new-local"
              name="roots_map_new_local"
              class="v-input mono map-ctrl"
              type="text"
              placeholder={stagingDir}
              bind:value={newLocal}
            />
            <button type="button" class="v-btn-ghost map-browse-btn" aria-label={t('Browse server folders for the local host path')} onclick={() => (browseLocalOpen = true)}>
              <FolderOpen size={14} /> {t('Browse…')}
            </button>
          </div>
          <span class="map-help">Host folder mounted to that remote path (must be inside your Staging Root).</span>
        </div>
      </div>

      {#if browseLocalOpen}
        <PathBrowserModal
          idPrefix="roots-map-local-browse"
          title="Same Folder on This Machine (Local Host Path)"
          initialPath={newLocal || stagingDir}
          onSelect={(p) => { newLocal = p; }}
          onClose={() => (browseLocalOpen = false)}
        />
      {/if}

      <div class="map-builder-foot">
        <div class="map-rule-preview">
          {#if newRemote.trim() && newLocal.trim()}
            <span>Rule preview:</span>
            <code class="mono">{newRemote.trim()}</code>
            <ArrowRight size={12} />
            <code class="mono local-code">{newLocal.trim()}</code>
          {:else}
            <span>Enter both folders above, then click Add Mapping.</span>
          {/if}
        </div>
        <button type="submit" class="v-btn map-add-btn" disabled={savingMaps || pathMaps.length >= 10 || !newRemote.trim() || !newLocal.trim()}>
          <Plus size={14} /> {savingMaps ? 'Saving…' : 'Add Mapping'}
        </button>
      </div>
    </form>

    {#if mapError}
      <div class="map-err" role="alert"><AlertTriangle size={14} /> {mapError}</div>
    {/if}

    <!-- Collapsible Live Path-Map Preview Tester (open automatically once mappings exist) -->
    <details class="preview-fold" open={pathMaps.length > 0}>
      <summary class="preview-fold-sum">
        <span class="map-lbl">TEST A SAMPLE DOWNLOAD PATH</span>
        <span class="v-pill" class:emerald={previewInsideStaging} class:slate={pathMaps.length === 0 && !previewInsideStaging} class:amber={pathMaps.length > 0 && !previewInsideStaging}>
          {previewInsideStaging ? 'Inside Staging · Ready to Import' : pathMaps.length === 0 ? 'Add a mapping to test translation' : 'Outside Staging · Would Be Rejected'}
        </span>
      </summary>
      <div class="preview-fold-body">
        <label class="map-note" for="roots-map-test-path">Paste any file path reported by your download client to verify where Vibarr will look for it:</label>
        <input
          id="roots-map-test-path"
          name="roots_map_test_path"
          class="v-input mono"
          type="text"
          placeholder="/downloads/complete/Release/movie.mkv"
          bind:value={testPath}
        />
        <div class="preview-out">
          <span class="preview-k">Vibarr will read:</span>
          <code class="mono">{mappedPreview || '—'}</code>
        </div>
      </div>
    </details>
    {/if}
  </section>
</div>

<style>
  .rf-wrap { width: 100%; display: flex; flex-direction: column; gap: 16px; }
  .rf-top-acts { display: flex; gap: 8px; flex-wrap: wrap; }

  .pair-banner {
    display: flex; align-items: flex-start; gap: 12px; padding: 13px 15px; border-radius: 11px;
    border: 1px solid var(--stroke);
  }
  .pair-banner.ok { background: rgba(34, 197, 94, 0.11); border-color: rgba(34, 197, 94, 0.35); color: #86efac; }
  .pair-banner.warn { background: rgba(245, 158, 11, 0.11); border-color: rgba(245, 158, 11, 0.35); color: #fcd34d; }
  .pair-banner strong { display: block; font-size: 0.86rem; }
  .pair-banner span { display: block; font-size: 0.78rem; opacity: 0.9; margin-top: 2px; }

  .rf-stack { display: flex; flex-direction: column; gap: 16px; }
  .rf-card-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; margin-bottom: 14px; }
  .rf-title { display: flex; align-items: flex-start; gap: 10px; }
  .rf-title h3 { margin: 0; font-size: 0.96rem; }
  .sub { margin: 3px 0 0; font-size: 0.79rem; color: var(--muted); }

  .gauge-row { margin-top: 14px; display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
  .gauge-track { flex: 1; min-width: 180px; height: 7px; border-radius: 99px; background: rgba(148, 163, 184, 0.14); overflow: hidden; }
  .gauge-fill { height: 100%; border-radius: 99px; transition: width 0.25s ease; }
  .gauge-fill.ok { background: linear-gradient(90deg, #6366f1, #22c55e); }
  .gauge-fill.warn { background: linear-gradient(90deg, #f59e0b, #fbbf24); }
  .gauge-fill.err { background: linear-gradient(90deg, #ef4444, #f97316); }
  .gauge-lbl { font-size: 0.76rem; color: var(--muted); }
  .rf-foot { display: flex; justify-content: flex-end; }

  .map-card { display: flex; flex-direction: column; gap: 14px; }
  .auto-row {
    display: flex; justify-content: space-between; align-items: center; gap: 16px;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(99, 102, 241, 0.14);
  }
  .auto-row strong { font-size: 0.88rem; color: var(--text); }
  .map-divider { height: 1px; background: var(--stroke); }
  .map-list-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .map-note { font-size: 0.75rem; color: var(--muted); }
  .map-empty {
    padding: 14px 16px; border-radius: 10px;
    border: 1px dashed rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.35);
    font-size: 0.8rem; color: var(--muted);
  }
  .map-list { display: flex; flex-direction: column; gap: 8px; }
  .map-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 9px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(99, 102, 241, 0.16);
  }
  .map-pair { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; }
  .map-chip {
    padding: 3px 9px; border-radius: 7px; font-size: 0.78rem;
    background: rgba(99, 102, 241, 0.14); border: 1px solid rgba(99, 102, 241, 0.28); color: #c7d2fe;
    word-break: break-all;
  }
  .map-chip.local {
    background: rgba(34, 197, 94, 0.12); border-color: rgba(34, 197, 94, 0.28); color: #86efac;
  }
  :global(.map-arr) { color: var(--dim); flex-shrink: 0; }
  .danger-b:hover { border-color: rgba(244, 63, 94, 0.5); color: #fda4af; }

  .map-guide-bar {
    display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(99, 102, 241, 0.08); border: 1px solid rgba(99, 102, 241, 0.22);
  }
  .map-guide-copy { display: flex; flex-direction: column; gap: 3px; flex: 1; min-width: 220px; }
  .map-guide-copy strong { font-size: 0.84rem; color: #e0e7ff; }
  .map-guide-copy span { font-size: 0.78rem; color: var(--muted); line-height: 1.45; }
  .map-guide-copy code { color: #c7d2fe; background: rgba(15, 23, 42, 0.65); padding: 1px 5px; border-radius: 5px; }

  .map-builder {
    display: flex; flex-direction: column; gap: 14px;
    padding: 15px 16px; border-radius: 12px;
    background: rgba(10, 15, 28, 0.66); border: 1px solid rgba(99, 102, 241, 0.22);
  }
  .map-builder-top {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding-bottom: 12px; border-bottom: 1px solid rgba(148, 163, 184, 0.12);
  }
  .preset-inline { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .preset-lbl { font-size: 0.74rem; font-weight: 600; color: var(--muted); white-space: nowrap; }
  .preset-select { width: auto; min-width: 260px; max-width: 100%; height: 36px; font-size: 0.8rem; }

  .map-pair-grid {
    display: grid; grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr); gap: 14px; align-items: start;
  }
  .map-col { display: flex; flex-direction: column; gap: 6px; min-width: 0; }
  .map-col-head {
    display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap;
    min-height: 26px;
  }
  .step-dot {
    display: inline-flex; align-items: center; justify-content: center;
    width: 18px; height: 18px; border-radius: 999px; margin-right: 5px;
    background: rgba(99, 102, 241, 0.25); border: 1px solid rgba(129, 140, 248, 0.5);
    color: #c7d2fe; font-size: 0.68rem; font-weight: 700; vertical-align: middle;
  }
  .map-ctrl { height: 40px; width: 100%; }
  .map-help { font-size: 0.75rem; color: var(--muted); line-height: 1.4; }
  .map-arrow-col {
    display: flex; align-items: center; justify-content: center;
    padding-top: 32px; /* aligns arrow badge vertically with the 40px inputs */
  }
  .map-arrow-badge {
    display: inline-flex; align-items: center; justify-content: center;
    width: 34px; height: 34px; border-radius: 999px;
    background: rgba(99, 102, 241, 0.16); border: 1px solid rgba(99, 102, 241, 0.34); color: #a5b4fc;
  }
  .map-builder-foot {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding-top: 12px; border-top: 1px solid rgba(148, 163, 184, 0.12);
  }
  .map-rule-preview {
    display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap;
    font-size: 0.78rem; color: var(--muted); min-width: 0;
  }
  .map-rule-preview code {
    padding: 2px 7px; border-radius: 6px; font-size: 0.76rem;
    background: rgba(99, 102, 241, 0.14); color: #c7d2fe; word-break: break-all;
  }
  .map-rule-preview code.local-code { background: rgba(34, 197, 94, 0.13); color: #86efac; }

  @media (max-width: 820px) {
    .map-pair-grid { grid-template-columns: 1fr; gap: 10px; }
    .map-arrow-col { padding-top: 0; transform: rotate(90deg); }
    .preset-select { min-width: 0; width: 100%; }
  }
  .map-lbl { font-size: 0.72rem; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase; color: var(--muted); }
  .map-add-btn { height: 38px; white-space: nowrap; }
  .map-err {
    display: flex; align-items: center; gap: 8px; padding: 9px 12px; border-radius: 9px;
    background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.8rem;
  }

  .preview-fold {
    border-radius: 11px; background: rgba(10, 15, 28, 0.55); border: 1px solid rgba(99, 102, 241, 0.18);
  }
  .preview-fold-sum {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 11px 14px; cursor: pointer; list-style: none;
  }
  .preview-fold-sum::-webkit-details-marker { display: none; }
  .preview-fold-body {
    display: flex; flex-direction: column; gap: 8px;
    padding: 0 14px 13px; border-top: 1px solid rgba(148, 163, 184, 0.1); padding-top: 10px;
  }

  .preview-box {
    display: flex; flex-direction: column; gap: 8px;
    padding: 13px 14px; border-radius: 11px;
    background: rgba(10, 15, 28, 0.62); border: 1px solid rgba(99, 102, 241, 0.18);
  }
  .preview-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .preview-out {
    display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap;
    font-size: 0.8rem; color: var(--muted);
  }
  .preview-k { font-weight: 600; }
  .preview-out code { color: #e2e8f0; word-break: break-all; }
  .diag-list { display: flex; flex-direction: column; gap: 8px; margin-top: 6px; }
  .hl-row { margin-top: 8px; }
  .hl-row :global(.hl-ok-ic) { color: #34d399; }
  .hl-row :global(.hl-warn-ic) { color: #fbbf24; }
  .hl-hint { color: #fde68a; }
  .diag-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 12px; border-radius: 9px; background: rgba(15, 23, 42, 0.7); border: 1px solid var(--stroke);
  }
  .diag-row.diag-ok { border-color: rgba(16, 185, 129, 0.3); }
  .diag-row.diag-warn { border-color: rgba(245, 158, 11, 0.32); }
  .diag-main { display: flex; flex-direction: column; gap: 4px; min-width: 0; flex: 1; }
  .diag-top { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; font-size: 0.86rem; }
  .diag-paths { font-size: 0.78rem; color: #cbd5e1; display: flex; gap: 6px; flex-wrap: wrap; word-break: break-all; }
  .mount-line { margin: 0; font-size: 0.8rem; color: var(--muted); display: flex; flex-wrap: wrap; gap: 6px; align-items: baseline; }
  .mount-line code { font-size: 0.78rem; }
  .mount-item { display: inline-flex; gap: 5px; align-items: baseline; padding: 1px 8px; border: 1px solid var(--stroke); border-radius: 999px; }
  .mount-ro { color: #fbbf24; }
  .qp-chips { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-top: 8px; }
  .qp-lbl { font-size: 0.72rem; color: var(--muted); font-weight: 600; }
  .qp-chip {
    padding: 3px 9px; border-radius: 999px; font-size: 0.72rem; font-weight: 600; font-family: ui-monospace, monospace;
    cursor: pointer; background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.22); color: #cbd5e1;
  }
  .qp-chip:hover, .qp-chip.active { background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .err-load-card {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    border-color: rgba(239, 68, 68, 0.45) !important; background: rgba(239, 68, 68, 0.1) !important;
    color: #fca5a5; font-size: 0.85rem;
  }
  @media (max-width: 480px) {
    .crumb-left { flex-wrap: wrap; min-width: 0; }
    .sm-b, .qp-chip { min-height: 44px; padding: 0 12px; display: inline-flex; align-items: center; }
  }
  .map-local-row { display: flex; gap: 8px; align-items: center; }
  .map-local-row input { flex: 1 1 auto; min-width: 0; }
  .map-browse-btn { height: 40px; padding: 0 12px; flex-shrink: 0; display: inline-flex; align-items: center; gap: 5px; white-space: nowrap; }
</style>
