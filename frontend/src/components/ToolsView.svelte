<script>
  import { t, tf } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { subscribeEvents } from '../lib/events.js';
  import { Cpu, Plus, Pencil, Trash2, Sparkles, Search } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';
  import ConvertToolbar from './tools/ConvertToolbar.svelte';
  import AppShell from './appshell/AppShell.svelte';
  import { convertMenu } from '../lib/appMenus.js';
  import ConvertOverview from './tools/ConvertOverview.svelte';
  import ConvertJobQueue from './tools/ConvertJobQueue.svelte';
  import ConvertFlowBuilder from './tools/ConvertFlowBuilder.svelte';
  import ProfileSimulator from './tools/ProfileSimulator.svelte';
  import ReadinessHero from './tools/ReadinessHero.svelte';
  import ConvertEasyMode from './tools/ConvertEasyMode.svelte';
  import ConvertInspector from './tools/ConvertInspector.svelte';
  import ConvertProfileModal from './tools/ConvertProfileModal.svelte';
  import GpuWorkersPanel from './tools/GpuWorkersPanel.svelte';
  import SystemDoctorPanel from './tools/SystemDoctorPanel.svelte';
  import {
    baseName, friendlyPresetName as presetTitle, minSizeGateOptions,
    hasBackend as backendAvailable,
  } from './tools/convert.js';

  let { user = null, profiles = [], optimizerInfo = null, doctor = null, initialTab = 'simulator', onNavigate = null, onReloadDoctor, onProfilesChanged, onNotice } = $props();
  let tab = $state('simulator');
  $effect(() => { if (initialTab) tab = initialTab; });

  // Intent Simulator state
  let simProfileId = $state('any');
  let simInput = $state(
    'Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-FraMeSToR | 68.2\n' +
    'Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.H.265-FLUX | 24.5\n' +
    'Dune.Part.Two.2024.2160p.AI.4K.Upscale.HEVC-FAKE | 14.0\n' +
    'Dune.Part.Two.2024.1080p.WEB-DL.HEVC-NTb | 5.4'
  );
  let simVerdicts = $state([]);
  let simCompareRows = $state([]);

  // Media Convert state
  let isOwner = $derived(user?.role === 'owner');
  let libraryFiles = $state([]);
  let otherFoldersHidden = $state(false);
  let mainRootId = $state('');
  let mediaDir = $state('');
  let libFilter = $state('');
  let advFolder = $state('');
  let advHideDerived = $state(true);
  let selectedRel = $state('');
  let pendingInspectPath = $state('');
  let inspectResult = $state(null);

  let selectedAudio = $state({});
  let selectedSubs = $state({});
  let optPreset = $state('1080p-hevc-direct');
  let hwFamily = $state('auto');
  let replaceOriginal = $state(false);
  let transcodes = $state([]);

  // Library folder & file selection state
  let rootFolders = $state([]);
  let selectedFolder = $state('');
  let easyFolderFiles = $state(null);
  let easyFolderLoading = $state(false);
  let pickerQuery = $state('');
  let hideDerivedCopies = $state(true);
  let selectedRelMap = $state({});

  let advFolderFiles = $state(null);
  let advFolderLoading = $state(false);

  let easyFolderSeq = 0;
  async function selectEasyFolder(folderPath) {
    const clean = folderPath || '';
    selectedFolder = clean;
    rulePreview = null;
    confirmBatchReplace = false;
    const mySeq = ++easyFolderSeq;
    if (!clean) {
      easyFolderFiles = null;
      easyFolderLoading = false;
      return;
    }
    easyFolderLoading = true;
    try {
      const res = await fetch(`/api/v1/media/library-browse?path=${encodeURIComponent(clean)}&recursive=1`);
      if (mySeq !== easyFolderSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (mySeq !== easyFolderSeq) return;
        easyFolderFiles = d.files || [];
      } else {
        easyFolderFiles = [];
      }
    } catch {
      if (mySeq === easyFolderSeq) easyFolderFiles = [];
    } finally {
      if (mySeq === easyFolderSeq) easyFolderLoading = false;
    }
  }

  let advFolderSeq = 0;
  async function selectAdvFolder(folderPath) {
    const clean = folderPath || '';
    advFolder = clean;
    const mySeq = ++advFolderSeq;
    if (!clean) {
      advFolderFiles = null;
      advFolderLoading = false;
      return;
    }
    advFolderLoading = true;
    try {
      const res = await fetch(`/api/v1/media/library-browse?path=${encodeURIComponent(clean)}&recursive=1`);
      if (mySeq !== advFolderSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (mySeq !== advFolderSeq) return;
        advFolderFiles = d.files || [];
      } else {
        advFolderFiles = [];
      }
    } catch {
      if (mySeq === advFolderSeq) advFolderFiles = [];
    } finally {
      if (mySeq === advFolderSeq) advFolderLoading = false;
    }
  }

  let mediaLabLoadSeq = 0;
  let transcodeLoadSeq = 0;

  async function loadMediaLab() {
    const labSeq = ++mediaLabLoadSeq;
    const txSeq = ++transcodeLoadSeq;
    try {
      const reqs = [fetch('/api/v1/player/library')];
      if (user?.role === 'owner') {
        reqs.push(fetch('/api/v1/media/transcodes?limit=50'));
        reqs.push(fetch('/api/v1/media/library-browse'));
        reqs.push(fetch('/api/v1/library/roots'));
      }
      const [lRes, tRes, bRes, rRes] = await Promise.all(reqs);
      if (lRes?.ok) {
        const d = await lRes.json();
        const roots = rRes?.ok ? (await rRes.json()).roots || [] : [];
        if (labSeq !== mediaLabLoadSeq) return;
        mediaDir = d.media_dir || '';
        // Conversions name a file by its path inside the main folder, so files of other folders are left out.
        const mainId = roots.find((r) => r.is_main)?.id;
        mainRootId = mainId || '';
        otherFoldersHidden = Object.keys(d.root_labels || {}).length > 1;
        libraryFiles = (d.files || []).filter((f) => !otherFoldersHidden || !f.root_id || f.root_id === mainId);
      }
      if (tRes?.ok) {
        const td = await tRes.json();
        if (txSeq === transcodeLoadSeq) {
          transcodes = td;
        }
      }
      if (bRes?.ok) {
        const b = await bRes.json();
        if (labSeq !== mediaLabLoadSeq) return;
        if (b.media_dir) mediaDir = b.media_dir;
        rootFolders = b.folders || [];
      }
      if (labSeq !== mediaLabLoadSeq) return;
      if (selectedFolder) await selectEasyFolder(selectedFolder);
      if (advFolder) await selectAdvFolder(advFolder);
    } catch {
      onNotice?.(t('Network error loading media library.'));
    }
  }

  async function reloadTranscodes() {
    if (!isOwner) return;
    const seq = ++transcodeLoadSeq;
    try {
      const res = await fetch('/api/v1/media/transcodes?limit=50');
      if (res.ok && seq === transcodeLoadSeq) {
        const data = await res.json();
        if (seq === transcodeLoadSeq) transcodes = data;
      }
    } catch {}
  }

  // Multi-GPU Inventory & Worker Selection
  let gpuInv = $state(null);
  let gpuLoading = $state(false);
  let gpuPolicies = $state({});

  async function loadGPUInventory() {
    if (!isOwner) return;
    gpuLoading = true;
    try {
      const res = await fetch('/api/v1/media/gpus');
      if (res.ok) {
        const d = await res.json();
        gpuInv = d;
        const map = {};
        for (const p of d.policies || []) {
          map[p.device_id] = { enabled: Boolean(p.enabled), max_workers: Number(p.max_workers) || 1 };
        }
        gpuPolicies = map;
      }
    } catch {
      onNotice?.(t('Network error loading GPU inventory.'));
    } finally {
      gpuLoading = false;
    }
  }

  function friendlyPresetName(id) {
    return presetTitle(id, allConvertPresets);
  }

  const hasBackend = (family) => backendAvailable(family, gpuInv);

  let testQueueing = $state(false);
  let confirmBatchReplace = $state(false);
  let convRule = $state({
    enabled: false,
    target_preset: '1080p-hevc-direct',
    min_size_gb: 4,
    skip_already_target: true,
    protect_hdr: true,
    replace_original: false,
  });

  let customPresets = $state([]);
  const allConvertPresets = $derived.by(() => {
    const base = optimizerInfo?.presets || [];
    if (customPresets.length === 0) return base;
    const builtins = base.filter((p) => p.builtin !== false);
    return [...builtins, ...customPresets];
  });

  // Custom Conversion Profile Builder & Dry-Run / 30s Sample Test state
  let cpEditor = $state(null);
  let dryRunBusy = $state(false);
  let dryRunResult = $state(null);
  let dryRunError = $state('');
  let sampleQueueing = $state(false);

  async function reloadConvertPresets() {
    if (!isOwner) return;
    try {
      const res = await fetch('/api/v1/media/presets');
      if (res.ok) {
        const list = await res.json();
        customPresets = (list || []).filter((p) => p.builtin === false);
      }
    } catch {
      // Non-fatal: keep existing presets if a background refresh fails.
    }
  }

  function openNewConvertProfile(cloneFrom = null) {
    cpEditor = { mode: 'create', source: cloneFrom, dryRunFile: selectedRel || firstPreviewMatch?.rel_path || libraryFiles[0]?.rel_path || '' };
  }

  function openEditConvertProfile(p) {
    cpEditor = { mode: 'edit', source: p, dryRunFile: selectedRel || firstPreviewMatch?.rel_path || libraryFiles[0]?.rel_path || '' };
  }

  async function onConvertProfileSaved(data, mode) {
    await reloadConvertPresets();
    convRule.target_preset = data.id;
    optPreset = data.id;
    cpEditor = null;
    onNotice?.(mode === 'edit'
      ? tf('Updated conversion profile “{name}”.', { name: data.name })
      : tf('Created custom conversion profile “{name}”.', { name: data.name }));
    await onProfilesChanged?.();
  }

  let deletingConvertProfileId = $state('');

  async function deleteConvertProfile(p) {
    if (!p?.id || deletingConvertProfileId) return;
    if (!confirm(`${t('Delete this custom conversion profile permanently?')}\n\n${p.name || p.id}`)) return;
    deletingConvertProfileId = p.id;
    try {
      const res = await fetch(`/api/v1/media/presets/${encodeURIComponent(p.id)}`, { method: 'DELETE' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not delete conversion profile.'));
        return;
      }
      await reloadConvertPresets();
      if (convRule.target_preset === p.id) convRule.target_preset = '1080p-hevc-direct';
      if (optPreset === p.id) optPreset = '1080p-hevc-direct';
      onNotice?.(tf('Deleted custom conversion profile “{name}”.', { name: p.name }));
      await onProfilesChanged?.();
    } catch {
      onNotice?.(t('Network error deleting conversion profile.'));
    } finally {
      deletingConvertProfileId = '';
    }
  }

  async function runDryRunPlan(relPath, presetId, tracks = {}) {
    const target = relPath || firstPreviewMatch?.rel_path || libraryFiles[0]?.rel_path;
    if (!target || dryRunBusy) return;
    dryRunBusy = true;
    dryRunResult = null;
    dryRunError = '';
    try {
      const res = await fetch('/api/v1/media/transcodes/dry-run', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          rel_path: target,
          root_id: mainRootId || undefined,
          preset_id: presetId || convRule.target_preset || '1080p-hevc-direct',
          hw: hwFamily || 'auto',
          sample_duration_s: 30,
          ...tracks,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) dryRunResult = d;
      else dryRunError = d.detail || t('Dry-run preview failed.');
    } catch {
      dryRunError = t('Network error running dry-run preview.');
    } finally {
      dryRunBusy = false;
    }
  }

  async function queueSampleTestFile(relPath, presetId, durationSec = 30, tracks = {}) {
    const target = relPath || firstPreviewMatch?.rel_path || libraryFiles[0]?.rel_path;
    if (!target || sampleQueueing) return;
    sampleQueueing = true;
    try {
      const res = await fetch('/api/v1/media/transcodes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          rel_path: target,
          root_id: mainRootId || undefined,
          preset_id: presetId || convRule.target_preset || '1080p-hevc-direct',
          hw: hwFamily || 'auto',
          sample_duration_s: durationSec,
          ...tracks,
          replace_original: false,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Queued {seconds}s review sample for {file} ([Test Sample]). Original is untouched.', { seconds: durationSec, file: baseName(target) }));
        await reloadTranscodes();
      } else {
        onNotice?.(d.detail || t('Could not queue 30s sample test.'));
      }
    } catch {
      onNotice?.(t('Network error queueing sample test.'));
    } finally {
      sampleQueueing = false;
    }
  }

  const totalSavedBytes = $derived.by(() =>
    transcodes.reduce((acc, tc) => {
      // Samples and safe copies add a file; only a replaced original frees space.
      const replaced = tc.replace_original && !(tc.sample_duration_s > 0) && tc.outcome !== 'original_kept';
      if (replaced && tc.state === 'completed' && tc.size_before_bytes > 0 && tc.size_after_bytes > 0 && tc.size_before_bytes > tc.size_after_bytes) {
        return acc + (tc.size_before_bytes - tc.size_after_bytes);
      }
      return acc;
    }, 0)
  );

  const firstPreviewMatch = $derived((rulePreview?.items || []).find((it) => it.matches) || null);

  async function queueSafeTestFile(relPath) {
    const target = relPath || firstPreviewMatch?.rel_path || libraryFiles[0]?.rel_path;
    if (!target || testQueueing) return;
    if (convRule.replace_original) {
      if (!confirm(`${t('Replace Original is enabled. Convert and replace this original file?')}\n\n${baseName(target)}`)) {
        return;
      }
    }
    testQueueing = true;
    try {
      const res = await fetch('/api/v1/media/transcodes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          rel_path: target,
          root_id: mainRootId || undefined,
          preset_id: convRule.target_preset || '1080p-hevc-direct',
          hw: hwFamily || 'auto',
          replace_original: Boolean(convRule.replace_original),
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Queued conversion for {file}.', { file: baseName(target) }));
        await reloadTranscodes();
      } else {
        onNotice?.(d.detail || t('Could not queue conversion.'));
      }
    } catch {
      onNotice?.(t('Network error queueing conversion.'));
    } finally {
      testQueueing = false;
    }
  }

  let ruleLoaded = $state(false);
  let ruleSaving = $state(false);
  let rulePreviewing = $state(false);
  let rulePreview = $state(null);
  let rulePreviewSeq = 0;

  async function loadConvertRule() {
    if (!isOwner) return;
    try {
      const res = await fetch('/api/v1/media/convert-rules');
      if (res.ok) {
        convRule = await res.json();
        ruleLoaded = true;
      } else {
        onNotice?.(t('Could not load conversion quality gate.'));
      }
    } catch {
      onNotice?.(t('Network error loading conversion quality gate.'));
    }
  }

  async function saveConvertRule() {
    if (!ruleLoaded || ruleSaving) return;
    ruleSaving = true;
    try {
      const res = await fetch('/api/v1/media/convert-rules', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(convRule),
      });
      if (res.ok) {
        convRule = await res.json();
        onNotice?.(t('Conversion quality gate saved.'));
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to save conversion gate.'));
      }
    } catch {
      onNotice?.(t('Network error saving conversion gate.'));
    } finally {
      ruleSaving = false;
    }
  }

  async function previewConvertRule() {
    if (rulePreviewing) return;
    const seq = ++rulePreviewSeq;
    const folderAtStart = selectedFolder;
    const presetAtStart = convRule.target_preset;
    rulePreviewing = true;
    rulePreview = null;
    try {
      const payload = { ...convRule };
      if (folderAtStart) payload.folder = folderAtStart;
      const res = await fetch('/api/v1/media/convert-rules/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (seq !== rulePreviewSeq || selectedFolder !== folderAtStart || convRule.target_preset !== presetAtStart) return;
      if (res.ok) {
        const data = await res.json();
        if (seq === rulePreviewSeq && selectedFolder === folderAtStart && convRule.target_preset === presetAtStart) {
          rulePreview = data;
        }
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not preview Smart Filter matches.'));
      }
    } catch {
      if (seq === rulePreviewSeq) onNotice?.(t('Network error previewing Smart Filter matches.'));
    } finally {
      if (seq === rulePreviewSeq) rulePreviewing = false;
    }
  }

  const isConvertApp = $derived(
    tab === 'media' || tab === 'history' || tab === 'library' || tab === 'flows' || tab === 'inspector' || tab === 'gpus' || tab === 'settings'
  );
  const ACTIVE_JOB_STATES = new Set(['queued', 'running', 'paused']);
  const activeConvertJobs = $derived(
    (transcodes || []).filter((j) => ACTIVE_JOB_STATES.has(j.state || j.status)).length
  );
  const historyConvertJobs = $derived(
    (transcodes || []).filter((j) => !ACTIVE_JOB_STATES.has(j.state || j.status)).length
  );
  const historyIssueJobs = $derived(
    (transcodes || []).filter((j) => (j.state || j.status) === 'failed').length
  );

  const headerHwSummary = $derived.by(() => {
    const hw = optimizerInfo?.hardware;
    if (hw && hw.ffmpeg_available === false) return { label: 'FFmpeg Missing', ready: false };
    const rec = hw?.recommended_hw || '';
    const liveGPUs = (gpuInv?.gpus || []).filter((g) => g.available && g.vendor !== 'cpu');
    const backend = rec || liveGPUs[0]?.backend || '';
    const labels = { nvenc: 'NVENC', videotoolbox: 'VideoToolbox', qsv: 'Quick Sync', vaapi: 'VAAPI' };
    if (labels[backend]) {
      const cnt = liveGPUs.length;
      return { label: cnt > 1 ? `${labels[backend]} · ${cnt} GPUs` : labels[backend], ready: true };
    }
    return { label: 'CPU', ready: false };
  });

  $effect(() => {
    if (!isConvertApp) return;
    loadGPUInventory();
    loadConvertRule();
    reloadConvertPresets();
    loadMediaLab();
    if (!isOwner) return;
    const onProgress = (e) => {
      try {
        const d = JSON.parse(e.data).data;
        if (!d?.id) return;
        transcodes = transcodes.map((j) => (j.id === d.id ? { ...j, ...d } : j));
      } catch {}
    };
    const unsubProgress = subscribeEvents(['media.transcode_progress'], onProgress);
    const unsubStatus = subscribeEvents(
      ['media.transcode_queued', 'media.transcode_started', 'media.transcode_completed', 'media.transcode_failed', 'media.transcode_cancelled'],
      reloadTranscodes
    );
    const poll = setInterval(() => { if (!document.hidden) reloadTranscodes(); }, 15000);
    return () => { unsubProgress(); unsubStatus(); clearInterval(poll); };
  });

  let cancellingTranscodeId = $state(0);
  async function cancelTranscode(id) {
    if (cancellingTranscodeId === id) return;
    const ok = await confirmAction({
      title: t('Cancel'),
      message: tf('Cancel signal sent to transcode #{id}.', { id }),
      confirmLabel: t('Cancel'),
      tone: 'danger',
    });
    if (!ok) return;
    cancellingTranscodeId = id;
    try {
      const res = await fetch(`/api/v1/media/transcodes/${id}/cancel`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Cancel signal sent to transcode #{id}.', { id }));
        await reloadTranscodes();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not cancel transcode job.'));
      }
    } catch {
      onNotice?.(t('Network error cancelling transcode job.'));
    } finally {
      cancellingTranscodeId = 0;
    }
  }

  let turningOffConvert = $state(false);
  async function turnOffConvertModule() {
    if (turningOffConvert) return;
    turningOffConvert = true;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ module_media_convert: false }),
      });
      if (res.ok) {
        onNotice?.(t('Media Convert module turned off. Re-enable anytime from Workspace Mode & Tools.'));
        onNavigate?.('home');
      } else {
        onNotice?.(t('Could not save setting.'));
      }
    } catch {
      onNotice?.(t('Network error saving setting.'));
    } finally {
      turningOffConvert = false;
    }
  }

  function handleInspectFromLibrary(relPath) {
    pendingInspectPath = relPath;
    tab = 'inspector';
  }

  function selectConvertTab(next) {
    tab = next;
    if (next === 'gpus') onNavigate?.('convert-gpus');
    else if (next === 'media') onNavigate?.('convert-queue');
  }

  async function handlePickFolderAndOpenLibrary(dir) {
    await selectEasyFolder(dir);
    tab = 'library';
  }

  function handleSelectMatchingAndOpenLibrary() {
    const matched = (rulePreview?.items || []).filter((it) => it.matches && it.rel_path);
    if (matched.length > 0) {
      const next = {};
      for (const it of matched) next[it.rel_path] = true;
      selectedRelMap = next;
    }
    tab = 'library';
  }
</script>

{#snippet readinessHero()}
  <ReadinessHero
    {optimizerInfo}
    {gpuInv}
    {gpuLoading}
    {totalSavedBytes}
    onRedetect={loadGPUInventory}
  />
{/snippet}

{#if isConvertApp}
  <AppShell
    name={t('Media Convert')}
    icon={Cpu}
    accent="245, 158, 11"
    menu={convertMenu({ activeJobs: activeConvertJobs, historyCount: historyConvertJobs, historyIssues: historyIssueJobs, libraryCount: libraryFiles.length })}
    active={tab}
    onSelect={selectConvertTab}
    onBack={() => onNavigate?.('home')}
  >
    {#snippet toolbar()}
      <ConvertToolbar {totalSavedBytes} hwLabel={headerHwSummary.label} hwReady={headerHwSummary.ready} onOpenGpus={() => selectConvertTab('gpus')} />
    {/snippet}

    <div class="cv-body">
      {#if !isOwner}
        <div class="v-card"><p class="sec-sub">{t('Media inspection and GPU transcoding are restricted to the server owner.')}</p></div>
      {:else if tab === 'media'}
        <ConvertOverview
          {transcodes}
          {libraryFiles}
          {rootFolders}
          {optimizerInfo}
          {gpuInv}
          {gpuLoading}
          {totalSavedBytes}
          {customPresets}
          bind:convRule
          bind:optPreset
          bind:rulePreview
          {rulePreviewing}
          {sampleQueueing}
          {testQueueing}
          {friendlyPresetName}
          onReloadTranscodes={reloadTranscodes}
          onCancelTranscode={cancelTranscode}
          onRedetectGPUs={loadGPUInventory}
          onSelectTab={(next) => (tab = next)}
          onPickFolderAndOpenLibrary={handlePickFolderAndOpenLibrary}
          onSelectMatchingAndOpenLibrary={handleSelectMatchingAndOpenLibrary}
          onPreviewRule={previewConvertRule}
          onQueueSample={queueSampleTestFile}
          onQueueSafeTest={queueSafeTestFile}
          onNewProfile={openNewConvertProfile}
          onEditProfile={openEditConvertProfile}
          onDeleteProfile={deleteConvertProfile}
        />

      {:else if tab === 'history'}
        <ConvertJobQueue
          mode="history"
          {transcodes}
          presetName={friendlyPresetName}
          onReload={reloadTranscodes}
          onCancel={cancelTranscode}
          onInspectFile={handleInspectFromLibrary}
        />

      {:else if tab === 'library'}
        {#if otherFoldersHidden}
          <p class="sec-sub">{t('Only files in your main library folder can be converted. Files in your other library folders are not listed here.')}</p>
        {/if}
        <ConvertEasyMode
          {mediaDir}
          {mainRootId}
          {libraryFiles}
          {rootFolders}
          {selectedFolder}
          {easyFolderFiles}
          {easyFolderLoading}
          {advFolderFiles}
          bind:pickerQuery
          bind:hideDerivedCopies
          bind:selectedRelMap
          bind:confirmBatchReplace
          bind:convRule
          bind:hwFamily
          bind:optPreset
          bind:rulePreview
          bind:dryRunResult
          {customPresets}
          {allConvertPresets}
          {gpuInv}
          {dryRunBusy}
          {dryRunError}
          {sampleQueueing}
          {testQueueing}
          {rulePreviewing}
          {friendlyPresetName}
          {loadMediaLab}
          {selectEasyFolder}
          {reloadTranscodes}
          {runDryRunPlan}
          {queueSampleTestFile}
          {queueSafeTestFile}
          {openNewConvertProfile}
          {previewConvertRule}
          onInspectFile={handleInspectFromLibrary}
          onOpenQueue={() => (tab = 'media')}
          {onNotice}
        />

      {:else if tab === 'flows'}
        <ConvertFlowBuilder allPresets={allConvertPresets} {onNotice} />

      {:else if tab === 'inspector'}
        <ConvertInspector
          {mediaDir}
          {mainRootId}
          {libraryFiles}
          {advFolder}
          {advFolderFiles}
          {advFolderLoading}
          bind:libFilter
          bind:advHideDerived
          bind:selectedRel
          bind:inspectResult
          bind:selectedAudio
          bind:selectedSubs
          bind:optPreset
          bind:hwFamily
          bind:replaceOriginal
          bind:dryRunResult
          autoInspectPath={pendingInspectPath}
          {optimizerInfo}
          {allConvertPresets}
          {gpuInv}
          {dryRunBusy}
          {dryRunError}
          {sampleQueueing}
          {friendlyPresetName}
          {loadMediaLab}
          {selectAdvFolder}
          {reloadTranscodes}
          {runDryRunPlan}
          {queueSampleTestFile}
          {openNewConvertProfile}
          {openEditConvertProfile}
          {deleteConvertProfile}
          onAutoInspectConsumed={() => (pendingInspectPath = '')}
          onOpenQueue={() => (tab = 'media')}
          {onNotice}
        />

      {:else if tab === 'gpus'}
        <GpuWorkersPanel {isOwner} bind:gpuInv bind:gpuPolicies {gpuLoading} hero={readinessHero} {onNotice} />

      {:else if tab === 'settings'}
        <div class="cv-set-grid">
          <section class="v-card cv-set-card">
            <div class="cv-set-head">
              <div>
                <h3>{t('Default Quality Gate & Encoder')}</h3>
                <p class="sec-sub">{t('Defaults used by Smart Filter and batch conversions.')}</p>
              </div>
              <div class="cv-set-head-acts">
                <button type="button" class="v-btn-ghost xs-b" disabled={rulePreviewing} onclick={() => { previewConvertRule(); tab = 'media'; }}>
                  <Search size={12} /> {t('Preview')}
                </button>
                <button type="button" class="v-btn xs-b" disabled={ruleSaving || !ruleLoaded} onclick={saveConvertRule}>
                  <Sparkles size={12} /> {ruleSaving ? t('Saving…') : t('Save Defaults')}
                </button>
              </div>
            </div>

            <div class="cv-set-form">
              <div class="v-field">
                <label class="v-field-label" for="cv-set-preset">{t('Default Preset')}</label>
                <select id="cv-set-preset" name="cv_set_preset" class="v-input" bind:value={convRule.target_preset}>
                  {#each allConvertPresets as pr (pr.id)}
                    <option value={pr.id}>{pr.name}</option>
                  {/each}
                </select>
              </div>
              <div class="v-field">
                <label class="v-field-label" for="cv-set-hw">{t('Preferred Encoder')}</label>
                <select id="cv-set-hw" name="cv_set_hw" class="v-input" bind:value={hwFamily}>
                  <option value="auto">{t('Auto (Best Working GPU)')}</option>
                  <option value="videotoolbox" disabled={!hasBackend('videotoolbox')}>Apple VideoToolbox</option>
                  <option value="nvenc" disabled={!hasBackend('nvenc')}>NVIDIA NVENC</option>
                  <option value="qsv" disabled={!hasBackend('qsv')}>Intel QuickSync</option>
                  <option value="vaapi" disabled={!hasBackend('vaapi')}>Linux VAAPI</option>
                  <option value="software">{t('Software CPU (x264/x265)')}</option>
                </select>
              </div>
              <div class="v-field">
                <label class="v-field-label" for="cv-set-min-gb">{t('Skip Files Under')}</label>
                <NumericSelect id="cv-set-min-gb" name="cv_set_min_gb" bind:value={convRule.min_size_gb} options={minSizeGateOptions} min={0} max={500} unit="GB" />
              </div>
            </div>

            <div class="cv-set-checks">
              <label class="rule-chk">
                <input id="cv-set-skip-target" name="cv_set_skip_target" type="checkbox" bind:checked={convRule.skip_already_target} />
                <span>{t('Skip files already in target codec')}</span>
              </label>
              <label class="rule-chk">
                <input id="cv-set-protect-hdr" name="cv_set_protect_hdr" type="checkbox" bind:checked={convRule.protect_hdr} />
                <span>{t('Protect HDR10 & Dolby Vision from 8-bit presets')}</span>
              </label>
            </div>
          </section>

          <section class="v-card cv-set-card">
            <div class="cv-set-head">
              <div>
                <h3>{t('Custom Profiles')}</h3>
                <p class="sec-sub">{t('Reusable FFmpeg targets available across Queue, Library, and Flows.')}</p>
              </div>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => openNewConvertProfile(null)}>
                <Plus size={12} /> {t('New Custom Profile')}
              </button>
            </div>
            {#if customPresets.length === 0}
              <p class="sec-sub">{t('No custom profiles yet. Click New Custom Profile to create one.')}</p>
            {:else}
              <div class="cv-cp-list">
                {#each customPresets as cp (cp.id)}
                  <div class="cv-cp-row">
                    <div class="cv-cp-info">
                      <strong>{cp.name}</strong>
                      <span class="tnum">{cp.video_codec.toUpperCase()} · {cp.container.toUpperCase()}{cp.max_height ? ` · ${cp.max_height}p` : ''}{cp.quality ? ` · Q${cp.quality}` : ''}</span>
                    </div>
                    <div class="cv-cp-acts">
                      <button type="button" class="v-btn-ghost xs-b" onclick={() => openEditConvertProfile(cp)}>
                        <Pencil size={12} /> {t('Edit')}
                      </button>
                      <button type="button" class="v-btn-ghost xs-b cv-danger" aria-label={t('Delete custom profile')} title={t('Delete custom profile')} disabled={deletingConvertProfileId === cp.id} onclick={() => deleteConvertProfile(cp)}>
                        <Trash2 size={12} />
                      </button>
                    </div>
                  </div>
                {/each}
              </div>
            {/if}
          </section>

          <section class="v-card cv-set-card">
            <h3>{t('Module Control')}</h3>
            <p class="sec-sub">{t('Disable Media Convert from your workspace navigation when unused. You can re-enable it anytime in Settings.')}</p>
            <div class="cv-set-acts">
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (tab = 'flows')}>{t('Open Visual Flow Studio')}</button>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (tab = 'gpus')}>{t('Configure GPU & Workers')}</button>
              <button type="button" class="v-btn-ghost xs-b cv-danger" disabled={turningOffConvert} onclick={turnOffConvertModule}>
                {t('Turn Off Media Convert Module')}
              </button>
            </div>
          </section>
        </div>
      {/if}
    </div>
  </AppShell>
{:else}
  <div class="v-page-head">
    <div>
      <h2>{t(tab === 'simulator' ? 'Quality Profiles' : 'System Doctor')}</h2>
      <p>{t(tab === 'simulator' ? 'Choose which releases Vibarr prefers and see how each one is scored.' : 'Checks the database, your folders and free disk space.')}</p>
    </div>
  </div>

  {#if tab === 'simulator'}
    <ProfileSimulator
      {profiles}
      {isOwner}
      bind:simProfileId
      bind:simInput
      bind:simVerdicts
      bind:simCompareRows
      {onProfilesChanged}
      {onNotice}
    />
  {:else}
    <SystemDoctorPanel {doctor} {isOwner} {onNavigate} {onReloadDoctor} {onNotice} />
  {/if}
{/if}

{#if cpEditor}
  <ConvertProfileModal
    mode={cpEditor.mode}
    source={cpEditor.source}
    dryRunFile={cpEditor.dryRunFile}
    {libraryFiles}
    {mainRootId}
    {hwFamily}
    {gpuInv}
    onClose={() => (cpEditor = null)}
    onSaved={onConvertProfileSaved}
  />
{/if}

<style>
  .cv-body {
    padding: 16px 20px 32px;
    width: 100%;
    min-width: 0;
  }
  .sec-sub { margin: 3px 0 0; color: var(--muted); font-size: 0.8rem; line-height: 1.45; }
  .xs-b { height: 28px; padding: 0 10px; font-size: 0.74rem; }

  .cv-set-grid { display: flex; flex-direction: column; gap: 14px; max-width: 980px; }
  .cv-set-card { display: flex; flex-direction: column; gap: 12px; padding: 15px 17px; }
  .cv-set-card h3 { margin: 0; font-size: 0.94rem; font-weight: 700; color: #f8fafc; }
  .cv-set-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap; }
  .cv-set-head-acts { display: flex; gap: 8px; flex-wrap: wrap; }
  .cv-set-form { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .cv-set-checks { display: flex; gap: 18px; flex-wrap: wrap; }
  .rule-chk { display: inline-flex; align-items: center; gap: 7px; font-size: 0.79rem; color: #cbd5e1; cursor: pointer; }
  .cv-cp-list { display: flex; flex-direction: column; gap: 7px; }
  .cv-cp-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 9px 12px; border-radius: 9px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .cv-cp-info { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .cv-cp-info strong { font-size: 0.83rem; color: #f8fafc; }
  .cv-cp-info span { font-size: 0.72rem; color: #94a3b8; }
  .cv-cp-acts { display: flex; gap: 6px; }
  .cv-set-acts { display: flex; flex-wrap: wrap; gap: 8px; }
  .cv-danger { border-color: rgba(244, 63, 94, 0.35); color: #fda4af; }

  @media (max-width: 720px) {
    .cv-body { padding: 12px 12px 24px; }
  }
</style>
