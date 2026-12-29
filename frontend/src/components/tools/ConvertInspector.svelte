<script>
  import { onDestroy } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import {
    RefreshCw, Film, FolderOpen, X, Search, CheckCircle2, SlidersHorizontal, Pencil, Trash2,
    Cpu, Plus, Zap, Sparkles, Info, AlertTriangle, Volume2, Subtitles, ChevronLeft, ChevronRight,
  } from '@lucide/svelte';
  import LibraryFolderModal from '../LibraryFolderModal.svelte';
  import {
    baseName, parentDir, isDerivedCopy, fmtSize, fmtDur,
    presetCodecSupport as codecSupport, hasBackend as backendAvailable,
    outputContainer, streamSelection, subFitsContainer, tickAudio, tickedAudio, tickedSubs,
  } from './convert.js';

  let {
    mediaDir = '',
    mainRootId = '',
    libraryFiles = [],
    advFolder = '',
    advFolderFiles = null,
    advFolderLoading = false,
    libFilter = $bindable(),
    advHideDerived = $bindable(),
    selectedRel = $bindable(),
    inspectResult = $bindable(),
    selectedAudio = $bindable(),
    selectedSubs = $bindable(),
    optPreset = $bindable(),
    hwFamily = $bindable(),
    replaceOriginal = $bindable(),
    dryRunResult = $bindable(),
    autoInspectPath = '',
    optimizerInfo = null,
    allConvertPresets = [],
    gpuInv = null,
    dryRunBusy = false,
    dryRunError = '',
    sampleQueueing = false,
    friendlyPresetName,
    loadMediaLab,
    selectAdvFolder,
    reloadTranscodes,
    runDryRunPlan,
    queueSampleTestFile,
    openNewConvertProfile,
    openEditConvertProfile,
    deleteConvertProfile,
    onAutoInspectConsumed = null,
    onOpenQueue = null,
    onNotice,
  } = $props();

  let advBrowseOpen = $state(false);
  let inspecting = $state(false);
  let confirmReplace = $state(false);
  let queueing = $state(false);
  let libPage = $state(1);
  const LIB_PAGE_SIZE = 15;

  const presetCodecSupport = (codec) => codecSupport(codec, gpuInv);
  const hasBackend = (family) => backendAvailable(family, gpuInv);

  const activeAdvSource = $derived(advFolder ? (advFolderFiles ?? []) : libraryFiles);
  const advDerivedCount = $derived(activeAdvSource.filter((f) => isDerivedCopy(f)).length);
  const advBaseFiles = $derived(advHideDerived ? activeAdvSource.filter((f) => !isDerivedCopy(f)) : activeAdvSource);
  let filteredLib = $derived.by(() => {
    const q = libFilter.trim().toLowerCase();
    return advBaseFiles.filter((f) => {
      if (!q) return true;
      return String(f.rel_path || '').toLowerCase().includes(q);
    });
  });
  const libTotalPages = $derived(Math.max(1, Math.ceil(filteredLib.length / LIB_PAGE_SIZE)));
  $effect(() => {
    if (libPage > libTotalPages) libPage = libTotalPages;
  });
  const pagedLib = $derived(filteredLib.slice((libPage - 1) * LIB_PAGE_SIZE, libPage * LIB_PAGE_SIZE));

  $effect(() => {
    if (autoInspectPath) {
      const target = autoInspectPath;
      onAutoInspectConsumed?.();
      inspectFile(target);
    }
  });

  let isHDRSource = $derived(Boolean(inspectResult?.video?.[0]?.hdr));
  let isDVP5 = $derived(inspectResult?.video?.[0]?.hdr === 'DV' && inspectResult?.video?.[0]?.dv_profile === 5);

  // selectedAudio and selectedSubs hold only the ticks the user changed.
  const activePreset = $derived(allConvertPresets.find((p) => p.id === optPreset));
  const outContainer = $derived(outputContainer(activePreset, selectedRel));
  const selection = $derived(streamSelection({
    audio: inspectResult?.audio,
    subtitles: inspectResult?.subtitles,
    selectedAudio,
    selectedSubs,
    preset: activePreset,
    relPath: selectedRel,
  }));
  // The size tells the server which version of the file these track numbers belong to.
  const trackRequest = $derived({ ...selection.body, expected_size_bytes: inspectResult?.size_bytes || undefined });
  const audioOn = $derived(new Set(tickedAudio(inspectResult?.audio, selectedAudio, activePreset).map((a) => a.index)));
  const subsOn = $derived(new Set(tickedSubs(inspectResult?.subtitles, selectedSubs, activePreset, outContainer).map((s) => s.index)));
  // Without the file's tracks and the profile on screen, nobody has seen what would be kept.
  const canConvert = $derived(Boolean(selectedRel && inspectResult && activePreset && !inspecting && !selection.blocked));

  function verdictBadge(v) {
    switch (v) {
      case 'direct_play': return { cls: 'st-green', text: 'Direct-Play Ready' };
      case 'remux': return { cls: 'st-amber', text: 'Remux Recommended' };
      case 'transcode_audio': return { cls: 'st-amber', text: 'Audio Transcode Candidate' };
      default: return { cls: 'st-red', text: 'Video Transcode Candidate' };
    }
  }

  let inspectSeq = 0;
  let confirmReplaceTimer = null;

  onDestroy(() => {
    clearTimeout(confirmReplaceTimer);
  });

  async function inspectFile(relPath) {
    const seq = ++inspectSeq;
    selectedRel = relPath;
    inspecting = true;
    inspectResult = null;
    selectedAudio = {};
    selectedSubs = {};
    confirmReplace = false;
    clearTimeout(confirmReplaceTimer);
    try {
      const res = await fetch('/api/v1/media/inspect', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ rel_path: relPath, root_id: mainRootId || undefined }),
      });
      if (seq !== inspectSeq || selectedRel !== relPath) return;
      const d = await res.json().catch(() => ({}));
      if (seq !== inspectSeq || selectedRel !== relPath) return;
      if (!res.ok) {
        onNotice?.(t(d.detail || 'Could not inspect media file.'));
        return;
      }
      inspectResult = d;
      if (d.video?.[0]?.hdr && optPreset === '1080p-h264-compat') {
        optPreset = '1080p-hevc-direct';
      }
    } catch {
      if (seq === inspectSeq) onNotice?.(t('Network error inspecting media file.'));
    } finally {
      if (seq === inspectSeq) inspecting = false;
    }
  }

  async function startTranscode() {
    if (!canConvert || queueing) return;
    if (replaceOriginal && !confirmReplace) {
      confirmReplace = true;
      clearTimeout(confirmReplaceTimer);
      confirmReplaceTimer = setTimeout(() => (confirmReplace = false), 5000);
      return;
    }
    queueing = true;
    confirmReplace = false;
    clearTimeout(confirmReplaceTimer);
    try {
      const res = await fetch('/api/v1/media/transcodes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          rel_path: selectedRel,
          root_id: mainRootId || undefined,
          preset_id: optPreset,
          hw: hwFamily,
          ...trackRequest,
          replace_original: replaceOriginal,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        const warnText = d.warnings?.length ? ` (${d.warnings[0]})` : '';
        onNotice?.(tf('Conversion queued: {file} ({profile})', { file: selectedRel, profile: t(friendlyPresetName(optPreset)) }) + warnText);
        // The finished file numbers its tracks anew.
        if (replaceOriginal) inspectResult = null;
        await reloadTranscodes();
        onOpenQueue?.();
      } else {
        onNotice?.(t(d.detail || 'Failed to queue transcode.'));
      }
    } catch {
      onNotice?.(t('Network error queueing transcode.'));
    } finally {
      queueing = false;
    }
  }
</script>

<div class="lab-grid">
  <!-- Left: Library Picker -->
  <section class="v-card picker-card">
    <div class="card-head">
      <div>
        <p class="v-kicker">{t('MEDIA LIBRARY')}</p>
        <h3 class="sec-title">{t('Select File to Inspect')}</h3>
      </div>
      <button type="button" class="v-btn-ghost xs-b" aria-label={t('Refresh')} title={t('Refresh')} onclick={loadMediaLab}><RefreshCw size={13} /></button>
    </div>
    <div class="adv-folder-row">
      <button type="button" class="v-btn-ghost xs-b adv-browse-btn" onclick={() => (advBrowseOpen = true)}>
        <FolderOpen size={13} /> {advFolder || t('Browse Folder…')}
      </button>
      {#if advFolder}
        <button type="button" class="icon-mini" aria-label={t('Clear folder filter')} title={t('Clear folder filter')} onclick={() => selectAdvFolder('')}>
          <X size={12} />
        </button>
      {/if}
    </div>
    <div class="search-wrap">
      <Search size={14} class="s-ic" />
      <input id="toolsview-input-extra-3" name="lib_filter" aria-label={t('Filter library files')} class="v-input s-in" type="search" placeholder={tf('Filter files in {folder}…', { folder: advFolder || mediaDir || 'media_dir' })} bind:value={libFilter} />
    </div>
    {#if advDerivedCount > 0}
      <label class="rule-chk adv-hide-chk">
        <input id="adv-hide-derived" name="adv_hide_derived" type="checkbox" bind:checked={advHideDerived} />
        <span>{t('Hide converted copies & samples')} ({advDerivedCount})</span>
      </label>
    {/if}
    {#if advFolderLoading}
      <div class="empty-mini">
        <RefreshCw size={20} class="spin" />
        <p>{t('Scanning selected folder…')}</p>
      </div>
    {:else if filteredLib.length === 0}
      <div class="empty-mini">
        <Film size={24} />
        <p>{t('No playable video files found in')} <code>{mediaDir || '/data/media'}</code>.</p>
      </div>
    {:else}
      <div class="lib-list">
        {#each pagedLib as f (f.rel_path)}
          <button type="button" class="lib-row" class:active={selectedRel === f.rel_path} aria-pressed={selectedRel === f.rel_path} onclick={() => inspectFile(f.rel_path)}>
            <div class="lr-info">
              <strong title={f.rel_path}>{f.name}</strong>
              <span class="tnum">{parentDir(f.rel_path) ? `${parentDir(f.rel_path)} · ` : ''}{fmtSize(f.size_bytes)}</span>
            </div>
            <span class="ext-tag">{f.ext.toUpperCase()}</span>
          </button>
        {/each}
      </div>
      {#if libTotalPages > 1}
        <div class="lib-pager tnum">
          <span>{(libPage - 1) * LIB_PAGE_SIZE + 1}–{Math.min(filteredLib.length, libPage * LIB_PAGE_SIZE)} / {filteredLib.length}</span>
          <div class="lib-pg-btns">
            <button type="button" class="icon-mini" disabled={libPage <= 1} onclick={() => (libPage = Math.max(1, libPage - 1))} aria-label={t('Previous')}>
              <ChevronLeft size={12} />
            </button>
            <button type="button" class="icon-mini" disabled={libPage >= libTotalPages} onclick={() => (libPage = Math.min(libTotalPages, libPage + 1))} aria-label={t('Next')}>
              <ChevronRight size={12} />
            </button>
          </div>
        </div>
      {/if}
    {/if}
  </section>

  <!-- Right: Stream Inspector + GPU Presets -->
  <div class="lab-right">
    <section class="v-card form-stack">
      <div class="card-head">
        <div>
          <p class="v-kicker">{t('STREAM INSPECTOR')}</p>
          <h3 class="sec-title">{selectedRel || t('Select a file on the left to inspect')}</h3>
        </div>
        {#if optimizerInfo?.hardware}
          <span class="hw-pill">
            <Cpu size={13} /> {optimizerInfo.hardware.recommended_hw.toUpperCase()} · {(optimizerInfo.hardware.working_encoders || optimizerInfo.hardware.encoders || []).slice(0, 2).join(', ') || 'CPU'}
          </span>
        {/if}
      </div>

      {#if inspecting}
        <p class="sec-sub">{t('Running hardened ffprobe stream inspection…')}</p>
      {:else if inspectResult}
        {@const vb = verdictBadge(inspectResult.verdict)}
        <div class="insp-summary tnum">
          <span class="st-pill {vb.cls}">{t(vb.text)}</span>
          <span>{inspectResult.container}</span>
          <span>·</span>
          <span>{fmtDur(inspectResult.duration_seconds)}</span>
          <span>·</span>
          <span>{fmtSize(inspectResult.size_bytes)}</span>
        </div>

        <!-- Video Streams -->
        {#if inspectResult.video?.length > 0}
          <div class="stream-grp">
            <h4><Film size={13} /> {t('Video Streams')}</h4>
            {#each inspectResult.video as v}
              <div class="stream-row tnum">
                <span class="idx-chip">#{v.index}</span>
                <strong>{v.codec.toUpperCase()} {v.width}×{v.height}</strong>
                <span>{v.bit_depth}-bit</span>
                {#if v.hdr}<span class="st-pill st-amber">{v.hdr}{v.dv_profile ? ` P${v.dv_profile}` : ''}</span>{/if}
                {#if v.fps > 0}<span>{v.fps} fps</span>{/if}
                {#if v.bitrate_bps > 0}<span>{(v.bitrate_bps / 1e6).toFixed(1)} Mb/s</span>{/if}
              </div>
            {/each}
          </div>
        {/if}

        <!-- Audio Streams -->
        {#if inspectResult.audio?.length > 0}
          <div class="stream-grp">
            <h4><Volume2 size={13} /> {t('Audio Streams (select tracks to include)')}</h4>
            {#each inspectResult.audio as a}
              <label class="stream-row selectable">
                <input id="aud-{a.index}" type="checkbox" name="aud_{a.index}" checked={audioOn.has(a.index)} onchange={(e) => (selectedAudio = tickAudio(selectedAudio, a.index, e.currentTarget.checked, activePreset))} />
                <span class="idx-chip">#{a.index}</span>
                <strong>{a.codec.toUpperCase()} {a.channel_layout || `${a.channels}ch`}</strong>
                <span class="lang-chip">{a.language}</span>
                {#if a.title}<span class="st-title">“{a.title}”</span>{/if}
                {#if a.codec === 'truehd' || a.codec === 'dts'}<span class="st-pill st-red">{t('TRANSCODE')}</span>{/if}
                {#if a.default}<span class="st-pill st-slate">{t('DEFAULT')}</span>{/if}
              </label>
            {/each}
          </div>
        {/if}

        <!-- Subtitle Streams -->
        {#if inspectResult.subtitles?.length > 0}
          <div class="stream-grp">
            <h4><Subtitles size={13} /> {t('Subtitle Streams')}</h4>
            {#each inspectResult.subtitles as s}
              <label class="stream-row selectable">
                <input id="sub-{s.index}" type="checkbox" name="sub_{s.index}" checked={subsOn.has(s.index)} disabled={!subFitsContainer(s, outContainer)} onchange={(e) => (selectedSubs = { ...selectedSubs, [s.index]: e.currentTarget.checked })} />
                <span class="idx-chip">#{s.index}</span>
                <strong>{s.codec.toUpperCase()}</strong>
                <span class="lang-chip">{s.language}</span>
                {#if s.title}<span class="st-title">“{s.title}”</span>{/if}
                {#if s.image_based}<span class="st-pill st-red">{t('IMAGE')}</span>{/if}
                {#if s.forced}<span class="st-pill st-amber">{t('FORCED')}</span>{/if}
              </label>
            {/each}
          </div>
        {/if}

        <!-- Compatibility Hints -->
        {#if inspectResult.hints?.length > 0}
          <div class="hints-box">
            {#each inspectResult.hints as h}
              <div class="hint-row {h.level}">
                {#if h.level === 'ok'}<CheckCircle2 size={14} />{:else if h.level === 'warn'}<AlertTriangle size={14} />{:else}<Info size={14} />{/if}
                <span>{h.message}</span>
                {#if h.recommended_preset}
                  <button type="button" class="rec-chip" onclick={() => (optPreset = h.recommended_preset)}>{t('Use')} {t(friendlyPresetName(h.recommended_preset))}</button>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      {/if}
    </section>

    <!-- GPU Preset Converter Card -->
    <section class="v-card form-stack">
      <div class="card-head">
        <div>
          <p class="v-kicker">{t('HARDWARE TRANSCODER')}</p>
          <h3 class="sec-title">{t('1-Click & Custom Conversion Profiles')}</h3>
        </div>
        <div style="display:flex; gap:8px; align-items:center; flex-wrap:wrap;">
          <button type="button" class="v-btn-ghost xs-b" onclick={() => openNewConvertProfile(null)}>
            <Plus size={13} /> {t('New Custom Profile')}
          </button>
          <select id="toolsview-select-extra-6" name="hw_family" aria-label={t('Hardware encoder family')} class="v-input hw-sel" bind:value={hwFamily}>
            <option value="auto">{t('Auto (Best Working GPU)')}</option>
            <option value="videotoolbox" disabled={!hasBackend('videotoolbox')}>Apple VideoToolbox{hasBackend('videotoolbox') ? '' : ` (${t('Not detected')})`}</option>
            <option value="nvenc" disabled={!hasBackend('nvenc')}>NVIDIA NVENC{hasBackend('nvenc') ? '' : ` (${t('Not detected')})`}</option>
            <option value="qsv" disabled={!hasBackend('qsv')}>Intel QuickSync{hasBackend('qsv') ? '' : ` (${t('Not detected')})`}</option>
            <option value="vaapi" disabled={!hasBackend('vaapi')}>Linux VAAPI{hasBackend('vaapi') ? '' : ` (${t('Not detected')})`}</option>
            <option value="software">{t('Software CPU (x264/x265)')}</option>
          </select>
        </div>
      </div>

      <div class="preset-grid">
        {#each allConvertPresets as pr (pr.id)}
          {@const disabledPreset = ((pr.video_codec === 'h264' || (pr.video_codec !== 'copy' && pr.bit_depth === 8)) && isHDRSource) || ((pr.video_codec === 'hevc' || pr.video_codec === 'av1') && isDVP5)}
          {@const cs = presetCodecSupport(pr.video_codec)}
          <div class="preset-card" class:selected={optPreset === pr.id} class:disabled-card={disabledPreset}>
            <div class="pr-top">
              <button
                type="button"
                class="pr-select-btn"
                disabled={disabledPreset}
                title={disabledPreset ? t('Incompatible with HDR/DV Profile 5 source') : pr.description}
                onclick={() => (optPreset = pr.id)}
              >
                <strong>{pr.name}</strong>
              </button>
              <div class="pr-badges">
                {#if pr.builtin === false}
                  <button type="button" class="icon-mini" title={t('Edit custom profile')} onclick={() => openEditConvertProfile(pr)}><Pencil size={11} /></button>
                  <button type="button" class="icon-mini del" title={t('Delete custom profile')} onclick={() => deleteConvertProfile(pr)}><Trash2 size={11} /></button>
                {/if}
                {#if cs}<span class="st-pill {cs.cls}">{t(cs.text)}</span>{/if}
                <span class="ext-tag">{pr.container.toUpperCase()}</span>
              </div>
            </div>
            <p>{pr.description || `${pr.video_codec.toUpperCase()}${pr.max_height ? ` · ${pr.max_height}p` : ''}${pr.quality ? ` · Q${pr.quality}` : ''}`}</p>
          </div>
        {/each}
      </div>

      <div class="conv-foot">
        <div class="mode-pills">
          <button type="button" class="m-pill" class:active={!replaceOriginal} aria-pressed={!replaceOriginal} onclick={() => { replaceOriginal = false; confirmReplace = false; }}>{t('Keep Side-by-Side')}</button>
          <button type="button" class="m-pill danger" class:active={replaceOriginal} aria-pressed={replaceOriginal} onclick={() => { replaceOriginal = true; confirmReplace = false; }}>{t('Replace Original')}</button>
        </div>
        <div style="display:flex; gap:8px; flex-wrap:wrap; align-items:center;">
          <button type="button" class="v-btn-ghost" disabled={!canConvert || dryRunBusy} onclick={() => runDryRunPlan(selectedRel, optPreset, trackRequest)}>
            <SlidersHorizontal size={14} /> {dryRunBusy ? t('Analyzing…') : t('Dry-Run Plan')}
          </button>
          <button type="button" class="v-btn-ghost" disabled={!canConvert || sampleQueueing} onclick={() => queueSampleTestFile(selectedRel, optPreset, 30, trackRequest)}>
            <Zap size={14} /> {sampleQueueing ? t('Queueing…') : t('Test 30s Sample')}
          </button>
          <button type="button" class="v-btn" disabled={!canConvert || queueing} onclick={startTranscode}>
            <Sparkles size={14} /> {confirmReplace ? t('Click Again to Replace Original') : inspecting ? t('Inspecting…') : queueing ? t('Queueing…') : t('Start Transcode')}
          </button>
        </div>
      </div>

      {#if selection.blocked}
        <div class="pb-err" role="alert">
          {selection.blocked === 'audio'
            ? t('Tick at least one audio track to keep.')
            : t('Tick at least one subtitle track to keep, or choose a profile that removes subtitles.')}
        </div>
      {/if}
      {#if dryRunError}
        <div class="pb-err" role="alert">{dryRunError}</div>
      {/if}
      {#if dryRunResult}
        <div class="dry-card">
          <div class="dry-head">
            <div>
              <span class="st-pill st-indigo">{t('Dry-Run Plan · Zero Disk Writes')}</span>
              <strong>{baseName(dryRunResult.rel_path)}</strong>
            </div>
            <button type="button" class="icon-mini" aria-label={t('Dismiss dry-run preview')} onclick={() => (dryRunResult = null)}>
              <X size={13} />
            </button>
          </div>
          <div class="dry-grid tnum">
            <div class="dry-item"><span>{t('Encoder')}</span><strong>{dryRunResult.plan?.encoder} ({dryRunResult.hw_selected})</strong></div>
            <div class="dry-item"><span>{t('Video')}</span><strong>{dryRunResult.plan?.video_summary || '—'}</strong></div>
            <div class="dry-item"><span>{t('Audio')}</span><strong>{dryRunResult.plan?.audio_summary || '—'}</strong></div>
            <div class="dry-item"><span>{t('Est. Output Size')}</span><strong>{fmtSize(dryRunResult.size_before_bytes)} → ~{fmtSize(dryRunResult.estimated_size_bytes)} (~{dryRunResult.estimated_savings_pct}% {t('smaller')})</strong></div>
          </div>
          {#if dryRunResult.plan?.nothing_to_do || dryRunResult.replace_conflict || dryRunResult.plan?.keeps_original_if_not_smaller}
            <div class="dry-notes">
              {#if dryRunResult.plan?.nothing_to_do}
                <div><Info size={12} /> {t('Nothing to convert: this file already matches the profile.')}</div>
              {/if}
              {#if dryRunResult.replace_conflict}
                <div><AlertTriangle size={12} /> {dryRunResult.replace_conflict}</div>
              {/if}
              {#if dryRunResult.plan?.keeps_original_if_not_smaller}
                <div><Info size={12} /> {t('If the result is not smaller, your original is kept.')}</div>
              {/if}
            </div>
          {/if}
          {#if dryRunResult.plan?.warnings?.length > 0}
            <div class="dry-warns">
              {#each dryRunResult.plan.warnings as w}
                <div><AlertTriangle size={12} /> {w}</div>
              {/each}
            </div>
          {/if}
          <details class="dry-cmd">
            <summary>{t('Inspect FFmpeg Command Preview')}</summary>
            <pre>{dryRunResult.ffmpeg_preview}</pre>
          </details>
        </div>
      {/if}
    </section>
  </div>
</div>

{#if advBrowseOpen}
  <LibraryFolderModal
    idPrefix="mc-adv-folder"
    title={t('Choose Library Folder')}
    initialPath={advFolder}
    onSelect={selectAdvFolder}
    onClose={() => (advBrowseOpen = false)}
  />
{/if}

<style>
  .icon-mini {
    width: 26px; height: 26px; border-radius: 7px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-mini:hover { border-color: #818cf8; color: #fff; }
  .icon-mini.del:hover { border-color: #ef4444; color: #fca5a5; }
  .pr-select-btn { all: unset; cursor: pointer; text-align: left; flex: 1; color: #f8fafc; }
  .disabled-card { opacity: 0.55; }
  .dry-card {
    padding: 14px 16px; border-radius: 12px;
    background: rgba(30, 41, 59, 0.62); border: 1px solid rgba(129, 140, 248, 0.35);
    display: flex; flex-direction: column; gap: 10px;
  }
  .dry-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .dry-head > div:first-child { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .dry-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: 8px; }
  .dry-item {
    padding: 8px 10px; border-radius: 9px; background: rgba(15, 23, 42, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.12); display: flex; flex-direction: column; gap: 2px;
  }
  .dry-item span { font-size: 0.69rem; text-transform: uppercase; letter-spacing: 0.04em; color: var(--muted); }
  .dry-item strong { font-size: 0.8rem; color: #f8fafc; overflow-wrap: anywhere; }
  .dry-warns { display: flex; flex-direction: column; gap: 4px; color: #fcd34d; font-size: 0.76rem; }
  .dry-warns > div { display: flex; align-items: center; gap: 6px; }
  .dry-notes { display: flex; flex-direction: column; gap: 4px; color: var(--text-muted, #94a3b8); font-size: 0.76rem; }
  .dry-notes > div { display: flex; align-items: center; gap: 6px; }
  .dry-cmd { font-size: 0.74rem; color: var(--muted); }
  .dry-cmd summary { cursor: pointer; color: #a5b4fc; }
  .dry-cmd pre {
    margin: 6px 0 0; padding: 9px 10px; border-radius: 8px; background: rgba(6, 10, 19, 0.75);
    white-space: pre-wrap; word-break: break-all; font-size: 0.7rem; color: #cbd5e1;
  }
  .pb-err { padding: 9px 11px; border-radius: 8px; background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af; font-size: 0.8rem; }
  .form-stack { display: flex; flex-direction: column; gap: 14px; }
  .sec-title { margin: 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.84rem; line-height: 1.45; }
  .xs-b { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  .card-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }

  .lab-grid { display: grid; grid-template-columns: minmax(260px, 320px) 1fr; gap: 16px; align-items: start; }
  @media (max-width: 1080px) { .lab-grid { grid-template-columns: 1fr; } }
  .lab-right { display: flex; flex-direction: column; gap: 16px; min-width: 0; }
  .picker-card { display: flex; flex-direction: column; gap: 10px; max-height: 760px; }
  .search-wrap { position: relative; display: flex; align-items: center; }
  .search-wrap :global(.s-ic) { position: absolute; left: 10px; color: var(--dim); pointer-events: none; }
  .s-in { padding-left: 30px !important; width: 100%; height: 34px; font-size: 0.8rem; }
  .lib-list { display: flex; flex-direction: column; gap: 6px; overflow-y: auto; max-height: 620px; }
  .lib-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; text-align: left;
    padding: 9px 10px; border-radius: 8px; cursor: pointer; color: #e2e8f0;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .lib-row:hover, .lib-row.active { border-color: rgba(129, 140, 248, 0.55); background: rgba(99, 102, 241, 0.16); }
  .lr-info { min-width: 0; flex: 1; }
  .lr-info strong { display: block; font-size: 0.79rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .lr-info span { font-size: 0.7rem; color: #94a3b8; }
  .empty-mini { text-align: center; padding: 28px 12px; color: var(--dim); display: flex; flex-direction: column; align-items: center; gap: 8px; font-size: 0.8rem; }

  .hw-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 4px 10px; border-radius: 999px;
    background: rgba(99, 102, 241, 0.18); border: 1px solid rgba(129, 140, 248, 0.4);
    color: #c7d2fe; font-size: 0.72rem; font-weight: 700;
  }
  .hw-sel { height: 32px; width: auto; min-width: 190px; font-size: 0.78rem; }
  .insp-summary { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.8rem; color: #94a3b8; }
  .stream-grp { display: flex; flex-direction: column; gap: 6px; }
  .stream-grp h4 { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8; }
  .stream-row {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 7px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.12); font-size: 0.78rem; color: #cbd5e1;
  }
  .stream-row.selectable { cursor: pointer; }
  .idx-chip { font-family: ui-monospace, monospace; font-size: 0.7rem; color: #818cf8; font-weight: 700; }
  .lang-chip { padding: 1px 6px; border-radius: 4px; background: rgba(148, 163, 184, 0.15); font-size: 0.69rem; text-transform: uppercase; }
  .st-title { color: #94a3b8; font-style: italic; }

  .hints-box { display: flex; flex-direction: column; gap: 6px; }
  .hint-row {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 8px 10px; border-radius: 8px; font-size: 0.78rem;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16); color: #cbd5e1;
  }
  .hint-row.ok { border-color: rgba(16, 185, 129, 0.35); color: #a7f3d0; }
  .hint-row.warn { border-color: rgba(245, 158, 11, 0.4); color: #fde68a; }
  .hint-row span { flex: 1; }
  .rec-chip {
    padding: 3px 8px; border-radius: 999px; font-size: 0.7rem; font-weight: 700; cursor: pointer;
    background: rgba(99, 102, 241, 0.24); border: 1px solid rgba(129, 140, 248, 0.45); color: #e0e7ff;
  }

  .preset-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 10px; }
  .preset-card {
    text-align: left; padding: 12px; border-radius: 10px; cursor: pointer; color: #e2e8f0;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .preset-card.selected { border-color: #6366f1; background: rgba(99, 102, 241, 0.18); }
  .preset-card:disabled { opacity: 0.4; cursor: not-allowed; }
  .pr-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 6px; margin-bottom: 5px; flex-wrap: wrap; }
  .pr-badges { display: flex; align-items: center; gap: 6px; }
  .rule-chk { display: inline-flex; align-items: center; gap: 7px; font-size: 0.8rem; color: #cbd5e1; cursor: pointer; }
  .lib-pager {
    display: flex; justify-content: space-between; align-items: center; gap: 8px;
    padding-top: 8px; border-top: 1px solid rgba(148, 163, 184, 0.12);
    font-size: 0.72rem; color: #94a3b8;
  }
  .lib-pg-btns { display: flex; gap: 4px; }
  .pr-top strong { font-size: 0.82rem; color: #f8fafc; }
  .preset-card p { margin: 0; font-size: 0.74rem; color: #94a3b8; line-height: 1.4; }
  .ext-tag { padding: 1px 6px; border-radius: 5px; font-size: 0.65rem; font-weight: 700; background: rgba(99, 102, 241, 0.16); color: #a5b4fc; }

  .conv-foot { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .mode-pills { display: flex; gap: 6px; }
  .m-pill {
    padding: 6px 11px; border-radius: 8px; font-size: 0.76rem; font-weight: 600; cursor: pointer;
    background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(148, 163, 184, 0.2); color: #94a3b8;
  }
  .m-pill.active { background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.55); color: #f8fafc; }
  .m-pill.danger.active { background: rgba(239, 68, 68, 0.2); border-color: rgba(239, 68, 68, 0.55); color: #fecaca; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.67rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }
  .adv-folder-row { display: flex; align-items: center; gap: 6px; }
  .adv-browse-btn { flex: 1; min-width: 0; justify-content: flex-start; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .adv-hide-chk { font-size: 0.77rem; white-space: nowrap; }
</style>
