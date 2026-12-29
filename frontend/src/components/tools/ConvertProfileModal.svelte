<script>
  import { untrack } from 'svelte';
  import { portal } from '../../lib/portal.js';
  import { t } from '../../lib/i18n.svelte.js';
  import { Play, Sparkles, X, Info, AlertTriangle } from '@lucide/svelte';
  import { fmtSize, presetCodecSupport as codecSupport } from './convert.js';

  // mode: 'create' (source = preset to clone, or null) | 'edit' (source = preset to edit)
  let {
    mode = 'create',
    source = null,
    dryRunFile = '',
    libraryFiles = [],
    mainRootId = '',
    hwFamily = 'auto',
    gpuInv = null,
    onClose,
    onSaved,
  } = $props();

  let cpMode = $state('create');
  let cpId = $state('');
  let cpName = $state('');
  let cpDesc = $state('');
  let cpCodec = $state('hevc');
  let cpContainer = $state('mp4');
  let cpMaxHeight = $state(1080);
  let cpQuality = $state(24);
  let cpAutoQuality = $state(false);
  let cpSpeed = $state('balanced');
  let cpBitDepth = $state(10);
  let cpAudioAction = $state('copy_or_aac');
  let cpAudioBitrateK = $state(0);
  let cpSubMode = $state('keep_compatible');
  let cpKeepSmaller = $state(true);
  let cpSaving = $state(false);
  let cpError = $state('');
  let cpDryRunFile = $state('');
  let cpDryRunning = $state(false);
  let cpDryResult = $state(null);
  let cpDryError = $state('');

  const CONVERT_CODEC_OPTS = [
    { id: 'hevc', title: 'HEVC / x265', desc: 'Best balance of small size, sharp picture & HDR10' },
    { id: 'av1', title: 'AV1 (10-bit)', desc: 'Smallest files for modern TVs, phones & browsers' },
    { id: 'h264', title: 'H.264 (AVC)', desc: 'Universal 8-bit SDR playback on older devices' },
    { id: 'copy', title: 'Copy Video', desc: 'Lossless remux — zero video re-encoding' },
  ];

  const presetCodecSupport = (codec) => codecSupport(codec, gpuInv);

  function qualityTierLabel(q) {
    if (q <= 19) return { label: 'Archival / Near-Lossless', cls: 'st-indigo' };
    if (q <= 23) return { label: 'High Quality', cls: 'st-green' };
    if (q <= 27) return { label: 'Balanced (Recommended)', cls: 'st-green' };
    if (q <= 32) return { label: 'Compact Space Saver', cls: 'st-amber' };
    return { label: 'Ultra Small', cls: 'st-amber' };
  }

  const qTier = $derived(qualityTierLabel(cpQuality));

  function openNewConvertProfile(cloneFrom = null) {
    cpMode = 'create';
    cpError = '';
    cpDryResult = null;
    cpDryError = '';
    cpDryRunFile = dryRunFile;
    if (cloneFrom) {
      cpId = '';
      cpName = `${cloneFrom.name} (Custom)`;
      cpDesc = cloneFrom.description || '';
      cpCodec = cloneFrom.video_codec || 'hevc';
      cpContainer = cloneFrom.container || 'mp4';
      cpMaxHeight = cloneFrom.max_height ?? 1080;
      cpAutoQuality = !cloneFrom.quality;
      cpQuality = cloneFrom.quality || (cpCodec === 'av1' ? 28 : cpCodec === 'h264' ? 21 : 24);
      cpSpeed = cloneFrom.speed_preset || 'balanced';
      cpBitDepth = cloneFrom.bit_depth || (cpCodec === 'h264' ? 8 : 10);
      cpAudioAction = cloneFrom.audio_action || 'copy_or_aac';
      cpAudioBitrateK = cloneFrom.audio_bitrate_k || 0;
      cpSubMode = cloneFrom.subtitle_mode || 'keep_compatible';
      cpKeepSmaller = cloneFrom.size_guard !== 'off';
    } else {
      cpId = '';
      cpName = '';
      cpDesc = '';
      cpCodec = 'hevc';
      cpContainer = 'mp4';
      cpMaxHeight = 1080;
      cpAutoQuality = false;
      cpQuality = 24;
      cpSpeed = 'balanced';
      cpBitDepth = 10;
      cpAudioAction = 'copy_or_aac';
      cpAudioBitrateK = 0;
      cpSubMode = 'keep_compatible';
      cpKeepSmaller = true;
    }
  }

  function openEditConvertProfile(p) {
    cpMode = 'edit';
    cpError = '';
    cpDryResult = null;
    cpDryError = '';
    cpDryRunFile = dryRunFile;
    cpId = p.id;
    cpName = p.name;
    cpDesc = p.description || '';
    cpCodec = p.video_codec || 'hevc';
    cpContainer = p.container || 'mp4';
    cpMaxHeight = p.max_height ?? 0;
    cpAutoQuality = !p.quality;
    cpQuality = p.quality || (cpCodec === 'av1' ? 28 : cpCodec === 'h264' ? 21 : 24);
    cpSpeed = p.speed_preset || 'balanced';
    cpBitDepth = p.bit_depth || (cpCodec === 'h264' ? 8 : 10);
    cpAudioAction = p.audio_action || 'copy_or_aac';
    cpAudioBitrateK = p.audio_bitrate_k || 0;
    cpSubMode = p.subtitle_mode || 'keep_compatible';
    cpKeepSmaller = p.size_guard !== 'off';
  }

  untrack(() => {
    if (mode === 'edit') openEditConvertProfile(source);
    else openNewConvertProfile(source);
  });

  function buildDraftConvertPreset() {
    return {
      id: cpId.trim(),
      name: cpName.trim(),
      description: cpDesc.trim(),
      container: cpContainer,
      video_codec: cpCodec,
      max_height: cpCodec === 'copy' ? 0 : Number(cpMaxHeight) || 0,
      quality: cpCodec === 'copy' || cpAutoQuality ? 0 : Number(cpQuality) || 24,
      speed_preset: cpCodec === 'copy' ? '' : cpSpeed,
      bit_depth: cpCodec === 'copy' ? 0 : cpCodec === 'h264' ? 8 : Number(cpBitDepth) || 10,
      audio_action: cpAudioAction,
      audio_bitrate_k: Number(cpAudioBitrateK) || 0,
      subtitle_mode: cpSubMode,
      size_guard: cpKeepSmaller ? 'keep_smaller' : 'off',
    };
  }

  async function saveConvertProfile(e) {
    e.preventDefault();
    if (cpSaving) return;
    cpSaving = true;
    cpError = '';
    try {
      const payload = buildDraftConvertPreset();
      const url = cpMode === 'edit' ? `/api/v1/media/presets/${encodeURIComponent(cpId)}` : '/api/v1/media/presets';
      const method = cpMode === 'edit' ? 'PATCH' : 'POST';
      const res = await fetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        cpError = data.detail || `Save failed (HTTP ${res.status})`;
        return;
      }
      await onSaved?.(data, cpMode);
    } catch {
      cpError = t('Network error saving conversion profile.');
    } finally {
      cpSaving = false;
    }
  }

  async function runModalDryRun() {
    const target = cpDryRunFile || libraryFiles[0]?.rel_path;
    if (!target || cpDryRunning) return;
    cpDryRunning = true;
    cpDryResult = null;
    cpDryError = '';
    try {
      const draft = buildDraftConvertPreset();
      if (!draft.name) draft.name = 'Custom Draft';
      const res = await fetch('/api/v1/media/transcodes/dry-run', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          rel_path: target,
          root_id: mainRootId || undefined,
          preset: draft,
          hw: hwFamily || 'auto',
          sample_duration_s: 30,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) cpDryResult = d;
      else cpDryError = d.detail || 'Dry-run preview failed.';
    } catch (err) {
      cpDryError = err?.message || 'Network error running dry-run preview.';
    } finally {
      cpDryRunning = false;
    }
  }

  function handleModalKeydown(e) {
    if (e.key === 'Escape' && !cpSaving) onClose();
  }
</script>

<svelte:window onkeydown={handleModalKeydown} />

<div class="pb-bg" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !cpSaving) onClose(); }}>
  <div class="cp-modal" role="dialog" aria-modal="true" aria-labelledby="cp-title">
    <div class="pb-head">
      <div>
        <p class="v-kicker">{cpMode === 'create' ? t('NEW CUSTOM CONVERSION PROFILE') : t('EDIT CONVERSION PROFILE')}</p>
        <h3 id="cp-title">{cpMode === 'create' ? t('Custom Media Convert Profile') : `${t('Edit')} ${cpName}`}</h3>
        <p class="sec-sub">{t('Fine-tune video codec, quality level, resolution ceiling, audio & subtitles — then dry-run or test a 30s sample before encoding.')}</p>
      </div>
      <button type="button" class="icon-mini" aria-label={t('Close profile builder')} disabled={cpSaving} onclick={() => { if (!cpSaving) onClose(); }}>
        <X size={15} />
      </button>
    </div>

    <form class="form-stack" onsubmit={saveConvertProfile}>
      <div class="cp-two-col">
        <label class="v-field" for="cp-name">
          <span class="v-field-label">{t('Profile Name')}</span>
          <input id="cp-name" name="cp_name" class="v-input" type="text" placeholder="e.g. 4K Archival HEVC Q20" bind:value={cpName} required />
        </label>
        <label class="v-field" for="cp-desc">
          <span class="v-field-label">{t('Short Description (Optional)')}</span>
          <input id="cp-desc" name="cp_desc" class="v-input" type="text" placeholder="e.g. Keep 4K HDR10 with high quality & AAC 5.1" bind:value={cpDesc} />
        </label>
      </div>

      <div class="v-field">
        <span class="v-field-label">{t('Video Codec')}</span>
        <div class="cp-codec-grid">
          {#each CONVERT_CODEC_OPTS as c (c.id)}
            {@const cs = presetCodecSupport(c.id)}
            <button
              type="button"
              class="cp-codec-card"
              class:on={cpCodec === c.id}
              onclick={() => {
                cpCodec = c.id;
                if (c.id === 'h264') cpBitDepth = 8;
                else if (c.id === 'hevc' || c.id === 'av1') cpBitDepth = 10;
                if (!cpAutoQuality) cpQuality = c.id === 'av1' ? 28 : c.id === 'h264' ? 21 : 24;
                cpDryResult = null;
              }}
            >
              <div class="cp-codec-top">
                <strong>{c.title}</strong>
                {#if cs}<span class="st-pill {cs.cls}">{t(cs.text)}</span>{/if}
              </div>
              <span>{t(c.desc)}</span>
            </button>
          {/each}
        </div>
      </div>

      <div class="cp-three-col">
        <label class="v-field" for="cp-container">
          <span class="v-field-label">{t('Output Container')}</span>
          <select id="cp-container" name="cp_container" class="v-input" bind:value={cpContainer}>
            <option value="mp4">{t('MP4 (Direct-Play + Faststart)')}</option>
            <option value="mkv">{t('MKV (Keep All Subs & Chapters)')}</option>
            <option value="same">{t('Keep Original Container')}</option>
          </select>
        </label>

        <label class="v-field" for="cp-max-height">
          <span class="v-field-label">{t('Max Resolution')}</span>
          <select id="cp-max-height" name="cp_max_height" class="v-input" bind:value={cpMaxHeight} disabled={cpCodec === 'copy'}>
            <option value={0}>{t('Keep Original (No Downscale)')}</option>
            <option value={2160}>{t('2160p (4K UHD Ceiling)')}</option>
            <option value={1080}>{t('1080p (Full HD Ceiling)')}</option>
            <option value={720}>{t('720p (HD Compact)')}</option>
            <option value={480}>{t('480p (SD Mobile)')}</option>
          </select>
        </label>

        <label class="v-field" for="cp-speed">
          <span class="v-field-label">{t('Encoding Speed')}</span>
          <select id="cp-speed" name="cp_speed" class="v-input" bind:value={cpSpeed} disabled={cpCodec === 'copy'}>
            <option value="fast">{t('Fast (Quickest Encode)')}</option>
            <option value="balanced">{t('Balanced (Recommended)')}</option>
            <option value="slow">{t('Slow (Smallest File Size)')}</option>
          </select>
        </label>
      </div>

      {#if cpCodec !== 'copy'}
        <div class="cp-quality-box">
          <div class="cp-q-head">
            <div>
              <span class="v-field-label">{t('Visual Quality Level (CRF / CQ)')}</span>
              <p class="sec-sub">{t('Lower number = sharper video & larger file. Higher number = smaller file.')}</p>
            </div>
            <label class="rule-chk">
              <input id="cp-auto-q" name="cp_auto_q" type="checkbox" bind:checked={cpAutoQuality} />
              <span>{t('Auto Default')}</span>
            </label>
          </div>
          {#if !cpAutoQuality}
            <div class="cp-slider-row">
              <span class="tnum cp-q-num">Q{cpQuality}</span>
              <input id="cp-quality" name="cp_quality" class="cp-range" type="range" min="16" max="36" step="1" bind:value={cpQuality} />
              <span class="st-pill {qTier.cls}">{t(qTier.label)}</span>
            </div>
            <div class="cp-q-presets">
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (cpQuality = 18)}>{t('Archival (18)')}</button>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (cpQuality = 22)}>{t('High (22)')}</button>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (cpQuality = 25)}>{t('Balanced (25)')}</button>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (cpQuality = 29)}>{t('Compact (29)')}</button>
            </div>
          {/if}
        </div>
      {/if}

      <div class="cp-three-col">
        <label class="v-field" for="cp-bit-depth">
          <span class="v-field-label">{t('Color Bit Depth')}</span>
          <select id="cp-bit-depth" name="cp_bit_depth" class="v-input" bind:value={cpBitDepth} disabled={cpCodec === 'copy' || cpCodec === 'h264'}>
            <option value={10}>{t('10-bit (HDR10 Safe · Less Banding)')}</option>
            <option value={8}>{t('8-bit (SDR Only)')}</option>
          </select>
        </label>

        <label class="v-field" for="cp-audio-act">
          <span class="v-field-label">{t('Audio Handling')}</span>
          <select id="cp-audio-act" name="cp_audio_act" class="v-input" bind:value={cpAudioAction}>
            <option value="copy_or_aac">{t('Smart Copy or AAC (Recommended)')}</option>
            <option value="aac_51">{t('Convert to AAC 5.1 Surround')}</option>
            <option value="aac_stereo">{t('Convert to AAC Stereo (Universal)')}</option>
            <option value="aac_non_aac">{t('Convert Non-AAC to AAC')}</option>
            <option value="copy">{t('Copy All Audio Untouched')}</option>
            <option value="keep_eng_only">{t('Keep English Audio Only (Copy)')}</option>
          </select>
        </label>

        <label class="v-field" for="cp-audio-br">
          <span class="v-field-label">{t('Audio Bitrate')}</span>
          <select id="cp-audio-br" name="cp_audio_br" class="v-input" bind:value={cpAudioBitrateK} disabled={cpAudioAction === 'copy' || cpAudioAction === 'keep_eng_only'}>
            <option value={0}>{t('Auto (192k Stereo / 448k 5.1)')}</option>
            <option value={128}>128 kbps</option>
            <option value={192}>192 kbps</option>
            <option value={256}>256 kbps</option>
            <option value={320}>320 kbps</option>
            <option value={448}>448 kbps</option>
            <option value={640}>640 kbps</option>
          </select>
        </label>
      </div>

      <label class="v-field" for="cp-sub-mode">
        <span class="v-field-label">{t('Subtitle Handling')}</span>
        <select id="cp-sub-mode" name="cp_sub_mode" class="v-input" bind:value={cpSubMode}>
          <option value="keep_compatible">{t('Keep Compatible Subtitles')}</option>
          <option value="english_only">{t('Keep English & Forced Only')}</option>
          <option value="drop">{t('Drop All Subtitles')}</option>
        </select>
      </label>

      <label class="cp-check" for="cp-keep-smaller">
        <input id="cp-keep-smaller" name="cp_keep_smaller" type="checkbox" bind:checked={cpKeepSmaller} />
        <span>{t('Keep the original when the result is not smaller')}</span>
      </label>

      {#if libraryFiles.length > 0}
        <div class="cp-dry-box">
          <div class="cp-dry-row">
            <label class="v-field grow" for="cp-dry-file">
              <span class="v-field-label">{t('Test / Dry-Run on a Library File')}</span>
              <select id="cp-dry-file" name="cp_dry_file" class="v-input" bind:value={cpDryRunFile}>
                {#if cpDryRunFile && !libraryFiles.slice(0, 30).some((lf) => lf.rel_path === cpDryRunFile)}
                  <option value={cpDryRunFile}>{cpDryRunFile.split('/').pop()}</option>
                {/if}
                {#each libraryFiles.slice(0, 30) as lf (lf.rel_path)}
                  <option value={lf.rel_path}>{lf.name} ({fmtSize(lf.size_bytes)})</option>
                {/each}
              </select>
            </label>
            <button type="button" class="v-btn-ghost" disabled={cpDryRunning} onclick={runModalDryRun} style="align-self:flex-end;">
              <Play size={13} /> {cpDryRunning ? t('Testing…') : t('Dry-Run Preview')}
            </button>
          </div>
          {#if cpDryError}
            <div class="pb-err" role="alert">{cpDryError}</div>
          {/if}
          {#if cpDryResult}
            <div class="dry-grid tnum" style="margin-top:8px;">
              <div class="dry-item"><span>{t('Encoder')}</span><strong>{cpDryResult.plan?.encoder} ({cpDryResult.hw_selected})</strong></div>
              <div class="dry-item"><span>{t('Video')}</span><strong>{cpDryResult.plan?.video_summary}</strong></div>
              <div class="dry-item"><span>{t('Est. Output Size')}</span><strong>{fmtSize(cpDryResult.size_before_bytes)} → ~{fmtSize(cpDryResult.estimated_size_bytes)} (~{cpDryResult.estimated_savings_pct}% {t('smaller')})</strong></div>
            </div>
            {#if cpDryResult.plan?.nothing_to_do || cpDryResult.replace_conflict || cpDryResult.plan?.keeps_original_if_not_smaller}
              <div class="dry-notes">
                {#if cpDryResult.plan?.nothing_to_do}
                  <div><Info size={12} /> {t('Nothing to convert: this file already matches the profile.')}</div>
                {/if}
                {#if cpDryResult.replace_conflict}
                  <div><AlertTriangle size={12} /> {cpDryResult.replace_conflict}</div>
                {/if}
                {#if cpDryResult.plan?.keeps_original_if_not_smaller}
                  <div><Info size={12} /> {t('If the result is not smaller, your original is kept.')}</div>
                {/if}
              </div>
            {/if}
            {#if cpDryResult.plan?.warnings?.length > 0}
              <div class="dry-warns">
                {#each cpDryResult.plan.warnings as w}
                  <div><AlertTriangle size={12} /> {w}</div>
                {/each}
              </div>
            {/if}
          {/if}
        </div>
      {/if}

      {#if cpError}
        <div class="pb-err" role="alert">{cpError}</div>
      {/if}

      <div class="pb-foot">
        <button type="button" class="v-btn-ghost" onclick={() => onClose()}>{t('Cancel')}</button>
        <button type="submit" class="v-btn" disabled={cpSaving}>
          <Sparkles size={14} /> {cpSaving ? t('Saving…') : cpMode === 'create' ? t('Save Custom Profile') : t('Save Changes')}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .icon-mini {
    width: 26px; height: 26px; border-radius: 7px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-mini:hover { border-color: #818cf8; color: #fff; }

  .pb-bg {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center; padding: 20px;
    background: rgba(6, 10, 19, 0.72); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    overflow-y: auto;
  }
  .cp-modal {
    width: min(760px, 100%); max-height: 90vh; overflow-y: auto; border-radius: 16px;
    background: linear-gradient(180deg, #111c33 0%, #0b1324 100%);
    border: 1px solid rgba(99, 102, 241, 0.38);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.58);
    padding: 24px; display: flex; flex-direction: column; gap: 16px;
  }
  @media (max-width: 640px) {
    .pb-bg { padding: 10px; }
    .cp-modal { padding: 16px; max-height: calc(100dvh - 20px); }
  }
  .cp-two-col { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 12px; }
  .cp-three-col { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 12px; }
  .cp-codec-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(155px, 1fr)); gap: 10px; }
  .cp-codec-card {
    text-align: left; padding: 11px 12px; border-radius: 11px; cursor: pointer;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.18);
    display: flex; flex-direction: column; gap: 6px; color: #e2e8f0;
  }
  .cp-codec-card.on { background: rgba(99, 102, 241, 0.18); border-color: rgba(129, 140, 248, 0.65); }
  .cp-codec-card span:last-child { font-size: 0.72rem; color: var(--muted); line-height: 1.35; }
  .cp-codec-top { display: flex; justify-content: space-between; align-items: center; gap: 6px; flex-wrap: wrap; }
  .cp-codec-top strong { font-size: 0.84rem; color: #f8fafc; }
  .cp-quality-box, .cp-dry-box {
    padding: 13px 14px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.58); border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex; flex-direction: column; gap: 10px;
  }
  .cp-q-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .cp-slider-row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
  .cp-q-num { font-size: 0.95rem; font-weight: 700; color: #c7d2fe; min-width: 38px; }
  .cp-range { flex: 1; min-width: 160px; accent-color: #818cf8; }
  .cp-q-presets { display: flex; gap: 6px; flex-wrap: wrap; }
  .cp-dry-row { display: flex; gap: 10px; align-items: flex-end; flex-wrap: wrap; }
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
  .cp-check { display: flex; align-items: center; gap: 8px; font-size: 0.82rem; cursor: pointer; }
  .pb-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
  .pb-head h3 { margin: 2px 0 0; font-size: 1.08rem; }
  .pb-err { padding: 9px 11px; border-radius: 8px; background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af; font-size: 0.8rem; }
  .pb-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 6px; }
  .form-stack { display: flex; flex-direction: column; gap: 14px; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.84rem; line-height: 1.45; }
  .grow { flex: 1; min-width: 220px; }
  .xs-b { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  .rule-chk { display: inline-flex; align-items: center; gap: 7px; font-size: 0.8rem; color: #cbd5e1; cursor: pointer; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.67rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }
</style>
