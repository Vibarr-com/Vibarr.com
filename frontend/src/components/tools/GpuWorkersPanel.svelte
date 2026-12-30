<script>
  import { onDestroy } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { Cpu, CheckCircle2, X, Sparkles, Zap, Copy, ChevronDown } from '@lucide/svelte';
  import { codecModeText } from './convert.js';
  import { copyText } from '../settings/clipboard.js';

  let {
    isOwner = false,
    gpuInv = $bindable(),
    gpuPolicies = $bindable(),
    gpuLoading = false,
    hero,
    onNotice,
  } = $props();

  let gpuSaving = $state(false);
  let copiedDockerGPU = $state(false);
  let copyTimer = null;

  const DOCKER_GPU_SNIPPET = `services:
  vibarr:
    image: ghcr.io/vibarr-com/vibarr.com:latest
    ports: ["9705:9705"]
    volumes:
      - vibarr-config:/config
      - ./data:/data
    environment:
      - NVIDIA_VISIBLE_DEVICES=all
      - NVIDIA_DRIVER_CAPABILITIES=compute,video,utility
    # Intel Quick Sync / Arc & AMD VAAPI (all GPUs):
    devices:
      - /dev/dri:/dev/dri
    # NVIDIA Multi-GPU (uncomment with nvidia-container-toolkit):
    # deploy:
    #   resources:
    #     reservations:
    #       devices:
    #         - driver: nvidia
    #           count: all
    #           capabilities: [gpu, video, compute]`;

  const FORMAT_CARDS = [
    { key: 'h264', title: 'H.264 (AVC)', desc: 'Plays everywhere: older TVs, phones and every browser.' },
    { key: 'hevc', title: 'HEVC / x265 (10-bit)', desc: 'The best balance of small files, sharp 4K/1080p and HDR10.' },
    { key: 'av1', title: 'AV1 (10-bit)', desc: 'The smallest files, for newer TVs, phones and browsers.' },
  ];

  async function saveGPUPolicies() {
    if (!gpuInv || gpuSaving) return;
    gpuSaving = true;
    try {
      const policies = (gpuInv.gpus || []).map((g) => ({
        device_id: g.id,
        enabled: Boolean(gpuPolicies[g.id]?.enabled),
        max_workers: Number(gpuPolicies[g.id]?.max_workers) || 1,
      }));
      const res = await fetch('/api/v1/media/gpus', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ policies }),
      });
      if (res.ok) {
        gpuInv = await res.json();
        onNotice?.(tf('GPU workers saved. Files converted at once: {n}', { n: gpuInv.total_workers }));
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Failed to save GPU workers.'));
      }
    } catch {
      onNotice?.(t('Network error saving GPU workers.'));
    } finally {
      gpuSaving = false;
    }
  }

  async function copyDockerGPU() {
    if (await copyText(DOCKER_GPU_SNIPPET, onNotice)) {
      copiedDockerGPU = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedDockerGPU = false;
        copyTimer = null;
      }, 1800);
    }
  }

  onDestroy(() => {
    if (copyTimer) clearTimeout(copyTimer);
  });
</script>

{#if !isOwner}
  <div class="v-card"><p class="sec-sub">{t('GPU detection and worker allocation are restricted to the server owner.')}</p></div>
{:else}
  <div class="gpu-stack">
    {@render hero(false)}

    <!-- Friendly Format Cards -->
    <section class="v-card">
      <div class="card-head">
        <div>
          <p class="v-kicker">{t('WHAT YOU CAN CONVERT')}</p>
          <h3 class="sec-title">{t('What Your Hardware Can Convert Today')}</h3>
          <p class="sec-sub">{t('Vibarr tests your real GPUs and FFmpeg drivers, so you never have to guess which formats are fast.')}</p>
        </div>
      </div>

      {#if gpuInv?.formats}
        <div class="fmt-grid">
          {#each FORMAT_CARDS as fc (fc.key)}
            {@const mode = gpuInv.formats[fc.key] || 'unavailable'}
            <div class="fmt-card {mode}">
              <div class="fmt-top">
                <strong>{fc.title}</strong>
                <span class="codec-pill {mode}">
                  {#if mode === 'hardware'}<CheckCircle2 size={13} />{:else if mode === 'software'}<Cpu size={13} />{:else}<X size={13} />{/if}
                  <em>{t(codecModeText(mode))}</em>
                </span>
              </div>
              <p class="sec-sub">{t(fc.desc)}</p>
            </div>
          {/each}
        </div>
      {:else if gpuLoading}
        <p class="sec-sub">{t('Checking your hardware…')}</p>
      {/if}
    </section>

    <!-- Detected GPUs & Worker Allocation -->
    <section class="v-card">
      <div class="card-head">
        <div>
          <p class="v-kicker">{t('MULTI-GPU WORKER POOL')} · {gpuInv?.os || 'host'} ({gpuInv?.arch || 'cpu'})</p>
          <h3 class="sec-title">{t('Detected Graphics Cards & Parallel Workers')} ({gpuInv?.total_workers || 0} {t('Active')})</h3>
          <p class="sec-sub">{t('Switch on each graphics card you want Vibarr to use, and choose how many files it may convert at the same time.')}</p>
        </div>
        <button type="button" class="v-btn sm-b" onclick={saveGPUPolicies} disabled={gpuSaving || !gpuInv}>
          <Sparkles size={14} /> {gpuSaving ? t('Saving…') : t('Save GPU Workers')}
        </button>
      </div>

      {#if gpuInv?.gpus?.length}
        <div class="gpu-list">
          {#each gpuInv.gpus as g, idx (g.id)}
            {@const pol = gpuPolicies[g.id] || { enabled: false, max_workers: 1 }}
            <div class="gpu-row" class:disabled={!g.available} class:on={pol.enabled && g.available}>
              <span class="gpu-ic">{#if g.vendor === 'cpu'}<Cpu size={18} />{:else}<Zap size={18} />{/if}</span>
              <div class="gpu-info">
                <div class="gpu-title-line">
                  <strong>{g.name}</strong>
                  {#if g.memory_mb > 0}<span class="gpu-meta tnum">{(g.memory_mb / 1024).toFixed(1)} GB VRAM</span>{/if}
                  {#if !g.available}<span class="gpu-meta warn">{t('Not available')}</span>{/if}
                </div>
                <div class="gpu-fmt-pills">
                  {#each [['H.264', g.formats?.h264], ['HEVC', g.formats?.hevc], ['AV1', g.formats?.av1]] as pair (pair[0])}
                    <span class="codec-pill sm {pair[1] || 'unavailable'}">{pair[0]} <em>{t(codecModeText(pair[1] || 'unavailable'))}</em></span>
                  {/each}
                </div>
                <span class="gpu-tech mono">{g.backend.toUpperCase()}{g.device_path ? ` · ${g.device_path}` : ''}</span>
              </div>
              <div class="gpu-ctrl">
                <label class="gpu-wk-lbl">
                  <span>{t('At once')}</span>
                  <select
                    id="gpu-workers-{idx}"
                    name="gpu_workers_{idx}"
                    class="v-input gpu-wk-sel"
                    disabled={!g.available}
                    value={pol.max_workers}
                    onchange={(e) => { gpuPolicies = { ...gpuPolicies, [g.id]: { ...pol, max_workers: Number(e.currentTarget.value) || 1 } }; }}
                  >
                    <option value={1}>{t('1 job')}</option>
                    <option value={2}>{t('2 jobs')}</option>
                    <option value={3}>{t('3 jobs')}</option>
                    <option value={4}>{t('4 jobs')}</option>
                  </select>
                </label>
                <label class="v-switch" title={t('Enable this GPU worker')}>
                  <input
                    id="gpu-enable-{idx}" aria-label={t('Enable this GPU worker')}
                    name="gpu_enable_{idx}"
                    type="checkbox"
                    disabled={!g.available}
                    checked={pol.enabled}
                    onchange={(e) => { gpuPolicies = { ...gpuPolicies, [g.id]: { ...pol, enabled: e.currentTarget.checked } }; }}
                  />
                  <span class="v-switch-track"></span>
                </label>
              </div>
            </div>
          {/each}
        </div>
      {:else if !gpuLoading}
        <div class="job-empty">
          <span class="job-empty-ic"><Cpu size={24} /></span>
          <strong>{t('No graphics cards detected yet')}</strong>
          <p>{t('Your CPU can still convert files. Pass a GPU into the container (see Docker setup below) and press Re-Detect GPUs.')}</p>
        </div>
      {/if}
    </section>

    <!-- Docker Multi-GPU Setup Guide (tucked away) -->
    <details class="v-card ft-drawer docker-drawer">
      <summary>
        <span class="ft-sum-ic"><Copy size={15} /></span>
        <span class="ft-sum-text">
          <strong>{t('Docker GPU Setup')}</strong>
          <span>{gpuInv?.docker_support || t('Pass your NVIDIA, Intel or AMD GPU into the Vibarr container.')}</span>
        </span>
        <ChevronDown size={16} class="ft-chev" />
      </summary>
      <div class="ft-body">
        <div class="docker-acts">
          <button type="button" class="v-btn-ghost xs-b" onclick={copyDockerGPU}>
            <Copy size={13} /> {copiedDockerGPU ? t('Copied!') : t('Copy Compose')}
          </button>
        </div>
        <pre class="docker-pre">{DOCKER_GPU_SNIPPET}</pre>
      </div>
    </details>
  </div>
{/if}

<style>
  .sm-b { padding: 7px 12px; font-size: 0.8rem; height: auto; }
  .sec-title { margin: 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.84rem; line-height: 1.45; }
  .xs-b { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  .codec-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 5px 11px; border-radius: 999px;
    font-size: 0.78rem; font-weight: 700; white-space: nowrap;
    background: rgba(100, 116, 139, 0.16); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .codec-pill em { font-style: normal; font-weight: 600; font-size: 0.7rem; opacity: 0.85; }
  .codec-pill.hardware { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border-color: rgba(16, 185, 129, 0.4); }
  .codec-pill.software { background: rgba(245, 158, 11, 0.13); color: #fcd34d; border-color: rgba(245, 158, 11, 0.34); }
  .codec-pill.sm { padding: 3px 9px; font-size: 0.72rem; }
  .ft-drawer {
    border-radius: 12px; border: 1px solid rgba(148, 163, 184, 0.16); background: rgba(15, 23, 42, 0.55);
  }
  .ft-drawer > summary {
    display: flex; align-items: center; gap: 12px; padding: 12px 14px; cursor: pointer; list-style: none;
  }
  .ft-drawer > summary::-webkit-details-marker { display: none; }
  .ft-drawer > summary:focus-visible { outline: 2px solid #6366f1; outline-offset: 2px; border-radius: 12px; }
  .ft-sum-ic {
    display: grid; place-items: center; width: 30px; height: 30px; border-radius: 9px; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.14); color: #a5b4fc;
  }
  .ft-sum-text { display: flex; flex-direction: column; gap: 2px; flex: 1; min-width: 0; }
  .ft-sum-text strong { font-size: 0.88rem; color: #f8fafc; }
  .ft-sum-text span { font-size: 0.76rem; color: var(--muted); }
  .ft-drawer :global(.ft-chev) { color: #94a3b8; transition: transform 0.18s ease; flex-shrink: 0; }
  .ft-drawer[open] :global(.ft-chev) { transform: rotate(180deg); }
  .ft-body { display: flex; flex-direction: column; gap: 14px; padding: 4px 14px 16px; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  .card-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .gpu-stack { display: flex; flex-direction: column; gap: 16px; }
  .fmt-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 14px; margin-top: 14px; }
  .fmt-card {
    padding: 16px; border-radius: 13px;
    background: rgba(15, 23, 42, 0.62); border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex; flex-direction: column; gap: 8px;
  }
  .fmt-card.hardware { border-color: rgba(16, 185, 129, 0.32); background: linear-gradient(160deg, rgba(16, 185, 129, 0.08), rgba(15, 23, 42, 0.62)); }
  .fmt-card.software { border-color: rgba(245, 158, 11, 0.26); }
  .fmt-top { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .gpu-list { display: flex; flex-direction: column; gap: 10px; margin-top: 12px; }
  .gpu-row {
    display: flex; justify-content: space-between; align-items: center; gap: 16px; flex-wrap: wrap;
    padding: 16px 18px; border-radius: 13px;
    background: rgba(15, 23, 42, 0.64); border: 1px solid rgba(148, 163, 184, 0.16);
    transition: border-color 0.15s ease;
  }
  .gpu-row.on { border-color: rgba(16, 185, 129, 0.36); }
  .gpu-row.disabled { opacity: 0.55; }
  .gpu-ic {
    display: grid; place-items: center; width: 40px; height: 40px; border-radius: 12px; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.16); color: #c7d2fe;
  }
  .gpu-row.on .gpu-ic { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .gpu-info { display: flex; flex-direction: column; gap: 7px; min-width: 0; flex: 1; }
  .gpu-title-line strong { font-size: 0.95rem; color: #f8fafc; }
  .gpu-meta { font-size: 0.74rem; color: #94a3b8; }
  .gpu-meta.warn { color: #fcd34d; }
  .gpu-tech { font-size: 0.7rem; color: var(--dim); }
  .gpu-title-line { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .gpu-fmt-pills { display: flex; gap: 6px; flex-wrap: wrap; }
  .gpu-ctrl { display: flex; align-items: center; gap: 12px; }
  .gpu-wk-lbl { display: inline-flex; align-items: center; gap: 7px; font-size: 0.76rem; color: var(--muted); }
  .gpu-wk-sel { width: 96px; height: 34px; padding: 0 8px; font-size: 0.8rem; }
  .docker-drawer { padding: 0; }
  .docker-acts { display: flex; justify-content: flex-end; }
  .docker-pre {
    margin: 0; padding: 13px 15px; border-radius: 10px; overflow-x: auto;
    background: rgba(7, 11, 22, 0.82); border: 1px solid rgba(99, 102, 241, 0.2);
    color: #cbd5e1; font-size: 0.76rem; line-height: 1.5; font-family: var(--font-mono, monospace);
  }
  .job-empty {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 8px;
    padding: 34px 18px; border-radius: 13px;
    background: rgba(15, 23, 42, 0.45); border: 1px dashed rgba(148, 163, 184, 0.24);
  }
  .job-empty-ic {
    display: grid; place-items: center; width: 54px; height: 54px; border-radius: 50%;
    background: rgba(99, 102, 241, 0.14); color: #a5b4fc;
  }
  .job-empty strong { font-size: 0.95rem; color: #f8fafc; }
  .job-empty p { margin: 0; max-width: 460px; font-size: 0.82rem; color: var(--muted); line-height: 1.5; }
</style>
