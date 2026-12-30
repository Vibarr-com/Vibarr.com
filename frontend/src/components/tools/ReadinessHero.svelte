<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Cpu, RefreshCw, CheckCircle2, AlertTriangle, X, Zap } from '@lucide/svelte';
  import { codecModeText, fmtSize } from './convert.js';

  let {
    optimizerInfo = null,
    gpuInv = null,
    gpuLoading = false,
    totalSavedBytes = 0,
    onRedetect,
  } = $props();

  const ENCODER_READY = {
    videotoolbox: { title: 'Apple VideoToolbox Ready', sub: 'Hardware-accelerated media engine active.' },
    nvenc: { title: 'NVIDIA NVENC Ready', sub: 'Hardware GPU encoding active at full speed.' },
    qsv: { title: 'Intel Quick Sync Ready', sub: 'Hardware GPU encoding active at full speed.' },
    vaapi: { title: 'AMD / Intel VAAPI Ready', sub: 'Hardware Linux GPU encoding active.' },
  };

  const readiness = $derived.by(() => {
    const hw = optimizerInfo?.hardware;
    if (hw && hw.ffmpeg_available === false) {
      return { hardware: false, missing: true, title: 'FFmpeg Not Found', sub: 'Install or use the official Vibarr container.' };
    }
    const rec = hw?.recommended_hw || '';
    const live = (gpuInv?.gpus || []).filter((g) => g.available && g.vendor !== 'cpu').map((g) => g.backend);
    const key = ENCODER_READY[rec] ? rec : ['nvenc', 'videotoolbox', 'qsv', 'vaapi'].find((b) => live.includes(b));
    if (key) return { hardware: true, missing: false, ...ENCODER_READY[key] };
    return { hardware: false, missing: false, title: 'Software Encoding Ready', sub: 'CPU encoding active (works everywhere).' };
  });

  const codecPills = $derived.by(() => {
    const f = gpuInv?.formats;
    if (!f) return [];
    return [
      { label: 'H.264', mode: f.h264 || 'unavailable' },
      { label: 'HEVC', mode: f.hevc || 'unavailable' },
      { label: 'AV1', mode: f.av1 || 'unavailable' },
    ];
  });
</script>

<section class="v-card mc-strip" class:soft={!readiness.hardware} class:missing={readiness.missing}>
  <div class="mc-strip-main">
    <span class="mc-strip-ic">
      {#if readiness.missing}<AlertTriangle size={18} />{:else if readiness.hardware}<Zap size={18} />{:else}<Cpu size={18} />{/if}
    </span>
    <div class="mc-strip-text">
      <div class="mc-strip-title-row">
        <strong>{t(readiness.title)}</strong>
        <span class="mc-strip-sub">{t(readiness.sub)}</span>
      </div>
    </div>
  </div>

  <div class="mc-strip-right">
    {#if codecPills.length > 0}
      <div class="codec-pills">
        {#each codecPills as cp (cp.label)}
          <span class="codec-pill {cp.mode}">
            {#if cp.mode === 'hardware'}<CheckCircle2 size={12} />{:else if cp.mode === 'software'}<Cpu size={12} />{:else}<X size={12} />{/if}
            {cp.label}
            <em>{t(codecModeText(cp.mode))}</em>
          </span>
        {/each}
      </div>
    {/if}
    {#if totalSavedBytes > 0}
      <span class="mc-saved-pill tnum">↓ {fmtSize(totalSavedBytes)}</span>
    {/if}
    <button type="button" class="v-btn-ghost xs-b" onclick={onRedetect} disabled={gpuLoading}>
      <RefreshCw size={12} /> {gpuLoading ? t('Detecting…') : t('Re-Detect GPUs')}
    </button>
  </div>
</section>

<style>
  .xs-b { height: 28px; padding: 0 10px; font-size: 0.74rem; }
  .mc-strip {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
    padding: 11px 15px;
    background: linear-gradient(135deg, rgba(16, 185, 129, 0.11) 0%, rgba(15, 23, 42, 0.84) 60%);
    border: 1px solid rgba(16, 185, 129, 0.28);
  }
  .mc-strip.soft {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.12) 0%, rgba(15, 23, 42, 0.84) 60%);
    border-color: rgba(129, 140, 248, 0.28);
  }
  .mc-strip.missing {
    background: linear-gradient(135deg, rgba(245, 158, 11, 0.12) 0%, rgba(15, 23, 42, 0.84) 60%);
    border-color: rgba(245, 158, 11, 0.36);
  }
  .mc-strip-main { display: flex; align-items: center; gap: 11px; min-width: 0; flex: 1 1 260px; }
  .mc-strip-ic {
    display: grid; place-items: center; width: 34px; height: 34px; border-radius: 10px; flex-shrink: 0;
    background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.34);
  }
  .mc-strip.soft .mc-strip-ic { background: rgba(99, 102, 241, 0.18); color: #c7d2fe; border-color: rgba(129, 140, 248, 0.36); }
  .mc-strip.missing .mc-strip-ic { background: rgba(245, 158, 11, 0.18); color: #fcd34d; border-color: rgba(245, 158, 11, 0.38); }
  .mc-strip-text { min-width: 0; }
  .mc-strip-title-row { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; }
  .mc-strip-title-row strong { font-size: 0.9rem; font-weight: 700; color: #f8fafc; }
  .mc-strip-sub { font-size: 0.77rem; color: #94a3b8; }
  .mc-strip-right { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .codec-pills { display: flex; gap: 6px; flex-wrap: wrap; }
  .codec-pill {
    display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px;
    font-size: 0.72rem; font-weight: 700; white-space: nowrap;
    background: rgba(100, 116, 139, 0.16); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .codec-pill em { font-style: normal; font-weight: 600; font-size: 0.67rem; opacity: 0.85; }
  .codec-pill.hardware { background: rgba(16, 185, 129, 0.15); color: #6ee7b7; border-color: rgba(16, 185, 129, 0.36); }
  .codec-pill.software { background: rgba(245, 158, 11, 0.13); color: #fcd34d; border-color: rgba(245, 158, 11, 0.32); }
  .mc-saved-pill {
    padding: 3px 9px; border-radius: 999px; font-size: 0.73rem; font-weight: 700;
    background: rgba(16, 185, 129, 0.14); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.32);
  }
</style>
