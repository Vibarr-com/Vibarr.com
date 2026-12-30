<script>
  import { onMount, onDestroy } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import {
    Cpu, Zap, Star, RefreshCw, Save, CheckCircle2, AlertTriangle,
    Activity, StopCircle, Sliders, Tv, Sparkles,
  } from '@lucide/svelte';

  let {
    onNotice = () => {},
  } = $props();

  let loading = $state(true);
  let loaded = $state(false);
  let saving = $state(false);
  let stoppingId = $state('');
  let errMsg = $state('');
  let savedMsg = $state('');
  let loadSeq = 0;
  let savedTimer = null;

  let policy = $state({
    enabled: true,
    hw_mode: 'auto',
    balance_strategy: 'weighted',
    primary_gpu_id: '',
    gpu_allocations: [],
    allow_cpu_fallback: true,
    cpu_preset: 'veryfast',
    cpu_threads: 0,
    cpu_max_streams: 2,
    max_concurrent: 6,
    default_max_bitrate_kbps: 0,
    prefer_hevc_apple: true,
    hdr_tone_mapping: true,
    throttle_buffer_sec: 120,
  });

  let gpus = $state([]);
  let activeSessions = $state([]);
  let balancer = $state({ active_by_device: {}, active_cpu: 0, total_active: 0 });
  let ffmpegAvailable = $state(true);
  let toneMapAvailable = $state(true);

  const HW_MODES = [
    { id: 'auto', label: 'Auto (Best GPU)', hint: 'Uses detected GPUs automatically and falls back to CPU if allowed.' },
    { id: 'selected', label: 'Selected GPU(s)', hint: 'Uses only the GPUs you enable below with your exact load-balance weights.' },
    { id: 'cpu_only', label: 'CPU Only', hint: 'Software H.264 transcoding only — ignores hardware GPUs.' },
    { id: 'remux_only', label: 'Direct Stream Only', hint: 'Lossless container & AAC audio remux only — never re-encodes video.' },
  ];

  const STRATEGIES = [
    { id: 'weighted', label: 'Weighted Percentage Split', desc: 'Splits streams across enabled GPUs by the exact percentage weights you choose (e.g. 80% strong primary / 20% secondary).' },
    { id: 'primary_overflow', label: 'Strong Primary + Overflow', desc: 'Sends all streams to your Primary GPU up to its stream cap, then overflows smoothly to secondary GPUs.' },
    { id: 'least_loaded', label: 'Auto Least-Loaded', desc: 'Always picks the enabled GPU with the lowest active utilization ratio.' },
  ];

  const BITRATE_OPTIONS = [
    { kbps: 0, label: 'Auto / Unlimited (Original)' },
    { kbps: 20000, label: '20 Mbps (4K / High)' },
    { kbps: 12000, label: '12 Mbps (1080p High)' },
    { kbps: 8000, label: '8 Mbps (1080p Standard)' },
    { kbps: 4000, label: '4 Mbps (720p Mobile)' },
    { kbps: 1500, label: '1.5 Mbps (480p Saver)' },
  ];

  // Merge detected hardware GPUs with saved per-GPU allocations.
  function syncAllocations(detectedGpus, savedAllocs, primaryId) {
    const hwList = (detectedGpus || []).filter((g) => g && g.id && g.backend !== 'software' && g.id !== 'cpu');
    const byId = new Map((savedAllocs || []).map((a) => [a.device_id, a]));
    const out = [];
    for (let i = 0; i < hwList.length; i++) {
      const g = hwList[i];
      const existing = byId.get(g.id);
      if (existing) {
        out.push({
          device_id: g.id,
          enabled: existing.enabled !== false,
          weight_pct: Math.min(100, Math.max(0, Number(existing.weight_pct ?? 50))),
          max_streams: Math.min(16, Math.max(1, Number(existing.max_streams || 4))),
        });
      } else {
        const defaultW = hwList.length === 1 ? 100 : (i === 0 ? 70 : Math.max(10, Math.round(30 / Math.max(1, hwList.length - 1))));
        out.push({
          device_id: g.id,
          enabled: g.available !== false,
          weight_pct: defaultW,
          max_streams: 4,
        });
      }
    }
    // A card can be missing only for now (driver not loaded, device unplugged), so its settings stay.
    const missing = (savedAllocs || []).filter((a) => !out.some((o) => o.device_id === a.device_id));
    return { allocations: [...out, ...missing], primaryId: primaryId || out[0]?.device_id || '' };
  }

  const hwGpus = $derived((gpus || []).filter((g) => g && g.id && g.backend !== 'software' && g.id !== 'cpu'));

  const totalEnabledWeight = $derived.by(() => {
    let sum = 0;
    for (const a of policy.gpu_allocations || []) {
      if (a.enabled && gpuMeta(a.device_id)) sum += Math.max(0, Number(a.weight_pct) || 0);
    }
    return sum;
  });

  function effectiveSharePct(alloc) {
    if (!alloc?.enabled || !gpuMeta(alloc.device_id)) return 0;
    const enabledList = (policy.gpu_allocations || []).filter((a) => a.enabled && gpuMeta(a.device_id));
    if (enabledList.length === 0) return 0;
    if (totalEnabledWeight <= 0) return Math.round(100 / enabledList.length);
    return Math.round(((Number(alloc.weight_pct) || 0) / totalEnabledWeight) * 100);
  }

  function applySplitPreset(mode) {
    const all = (policy.gpu_allocations || []).map((a) => ({ ...a }));
    const list = all.filter((a) => gpuMeta(a.device_id));
    if (list.length === 0) return;
    const primaryIdx = Math.max(0, list.findIndex((a) => a.device_id === policy.primary_gpu_id));
    if (mode === '80-20') {
      const others = list.length - 1;
      for (let i = 0; i < list.length; i++) {
        list[i].enabled = true;
        if (i === primaryIdx) {
          list[i].weight_pct = others > 0 ? 80 : 100;
        } else {
          list[i].weight_pct = Math.max(1, Math.round(20 / others));
        }
      }
    } else if (mode === 'even') {
      const share = Math.max(1, Math.round(100 / list.length));
      for (const a of list) {
        a.enabled = true;
        a.weight_pct = share;
      }
    }
    policy.gpu_allocations = all;
    policy.balance_strategy = 'weighted';
  }

  function gpuMeta(deviceId) {
    return hwGpus.find((g) => g.id === deviceId) || null;
  }

  function activeCountFor(deviceId) {
    return Number(balancer?.active_by_device?.[deviceId] || 0);
  }

  function backendLabel(backend) {
    switch (String(backend || '').toLowerCase()) {
      case 'nvenc': return 'NVIDIA NVENC';
      case 'qsv': return 'Intel QSV';
      case 'vaapi': return 'VA-API';
      case 'videotoolbox': return 'Apple VideoToolbox';
      case 'software': return 'CPU Software';
      default: return String(backend || 'Auto').toUpperCase();
    }
  }

  async function loadSettings() {
    const seq = ++loadSeq;
    loading = true;
    errMsg = '';
    try {
      const res = await fetch('/api/v1/player/transcode/settings');
      if (seq !== loadSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq === loadSeq) errMsg = d.detail || t('Could not load live transcoding settings.');
        return;
      }
      const data = await res.json();
      if (seq !== loadSeq) return;
      gpus = Array.isArray(data.gpus) ? data.gpus : [];
      activeSessions = Array.isArray(data.active_sessions) ? data.active_sessions : [];
      balancer = data.balancer || { active_by_device: {}, active_cpu: 0, total_active: 0 };
      ffmpegAvailable = data.ffmpeg_available !== false;
      toneMapAvailable = data.tone_mapping_available !== false;
      const p = data.policy || {};
      const synced = syncAllocations(gpus, p.gpu_allocations || [], p.primary_gpu_id || '');
      policy = {
        enabled: p.enabled !== false,
        hw_mode: p.hw_mode || 'auto',
        balance_strategy: p.balance_strategy || 'weighted',
        primary_gpu_id: synced.primaryId,
        gpu_allocations: synced.allocations,
        allow_cpu_fallback: p.allow_cpu_fallback !== false,
        cpu_preset: p.cpu_preset || 'veryfast',
        cpu_threads: Number(p.cpu_threads || 0),
        cpu_max_streams: Number(p.cpu_max_streams || 2),
        max_concurrent: Number(p.max_concurrent || 6),
        default_max_bitrate_kbps: Number(p.default_max_bitrate_kbps || 0),
        prefer_hevc_apple: p.prefer_hevc_apple !== false,
        hdr_tone_mapping: p.hdr_tone_mapping !== false,
        throttle_buffer_sec: Number(p.throttle_buffer_sec || 120),
      };
      loaded = true;
    } catch {
      if (seq === loadSeq) errMsg = t('Network error loading live transcoding settings.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function refreshLiveSessions() {
    try {
      const res = await fetch('/api/v1/player/transcode/settings');
      if (!res.ok) return;
      const data = await res.json();
      gpus = Array.isArray(data.gpus) ? data.gpus : gpus;
      activeSessions = Array.isArray(data.active_sessions) ? data.active_sessions : activeSessions;
      balancer = data.balancer || balancer;
    } catch {}
  }

  async function saveSettings() {
    if (!loaded || saving) return;
    saving = true;
    errMsg = '';
    savedMsg = '';
    clearTimeout(savedTimer);
    try {
      const body = {
        enabled: Boolean(policy.enabled),
        hw_mode: policy.hw_mode,
        balance_strategy: policy.balance_strategy,
        primary_gpu_id: policy.primary_gpu_id || '',
        gpu_allocations: (policy.gpu_allocations || []).map((a) => ({
          device_id: a.device_id,
          enabled: Boolean(a.enabled),
          weight_pct: Math.min(100, Math.max(0, Math.round(Number(a.weight_pct) || 0))),
          max_streams: Math.min(16, Math.max(1, Math.round(Number(a.max_streams) || 4))),
        })),
        allow_cpu_fallback: Boolean(policy.allow_cpu_fallback),
        cpu_preset: policy.cpu_preset,
        cpu_threads: Math.min(32, Math.max(0, Math.round(Number(policy.cpu_threads) || 0))),
        cpu_max_streams: Math.min(8, Math.max(1, Math.round(Number(policy.cpu_max_streams) || 2))),
        max_concurrent: Math.min(32, Math.max(1, Math.round(Number(policy.max_concurrent) || 6))),
        default_max_bitrate_kbps: Math.max(0, Math.round(Number(policy.default_max_bitrate_kbps) || 0)),
        prefer_hevc_apple: Boolean(policy.prefer_hevc_apple),
        hdr_tone_mapping: Boolean(policy.hdr_tone_mapping),
        throttle_buffer_sec: Math.min(600, Math.max(30, Math.round(Number(policy.throttle_buffer_sec) || 120))),
      };
      const res = await fetch('/api/v1/player/transcode/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        errMsg = data.detail || t('Could not save live transcoding settings.');
        return;
      }
      gpus = Array.isArray(data.gpus) ? data.gpus : gpus;
      activeSessions = Array.isArray(data.active_sessions) ? data.active_sessions : activeSessions;
      balancer = data.balancer || balancer;
      savedMsg = t('Live transcoding & GPU balancing settings saved.');
      onNotice?.(savedMsg);
      savedTimer = setTimeout(() => { savedMsg = ''; }, 3500);
    } catch {
      errMsg = t('Network error saving live transcoding settings.');
    } finally {
      saving = false;
    }
  }

  async function stopSession(id) {
    if (!id || stoppingId) return;
    stoppingId = id;
    errMsg = '';
    try {
      const res = await fetch(`/api/v1/watch-stats/streams/${encodeURIComponent(`hls:${id}`)}/stop`, { method: 'POST' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errMsg = d.detail || t('Could not stop live playback session.');
        return;
      }
      await refreshLiveSessions();
    } catch {
      errMsg = t('Network error stopping live playback session.');
    } finally {
      stoppingId = '';
    }
  }

  onMount(loadSettings);
  onDestroy(() => {
    clearTimeout(savedTimer);
  });
</script>

<section class="v-card lts-root" aria-label={t('Live Playback Transcoding & Multi-GPU Balancing')}>
  <div class="lts-head">
    <div class="lts-head-left">
      <span class="lts-ic indigo"><Zap size={16} /></span>
      <div>
        <span class="lts-kicker">{t('LIVE PLAYBACK TRANSCODER & MULTI-GPU BALANCER')}</span>
        <h3>{t('Smart Direct Play, Remux & Hardware GPU Load Balancing')}</h3>
        <p class="lts-sub">
          {t('Automatically streams Direct Play when compatible, lossless Direct Stream (remux + AAC) when only container or audio differs, and hardware GPU or CPU live transcoding for iPhone, Safari, and any browser.')}
        </p>
      </div>
    </div>

    <div class="lts-head-acts">
      <button type="button" class="v-btn-ghost sm-p" onclick={loadSettings} disabled={loading}>
        <RefreshCw size={13} class={loading ? 'spin' : ''} /> {t('Refresh')}
      </button>
      <button type="button" class="v-btn sm-p" onclick={saveSettings} disabled={saving || loading || !loaded}>
        <Save size={13} /> {saving ? t('Saving…') : t('Save Transcoder')}
      </button>
    </div>
  </div>

  {#if errMsg}
    <div class="lts-banner err" role="alert"><AlertTriangle size={14} /> {errMsg}</div>
  {:else if savedMsg}
    <div class="lts-banner ok" role="status"><CheckCircle2 size={14} /> {savedMsg}</div>
  {/if}

  {#if !ffmpegAvailable}
    <div class="lts-banner warn" role="status">
      <AlertTriangle size={14} />
      {t('FFmpeg was not detected on this server. Direct Play still works, while live remuxing and transcoding require FFmpeg.')}
    </div>
  {/if}

  <!-- Master Toggle + Hardware Mode -->
  <div class="lts-top-grid">
    <div class="lts-panel">
      <div class="lts-toggle-row">
        <div>
          <strong>{t('Enable Live Playback Transcoding')}</strong>
          <p>{t('Allows Safari, iPhone/iPad, and desktop browsers to play MKV, DTS, TrueHD, 4K HDR, VC-1, and high-bitrate files seamlessly.')}</p>
        </div>
        <label class="v-switch">
          <input
            id="live-tc-enabled"
            name="live_tc_enabled"
            type="checkbox"
            bind:checked={policy.enabled}
          />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="lts-sep"></div>

      <div class="lts-field">
        <span class="lts-lbl">{t('Hardware Acceleration Mode')}</span>
        <div class="lts-seg-grid">
          {#each HW_MODES as m (m.id)}
            <button
              type="button"
              class="lts-mode-btn"
              class:active={policy.hw_mode === m.id} aria-pressed={policy.hw_mode === m.id}
              onclick={() => (policy.hw_mode = m.id)}
            >
              <strong>{t(m.label)}</strong>
              <span>{t(m.hint)}</span>
            </button>
          {/each}
        </div>
      </div>
    </div>

    <!-- Apple Safari & Quality Defaults -->
    <div class="lts-panel">
      <div class="lts-sec-mini"><Tv size={14} /> {t('APPLE SAFARI, HDR & STREAM LIMITS')}</div>

      <div class="lts-toggle-row compact">
        <div>
          <strong>{t('Prefer HEVC (hvc1) on Apple Safari / iOS')}</strong>
          <p>{t('Uses native hardware HEVC with hvc1 tagging for crisper 4K/1080p streams on iPhone, iPad, Mac, and Apple TV.')}</p>
        </div>
        <label class="v-switch">
          <input id="live-tc-hevc-apple" name="live_tc_hevc_apple" type="checkbox" bind:checked={policy.prefer_hevc_apple} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="lts-toggle-row compact">
        <div>
          <strong>{t('HDR → SDR Tone-Mapping')}</strong>
          <p>
            {toneMapAvailable
              ? t('Preserves natural color when converting HDR10, HLG, or Dolby Vision streams to 8-bit SDR.')
              : t('Tone-mapping filter (zscale) is unavailable in this FFmpeg build.')}
          </p>
        </div>
        <label class="v-switch">
          <input id="live-tc-tonemap" name="live_tc_tonemap" type="checkbox" bind:checked={policy.hdr_tone_mapping} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="lts-inline-fields">
        <label class="lts-input-grp" for="live-tc-max-concurrent">
          <span>{t('Max Concurrent Streams')}</span>
          <input id="live-tc-max-concurrent" name="live_tc_max_concurrent" type="number" min="1" max="32" class="v-input" bind:value={policy.max_concurrent} />
        </label>
        <label class="lts-input-grp" for="live-tc-bitrate">
          <span>{t('Default Max Bitrate')}</span>
          <select id="live-tc-bitrate" name="live_tc_bitrate" class="v-input" bind:value={policy.default_max_bitrate_kbps}>
            {#each BITRATE_OPTIONS as b (b.kbps)}
              <option value={b.kbps}>{t(b.label)}</option>
            {/each}
          </select>
        </label>
        <label class="lts-input-grp" for="live-tc-throttle">
          <span>{t('Throttle Buffer (sec)')}</span>
          <input id="live-tc-throttle" name="live_tc_throttle" type="number" min="30" max="600" step="10" class="v-input" bind:value={policy.throttle_buffer_sec} />
        </label>
      </div>
    </div>
  </div>

  <!-- GPU Inventory & Multi-GPU Weighted Load Balancing -->
  <div class="lts-panel lts-gpu-panel">
    <div class="lts-gpu-head">
      <div>
        <div class="lts-sec-mini"><Cpu size={14} /> {t('DETECTED GPUs & MULTI-GPU LOAD BALANCING')}</div>
        <p class="lts-sub">
          {hwGpus.length > 1
            ? t('Multiple GPUs detected — set your Strong Primary GPU and customize percentage load-balancing weights below.')
            : hwGpus.length === 1
              ? t('1 hardware GPU detected. If you add a second GPU later, percentage load balancing unlocks automatically.')
              : t('No hardware GPU detected in this environment. Pass /dev/dri or NVIDIA runtime in Docker to unlock GPU transcoding; CPU fallback is ready.')}
        </p>
      </div>
      {#if hwGpus.length > 1}
        <div class="lts-preset-row">
          <button type="button" class="lts-chip-btn" onclick={() => applySplitPreset('80-20')}>
            <Sparkles size={12} /> {t('80% / 20% Strong Primary')}
          </button>
          <button type="button" class="lts-chip-btn" onclick={() => applySplitPreset('even')}>
            {t('50% / 50% Even Split')}
          </button>
        </div>
      {/if}
    </div>

    {#if policy.gpu_allocations.length > 0}
      <!-- Load Balancing Strategy -->
      <div class="lts-strat-grid">
        {#each STRATEGIES as st (st.id)}
          <button
            type="button"
            class="lts-strat-btn"
            class:active={policy.balance_strategy === st.id} aria-pressed={policy.balance_strategy === st.id}
            onclick={() => (policy.balance_strategy = st.id)}
          >
            <strong>{t(st.label)}</strong>
            <span>{t(st.desc)}</span>
          </button>
        {/each}
      </div>

      <!-- GPU Allocation Cards -->
      <div class="lts-gpu-list">
        {#each policy.gpu_allocations as alloc, idx (alloc.device_id)}
          {@const meta = gpuMeta(alloc.device_id)}
          {@const isPrimary = policy.primary_gpu_id === alloc.device_id}
          {@const share = effectiveSharePct(alloc)}
          {@const activeCount = activeCountFor(alloc.device_id)}
          <div class="lts-gpu-card" class:primary={isPrimary} class:disabled={!alloc.enabled || !meta}>
            <div class="lts-gpu-top">
              <div class="lts-gpu-id">
                <label class="v-switch sm-sw">
                  <input
                    id={`live-gpu-en-${idx}`}
                    name={`live_gpu_en_${idx}`}
                    type="checkbox"
                    aria-label={t('Enable GPU')}
                    disabled={!meta}
                    bind:checked={alloc.enabled}
                  />
                  <span class="v-switch-track"></span>
                </label>
                <div>
                  <div class="lts-gpu-name-row">
                    <strong>{meta?.name || alloc.device_id}</strong>
                    <span class="lts-badge backend">{meta ? backendLabel(meta.backend) : t('Not detected')}</span>
                    {#if isPrimary}
                      <span class="lts-badge primary"><Star size={10} fill="currentColor" /> {t('Primary GPU')}</span>
                    {/if}
                  </div>
                  <div class="lts-gpu-meta tnum">
                    <code>{alloc.device_id}</code>
                    {#if meta?.memory_mb > 0}<span>{Math.round(meta.memory_mb / 1024)} GB VRAM</span>{/if}
                    {#if meta?.formats?.h264}<span class="lts-codec">H.264</span>{/if}
                    {#if meta?.formats?.hevc}<span class="lts-codec">HEVC</span>{/if}
                    {#if meta?.formats?.av1}<span class="lts-codec">AV1</span>{/if}
                    <span class="lts-active-pill" class:busy={activeCount > 0}>{activeCount} / {alloc.max_streams} {t('active')}</span>
                  </div>
                </div>
              </div>

              <button
                type="button"
                class="lts-star-btn"
                class:active={isPrimary} aria-pressed={isPrimary}
                disabled={!meta}
                onclick={() => (policy.primary_gpu_id = alloc.device_id)}
                title={t('Set as Strong Primary GPU')}
              >
                <Star size={13} fill={isPrimary ? 'currentColor' : 'none'} />
                {isPrimary ? t('Primary') : t('Make Primary')}
              </button>
            </div>

            <div class="lts-gpu-controls">
              <label class="lts-weight-box" for={`live-gpu-weight-${idx}`}>
                <div class="lts-weight-head">
                  <span>{t('Load Balance Weight')}</span>
                  <strong class="tnum">{alloc.weight_pct}% <small>({t('effective')} {share}%)</small></strong>
                </div>
                <input
                  id={`live-gpu-weight-${idx}`}
                  name={`live_gpu_weight_${idx}`}
                  type="range"
                  min="0"
                  max="100"
                  step="5"
                  disabled={!alloc.enabled || !meta}
                  bind:value={alloc.weight_pct}
                />
                <div class="lts-share-bar"><span style="width: {share}%"></span></div>
              </label>

              <label class="lts-input-grp compact-num" for={`live-gpu-max-${idx}`}>
                <span>{t('Max Streams')}</span>
                <input
                  id={`live-gpu-max-${idx}`}
                  name={`live_gpu_max_${idx}`}
                  type="number"
                  min="1"
                  max="16"
                  class="v-input"
                  disabled={!alloc.enabled || !meta}
                  bind:value={alloc.max_streams}
                />
              </label>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Active Live Transcode Sessions -->
  <div class="lts-panel">
    <div class="lts-gpu-head">
      <div class="lts-sec-mini">
        <Activity size={14} /> {t('ACTIVE LIVE TRANSCODES')}
        <span class="lts-active-pill tnum" class:busy={activeSessions.length > 0}>{activeSessions.length} {t('live')}</span>
      </div>
    </div>
    {#if activeSessions.length === 0}
      <div class="lts-empty">
        <p>{t('No active live transcode or remux sessions right now.')}</p>
        <span>{t('When someone watches a stream that needs remuxing or GPU/CPU transcoding, you can monitor its assigned GPU and stop it here.')}</span>
      </div>
    {:else}
      <div class="lts-sess-list">
        {#each activeSessions as s (s.id)}
          <div class="lts-sess-row">
            <div class="lts-sess-info">
              <div class="lts-sess-top">
                <strong>{s.username || 'Viewer'}</strong>
                <span class="lts-badge backend">{s.mode === 'direct_stream' ? t('Direct Stream') : backendLabel(s.worker_backend)}</span>
                {#if s.codec}<span class="lts-codec">{s.codec.toUpperCase()}</span>{/if}
              </div>
              <span class="lts-sess-path">{s.rel_path}</span>
              {#if s.worker_name}
                <span class="lts-sess-worker">{s.worker_name}</span>
              {/if}
            </div>
            <button
              type="button"
              class="v-btn-ghost sm-p danger-act"
              disabled={stoppingId === s.id}
              onclick={() => stopSession(s.id)}
              title={t('Stop live transcode session')}
            >
              <StopCircle size={13} /> {t('Stop')}
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Advanced CPU Fallback Controls (collapsed by default) -->
  <details class="lts-adv-details">
    <summary class="lts-adv-summary">
      <span><Sliders size={14} /> {t('Advanced')} — {t('CPU FALLBACK TRANSCODING')}</span>
      <span class="lts-adv-hint">{policy.allow_cpu_fallback ? `${t('On')} · ${policy.cpu_preset}` : t('Off')}</span>
    </summary>
    <div class="lts-panel lts-adv-body">
      <div class="lts-toggle-row compact">
        <div>
          <strong>{t('Allow CPU Transcode Fallback')}</strong>
          <p>{t('If all GPUs are busy, unavailable, or lack a codec, fall back to software CPU encoding instead of failing playback.')}</p>
        </div>
        <label class="v-switch">
          <input id="live-tc-cpu-fallback" name="live_tc_cpu_fallback" type="checkbox" bind:checked={policy.allow_cpu_fallback} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="lts-inline-fields">
        <label class="lts-input-grp" for="live-tc-cpu-preset">
          <span>{t('CPU Speed Preset')}</span>
          <select id="live-tc-cpu-preset" name="live_tc_cpu_preset" class="v-input" bind:value={policy.cpu_preset}>
            <option value="ultrafast">{t('Ultrafast (Lowest CPU)')}</option>
            <option value="superfast">{t('Superfast')}</option>
            <option value="veryfast">{t('Veryfast (Recommended)')}</option>
            <option value="faster">{t('Faster')}</option>
            <option value="fast">{t('Fast (Higher Quality)')}</option>
          </select>
        </label>
        <label class="lts-input-grp" for="live-tc-cpu-threads">
          <span>{t('CPU Threads (0 = Auto)')}</span>
          <input id="live-tc-cpu-threads" name="live_tc_cpu_threads" type="number" min="0" max="32" class="v-input" bind:value={policy.cpu_threads} />
        </label>
        <label class="lts-input-grp" for="live-tc-cpu-max">
          <span>{t('Max CPU Streams')}</span>
          <input id="live-tc-cpu-max" name="live_tc_cpu_max" type="number" min="1" max="8" class="v-input" bind:value={policy.cpu_max_streams} />
        </label>
      </div>
    </div>
  </details>
</section>

<style>
  .lts-root {
    display: flex;
    flex-direction: column;
    gap: 16px;
    border-color: rgba(99, 102, 241, 0.28);
  }
  .lts-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
  }
  .lts-head-left {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    max-width: 780px;
  }
  .lts-ic {
    width: 34px;
    height: 34px;
    border-radius: 10px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }
  .lts-ic.indigo { background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.3); }
  .lts-kicker {
    display: block;
    font-size: 0.7rem;
    font-weight: 700;
    letter-spacing: 0.08em;
    color: #818cf8;
  }
  .lts-head h3 {
    margin: 2px 0 4px;
    font-size: 1.05rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .lts-sub {
    margin: 0;
    font-size: 0.81rem;
    color: #94a3b8;
    line-height: 1.45;
  }
  .lts-head-acts {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .lts-banner {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 12px;
    border-radius: 10px;
    font-size: 0.82rem;
    font-weight: 600;
  }
  .lts-banner.ok { background: rgba(16, 185, 129, 0.14); border: 1px solid rgba(52, 211, 153, 0.34); color: #6ee7b7; }
  .lts-banner.err { background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(248, 113, 113, 0.34); color: #fca5a5; }
  .lts-banner.warn { background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(251, 191, 36, 0.34); color: #fcd34d; }

  .lts-top-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 14px;
  }
  .lts-panel {
    padding: 14px 16px;
    border-radius: 12px;
    background: rgba(11, 18, 32, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .lts-sec-mini {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    font-size: 0.72rem;
    font-weight: 700;
    letter-spacing: 0.08em;
    color: #cbd5e1;
  }
  .lts-toggle-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 14px;
  }
  .lts-toggle-row strong {
    display: block;
    font-size: 0.88rem;
    color: #f1f5f9;
    margin-bottom: 2px;
  }
  .lts-toggle-row p {
    margin: 0;
    font-size: 0.79rem;
    color: #94a3b8;
    line-height: 1.4;
  }
  .lts-sep {
    height: 1px;
    background: rgba(148, 163, 184, 0.12);
  }
  .lts-lbl {
    display: block;
    font-size: 0.76rem;
    font-weight: 700;
    color: #cbd5e1;
    margin-bottom: 8px;
  }
  .lts-seg-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
  .lts-mode-btn, .lts-strat-btn {
    text-align: left;
    padding: 9px 11px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.16);
    color: #cbd5e1;
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: 3px;
    transition: border-color 0.15s ease, background 0.15s ease;
  }
  .lts-mode-btn strong, .lts-strat-btn strong {
    font-size: 0.82rem;
    color: #f8fafc;
  }
  .lts-mode-btn span, .lts-strat-btn span {
    font-size: 0.73rem;
    color: #94a3b8;
    line-height: 1.35;
  }
  .lts-mode-btn.active, .lts-strat-btn.active {
    background: rgba(99, 102, 241, 0.18);
    border-color: rgba(129, 140, 248, 0.65);
  }
  .lts-inline-fields {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 10px;
    margin-top: auto;
  }
  .lts-input-grp {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .lts-input-grp span {
    font-size: 0.74rem;
    font-weight: 600;
    color: #94a3b8;
  }
  .lts-gpu-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }
  .lts-preset-row {
    display: flex;
    align-items: center;
    gap: 7px;
    flex-wrap: wrap;
  }
  .lts-chip-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 6px 10px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.35);
    background: rgba(99, 102, 241, 0.14);
    color: #c7d2fe;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
  }
  .lts-chip-btn:hover { background: rgba(99, 102, 241, 0.24); }
  .lts-strat-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 9px;
  }
  .lts-gpu-list {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .lts-gpu-card {
    padding: 12px 14px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.82);
    border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .lts-gpu-card.primary {
    border-color: rgba(251, 191, 36, 0.45);
    box-shadow: inset 0 0 0 1px rgba(251, 191, 36, 0.12);
  }
  .lts-gpu-card.disabled {
    opacity: 0.6;
  }
  .lts-gpu-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .lts-gpu-id {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .lts-gpu-name-row {
    display: flex;
    align-items: center;
    gap: 7px;
    flex-wrap: wrap;
  }
  .lts-gpu-name-row strong {
    font-size: 0.9rem;
    color: #f8fafc;
  }
  .lts-gpu-meta {
    display: flex;
    align-items: center;
    gap: 7px;
    flex-wrap: wrap;
    margin-top: 3px;
    font-size: 0.74rem;
    color: #94a3b8;
  }
  .lts-gpu-meta code {
    color: #cbd5e1;
    background: rgba(30, 41, 59, 0.8);
    padding: 1px 5px;
    border-radius: 5px;
  }
  .lts-badge {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 7px;
    border-radius: 999px;
    font-size: 0.69rem;
    font-weight: 700;
  }
  .lts-badge.backend { background: rgba(56, 189, 248, 0.15); color: #7dd3fc; border: 1px solid rgba(56, 189, 248, 0.3); }
  .lts-badge.primary { background: rgba(245, 158, 11, 0.18); color: #fcd34d; border: 1px solid rgba(251, 191, 36, 0.4); }
  .lts-codec {
    padding: 1px 6px;
    border-radius: 5px;
    background: rgba(99, 102, 241, 0.16);
    color: #c7d2fe;
    font-size: 0.68rem;
    font-weight: 700;
  }
  .lts-active-pill {
    padding: 2px 7px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.14);
    color: #94a3b8;
    font-size: 0.7rem;
    font-weight: 700;
  }
  .lts-active-pill.busy {
    background: rgba(16, 185, 129, 0.18);
    color: #6ee7b7;
  }
  .lts-star-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 6px 10px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.65);
    color: #cbd5e1;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
  }
  .lts-star-btn.active {
    background: rgba(245, 158, 11, 0.18);
    border-color: rgba(251, 191, 36, 0.5);
    color: #fcd34d;
  }
  .lts-gpu-controls {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 130px;
    gap: 14px;
    align-items: center;
  }
  .lts-weight-box {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .lts-weight-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 0.76rem;
    color: #94a3b8;
  }
  .lts-weight-head strong { color: #e2e8f0; }
  .lts-weight-head small { color: #818cf8; font-weight: 600; }
  .lts-share-bar {
    height: 5px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.16);
    overflow: hidden;
  }
  .lts-share-bar span {
    display: block;
    height: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, #6366f1, #38bdf8);
    transition: width 0.2s ease;
  }
  .lts-empty {
    padding: 16px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.5);
    border: 1px dashed rgba(148, 163, 184, 0.18);
  }
  .lts-empty p { margin: 0 0 4px; font-size: 0.84rem; font-weight: 600; color: #cbd5e1; }
  .lts-empty span { font-size: 0.77rem; color: #94a3b8; }
  .lts-sess-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .lts-sess-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 9px 11px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .lts-sess-info {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .lts-sess-top {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    font-size: 0.82rem;
    color: #f8fafc;
  }
  .lts-sess-path {
    font-size: 0.75rem;
    color: #94a3b8;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .lts-sess-worker {
    font-size: 0.72rem;
    color: #7dd3fc;
  }
  .danger-act { color: #fca5a5; }
  @media (max-width: 960px) {
    .lts-top-grid, .lts-strat-grid, .lts-inline-fields {
      grid-template-columns: 1fr;
    }
    .lts-gpu-controls {
      grid-template-columns: 1fr;
    }
  }
  .lts-adv-details {
    border-radius: 12px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.45);
  }
  .lts-adv-summary {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 11px 14px; cursor: pointer; list-style: none;
    font-size: 0.8rem; font-weight: 700; color: #cbd5e1;
  }
  .lts-adv-summary::-webkit-details-marker { display: none; }
  .lts-adv-summary span:first-child { display: inline-flex; align-items: center; gap: 7px; }
  .lts-adv-hint { font-size: 0.74rem; color: #94a3b8; font-weight: 600; }
  .lts-adv-body { border: none; background: transparent; padding-top: 0; }
</style>
