<script>
  import { t } from '../lib/i18n.svelte.js';
  import { formatBytes, downloadTextFile } from '../lib/format.js';
  import { apiGet, apiPatch, apiPost, apiErrorMessage } from '../lib/api/client.js';
  import { onMount, onDestroy, tick } from 'svelte';
  import {
    ArrowLeft, Terminal, Search, Download, Pause, Play, Trash2,
    SlidersHorizontal, Save, PlugZap, CheckCircle2, AlertTriangle, HardDrive
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';

  let { onBack, onNotice } = $props();

  let subTab = $state('console'); // 'console' | 'policy'
  let lines = $state([]);
  let minLevel = $state('');
  let query = $state('');
  let follow = $state(true);
  let connected = $state(false);
  let streamClosed = $state(false);
  let consoleEl = $state(null);
  let es = null;

  // Bounded Log Management & Remote Log Shipping state
  let logStatus = $state(null);
  let cfg = $state({
    min_level: 'info',
    file_enabled: true,
    max_file_mb: 10,
    max_backups: 3,
    retention_days: 7,
    sink_type: 'none',
    sink_target: '',
    sink_token: '',
    clear_sink_token: false,
    has_sink_token: false,
  });
  let savingCfg = $state(false);
  let clearing = $state(false);
  let testingSink = $state(false);
  let sinkTestRes = $state(null);

  const maxFileOptions = [
    { value: 5, label: '5 MB per file' },
    { value: 10, label: '10 MB per file (Recommended)' },
    { value: 25, label: '25 MB per file' },
    { value: 50, label: '50 MB per file (Hard Max)' },
  ];
  const backupOptions = [
    { value: 0, label: '0 rotated backups (Current file only)' },
    { value: 1, label: '1 rotated backup' },
    { value: 3, label: '3 rotated backups (Recommended)' },
    { value: 5, label: '5 rotated backups' },
    { value: 10, label: '10 rotated backups (Hard Max)' },
  ];
  const retentionOptions = [
    { value: 3, label: '3 days' },
    { value: 7, label: '7 days (Recommended)' },
    { value: 14, label: '14 days' },
    { value: 30, label: '30 days (Hard Max)' },
  ];

  const sinkPlaceholders = {
    syslog_udp: '192.168.1.10:514',
    syslog_tcp: '192.168.1.10:514',
    loki: 'http://loki:3100/loki/api/v1/push',
    seq: 'http://seq:5341/api/events/raw',
    http_json: 'https://logs.example.com/ingest',
  };

  const sinkPresets = [
    { type: 'syslog_udp', label: 'Syslog UDP :514', target: '192.168.1.10:514' },
    { type: 'syslog_tcp', label: 'Syslog TCP :514', target: '192.168.1.10:514' },
    { type: 'loki', label: 'Grafana Loki', target: 'http://loki:3100/loki/api/v1/push' },
    { type: 'seq', label: 'Seq (CLEF)', target: 'http://seq:5341/api/events/raw' },
    { type: 'http_json', label: 'Custom HTTP JSON', target: 'https://logs.example.com/ingest' },
  ];

  function applySinkPreset(p) {
    cfg.sink_type = p.type;
    if (!cfg.sink_target.trim() || Object.values(sinkPlaceholders).includes(cfg.sink_target.trim())) {
      cfg.sink_target = p.target;
    }
    sinkTestRes = null;
  }

  const rank = { debug: 0, info: 1, warn: 2, error: 3 };

  const visibleLines = $derived.by(() => {
    const minR = minLevel ? (rank[minLevel] ?? -1) : -1;
    const q = query.trim().toLowerCase();
    return lines.filter((l) => {
      if (minR >= 0 && (rank[l.level] ?? 1) < minR) return false;
      if (q) {
        const hay = `${l.level} ${l.source || ''} ${l.msg || ''} ${l.attrs ? JSON.stringify(l.attrs) : ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  });

  function formatAttrs(attrs) {
    if (!attrs || typeof attrs !== 'object') return '';
    return Object.entries(attrs).map(([k, v]) => `${k}=${typeof v === 'object' ? JSON.stringify(v) : v}`).join(' ');
  }

  function downloadLog() {
    const text = visibleLines.map((l) => {
      const a = formatAttrs(l.attrs);
      return `${l.ts} [${(l.level || 'info').toUpperCase()}] ${l.msg}${a ? ' ' + a : ''}`;
    }).join('\n') + '\n';
    downloadTextFile(`vibarr_logs_${new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')}.log`, text);
  }

  async function loadLogConfig() {
    try {
      const st = await apiGet('/api/v1/system/logs/config');
      logStatus = st;
      cfg = { ...st.config, sink_token: '', clear_sink_token: false };
    } catch (e) {
      onNotice?.(apiErrorMessage(e, 'Unable to load log policy.'));
    }
  }

  async function saveLogConfig(e) {
    e?.preventDefault?.();
    if (!logStatus || savingCfg) return;
    savingCfg = true;
    sinkTestRes = null;
    try {
      const data = await apiPatch('/api/v1/system/logs/config', cfg);
      logStatus = data;
      cfg = { ...data.config, sink_token: '', clear_sink_token: false };
      onNotice?.('Bounded log policy & remote sink saved.');
    } catch (ex) {
      onNotice?.(apiErrorMessage(ex, 'Failed to save log policy.'));
    } finally {
      savingCfg = false;
    }
  }

  let confirmClearLogs = $state(false);
  let clearConfirmTimer = null;
  const seenSeqs = new Set();

  async function clearServerLogs() {
    if (!confirmClearLogs) {
      confirmClearLogs = true;
      if (clearConfirmTimer) clearTimeout(clearConfirmTimer);
      clearConfirmTimer = setTimeout(() => {
        confirmClearLogs = false;
        clearConfirmTimer = null;
      }, 4500);
      return;
    }
    if (clearConfirmTimer) {
      clearTimeout(clearConfirmTimer);
      clearConfirmTimer = null;
    }
    confirmClearLogs = false;
    clearing = true;
    try {
      const data = await apiPost('/api/v1/system/logs/clear');
      logStatus = data;
      lines = [];
      seenSeqs.clear();
      onNotice?.('Cleared in-memory ring and truncated disk log files.');
    } catch (ex) {
      onNotice?.(apiErrorMessage(ex, 'Failed to clear logs.'));
    } finally {
      clearing = false;
    }
  }

  let sinkTestSeq = 0;

  async function testRemoteSink() {
    const seq = ++sinkTestSeq;
    const reqType = cfg.sink_type;
    const reqTarget = cfg.sink_target;
    testingSink = true;
    sinkTestRes = null;
    try {
      const res = await apiPost('/api/v1/system/logs/test-sink', {
        sink_type: reqType,
        sink_target: reqTarget,
        sink_token: cfg.sink_token,
      });
      if (seq !== sinkTestSeq || cfg.sink_type !== reqType || cfg.sink_target !== reqTarget) return;
      sinkTestRes = res;
    } catch (ex) {
      if (seq !== sinkTestSeq || cfg.sink_type !== reqType || cfg.sink_target !== reqTarget) return;
      sinkTestRes = { ok: false, detail: apiErrorMessage(ex, 'Network error testing remote log server.') };
    } finally {
      if (seq === sinkTestSeq) testingSink = false;
    }
  }

  async function appendEntry(entry) {
    if (!entry) return;
    const key = `${entry.ts || ''}|${entry.seq}`;
    if (seenSeqs.has(key)) return;
    seenSeqs.add(key);
    const next = [...lines, entry];
    if (next.length > 2000) {
      const dropped = next.splice(0, next.length - 2000);
      for (const d of dropped) seenSeqs.delete(`${d.ts || ''}|${d.seq}`);
    }
    lines = next;
    if (follow && consoleEl) {
      await tick();
      consoleEl.scrollTop = consoleEl.scrollHeight;
    }
  }

  function connectLogStream() {
    if (es) es.close();
    connected = false;
    streamClosed = false;
    es = new EventSource('/api/v1/system/logs/stream');
    es.onopen = () => {
      connected = true;
      streamClosed = false;
    };
    es.onerror = () => {
      connected = false;
      if (es && es.readyState === EventSource.CLOSED) {
        streamClosed = true;
      }
    };
    es.addEventListener('log', (e) => {
      try {
        appendEntry(JSON.parse(e.data));
      } catch {}
    });
  }

  onMount(() => {
    loadLogConfig();
    connectLogStream();
  });

  onDestroy(() => {
    if (clearConfirmTimer) clearTimeout(clearConfirmTimer);
    if (es) es.close();
  });
</script>

<div class="lg-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><Terminal size={14} class="c-ic" /> {t('Maintenance')} <span class="c-sep">›</span> <strong>{t('Live Logs')}</strong></span>
    </div>
    <div class="lg-actions">
      {#if logStatus}
        <span class="v-pill tnum"><HardDrive size={12} /> {t('Disk:')} {formatBytes(logStatus.disk_bytes, { minUnit: 'KB', zero: '0 KB' })} ({logStatus.disk_files} {t(logStatus.disk_files === 1 ? 'file' : 'files')})</span>
      {/if}
      <span class="stream-pill" class:on={connected}><span class="dot"></span>{connected ? 'Live SSE' : streamClosed ? t('Disconnected') : 'Reconnecting…'}</span>
      {#if streamClosed}
        <button type="button" class="v-btn-ghost sm-b" onclick={connectLogStream}>{t('Reconnect')}</button>
      {/if}
      <button type="button" class="v-btn-ghost sm-b" onclick={downloadLog} disabled={visibleLines.length === 0}><Download size={13} /> Download .log</button>
      <button type="button" class="v-btn-ghost sm-b" class:warn-confirm={confirmClearLogs} onclick={clearServerLogs} disabled={clearing}>
        <Trash2 size={13} /> {clearing ? 'Clearing…' : confirmClearLogs ? 'Confirm Clear?' : 'Clear Logs'}
      </button>
    </div>
  </div>

  <!-- Sub-tabs: Live Console vs Bounded Retention & Remote Log Server -->
  <div class="v-seg" role="tablist">
    <button type="button" role="tab" aria-selected={subTab === 'console'} class:active={subTab === 'console'} onclick={() => (subTab = 'console')}>
      <Terminal size={14} /> Live Console
    </button>
    <button type="button" role="tab" aria-selected={subTab === 'policy'} class:active={subTab === 'policy'} onclick={() => { subTab = 'policy'; if (!logStatus) loadLogConfig(); }}>
      <SlidersHorizontal size={14} /> Log Limits &amp; Remote Log Server
    </button>
  </div>

  {#if subTab === 'console'}
    <section class="v-card lg-toolbar">
      <div class="lvl-row">
        {#each [['', 'All'], ['debug', 'Debug+'], ['info', 'Info+'], ['warn', 'Warn+'], ['error', 'Error']] as [val, lbl]}
          <button type="button" class="lvl-chip {val || 'all'}" class:active={minLevel === val} aria-pressed={minLevel === val} onclick={() => (minLevel = val)}>{lbl}</button>
        {/each}
      </div>
      <label class="search-box">
        <Search size={14} class="s-ic" />
        <input id="logs-filter-q" name="logs_q" class="v-input s-in" type="search" aria-label={t('Filter logs')} placeholder="Filter log messages or attributes…" bind:value={query} />
      </label>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => (follow = !follow)}>
        {#if follow}<Pause size={13} /> Pause{:else}<Play size={13} /> Follow{/if}
      </button>
      <span class="count-lbl tnum">{visibleLines.length} / {lines.length} {t('lines')}</span>
    </section>

    <section class="v-card console-card">
      <div class="console-body" bind:this={consoleEl}>
        {#if visibleLines.length === 0}
          <div class="console-empty">
            {#if lines.length > 0}
              No log lines match your active filter.
              <button type="button" class="v-btn-ghost sm-b" style="margin-left: 8px;" onclick={() => { minLevel = ''; query = ''; }}>Clear Filters</button>
            {:else}
              Waiting for structured log entries… (API keys &amp; passwords are scrubbed automatically)
            {/if}
          </div>
        {:else}
          {#each visibleLines as l (`${l.ts || ''}|${l.seq}`)}
            <div class="log-line">
              <span class="l-ts tnum">{l.ts?.slice(11, 23) || ''}</span>
              <span class="l-lvl {l.level || 'info'}">{(l.level || 'info').toUpperCase().padEnd(5, ' ')}</span>
              <span class="l-msg">{l.msg}</span>
              {#if l.attrs}<span class="l-attrs">{formatAttrs(l.attrs)}</span>{/if}
            </div>
          {/each}
        {/if}
      </div>
    </section>

  {:else}
    <form class="policy-stack" onsubmit={saveLogConfig}>
      <!-- 1. Bounded Local Disk Rotation -->
      <section class="v-card">
        <div class="sec-head">
          <div>
            <h3>Common-Sense Local Log Limits</h3>
            <p class="sub">Logs rotate atomically under strict hard ceilings (max 50 MB × 10 backups) and scrub API keys, tokens, and passwords before writing.</p>
          </div>
          <span class="v-pill emerald tnum">{t('Max Cap:')} {cfg.max_file_mb * (cfg.max_backups + 1)} MB</span>
        </div>

        <div class="toggle-row">
          <div>
            <strong>Write Rotating Disk Log (<code>vibarr.log</code>)</strong>
            <p class="sub">Turn off to keep logs in memory + stdout only (ideal for Docker journald/Loki drivers).</p>
          </div>
          <label class="v-switch">
            <input id="log-file-enabled" aria-label="{t('Write Rotating Disk Log')} (vibarr.log)" name="log_file_enabled" type="checkbox" bind:checked={cfg.file_enabled} />
            <span class="v-switch-track"></span>
          </label>
        </div>

        <div class="form-grid-2" style="margin-top: 14px;">
          <label class="v-field">
            <span class="v-field-label">Minimum Log Level</span>
            <select id="log-min-level" name="log_min_level" class="v-input" bind:value={cfg.min_level}>
              <option value="info">{t('Info (Recommended — clean signal)')}</option>
              <option value="warn">{t('Warn & Error Only (Minimal)')}</option>
              <option value="error">{t('Errors Only')}</option>
              <option value="debug">{t('Debug (Verbose troubleshooting)')}</option>
            </select>
          </label>
          <div class="v-field">
            <label class="v-field-label" for="log-max-mb">Max File Size Before Rotate</label>
            <NumericSelect id="log-max-mb" name="log_max_mb" bind:value={cfg.max_file_mb} options={maxFileOptions} min={1} max={50} unit="MB" />
          </div>
          <div class="v-field">
            <label class="v-field-label" for="log-max-backups">Rotated Backup Files Kept</label>
            <NumericSelect id="log-max-backups" name="log_max_backups" bind:value={cfg.max_backups} options={backupOptions} min={0} max={10} unit="files" />
          </div>
          <div class="v-field">
            <label class="v-field-label" for="log-retention-days">Auto-Prune Backups Older Than</label>
            <NumericSelect id="log-retention-days" name="log_retention_days" bind:value={cfg.retention_days} options={retentionOptions} min={1} max={30} unit="days" />
          </div>
        </div>
      </section>

      <!-- 2. Optional Remote Log Server Forwarding -->
      <section class="v-card">
        <div class="sec-head">
          <div>
            <h3>Forward Logs to a Central Log Server</h3>
            <p class="sub">Ship scrubbed structured logs asynchronously to Syslog, Grafana Loki, or any HTTP JSON endpoint without ever blocking Vibarr.</p>
          </div>
          {#if logStatus && cfg.sink_type !== 'none'}
            <span class="v-pill tnum" class:emerald={logStatus.shipper_failed === 0} class:amber={logStatus.shipper_failed > 0}>
              {t('Sent:')} {logStatus.shipper_sent} {t('· Failed:')} {logStatus.shipper_failed} {t('· Dropped:')} {logStatus.shipper_dropped}
            </span>
          {/if}
        </div>

        <div class="preset-chips" role="group" aria-label={t('Log server presets')}>
          {#each sinkPresets as p (p.type)}
            <button type="button" class="p-chip" class:active={cfg.sink_type === p.type} aria-pressed={cfg.sink_type === p.type} onclick={() => applySinkPreset(p)}>{t(p.label)}</button>
          {/each}
        </div>

        <div class="form-grid-2">
          <label class="v-field">
            <span class="v-field-label">Log Server Protocol</span>
            <select id="log-sink-type" name="log_sink_type" class="v-input" bind:value={cfg.sink_type} onchange={() => (sinkTestRes = null)}>
              <option value="none">{t('Disabled (Local Only)')}</option>
              <option value="syslog_udp">Syslog UDP (RFC 5424 — Graylog / rsyslog / Synology)</option>
              <option value="syslog_tcp">{t('Syslog TCP (RFC 5424 Plain TCP)')}</option>
              <option value="loki">Grafana Loki (/loki/api/v1/push)</option>
              <option value="seq">Seq (CLEF — X-Seq-ApiKey)</option>
              <option value="http_json">{t('Generic HTTP JSON Sink (Vector / FluentBit / Datadog)')}</option>
            </select>
          </label>
          {#if cfg.sink_type !== 'none'}
            <label class="v-field">
              <span class="v-field-label">{cfg.sink_type.startsWith('syslog') ? 'Syslog Host:Port' : 'Log Ingest URL'}</span>
              <input
                id="log-sink-target"
                name="log_sink_target"
                class="v-input mono"
                type="text"
                placeholder={sinkPlaceholders[cfg.sink_type] || ''}
                bind:value={cfg.sink_target}
                oninput={() => (sinkTestRes = null)}
              />
            </label>
          {/if}
          {#if cfg.sink_type === 'loki' || cfg.sink_type === 'seq' || cfg.sink_type === 'http_json'}
            <label class="v-field">
              <span class="v-field-label">{t(cfg.sink_type === 'seq' ? 'Seq API Key' : 'Bearer Auth Token')} {t(cfg.has_sink_token ? '(Saved — leave blank to keep)' : '(Optional)')}</span>
              <input
                id="log-sink-token"
                name="log_sink_token"
                class="v-input mono"
                type="password"
                autocomplete="new-password"
                placeholder={cfg.sink_type === 'seq' ? 'Optional X-Seq-ApiKey' : 'Optional Authorization Bearer token'}
                bind:value={cfg.sink_token}
                oninput={() => { if (cfg.sink_token) cfg.clear_sink_token = false; sinkTestRes = null; }}
              />
            </label>
            {#if cfg.has_sink_token}
              <label class="clear-tok-row">
                <input
                  id="log-clear-token"
                  name="log_clear_token"
                  type="checkbox"
                  bind:checked={cfg.clear_sink_token}
                  onchange={() => { if (cfg.clear_sink_token) cfg.sink_token = ''; sinkTestRes = null; }}
                />
                <span>Clear saved auth token on next save</span>
              </label>
            {/if}
          {/if}
        </div>

        {#if sinkTestRes}
          <div class="sink-banner" class:ok={sinkTestRes.ok} class:err={!sinkTestRes.ok}>
            {#if sinkTestRes.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
            <span>{sinkTestRes.detail}</span>
          </div>
        {/if}

        {#if logStatus?.last_ship_error}
          <div class="sink-banner err">
            <AlertTriangle size={15} />
            <span>{t('Last shipper error:')} {logStatus.last_ship_error}</span>
          </div>
        {/if}

        <div class="policy-foot">
          {#if cfg.sink_type !== 'none'}
            <button type="button" class="v-btn-ghost" onclick={testRemoteSink} disabled={testingSink || !cfg.sink_target.trim() || cfg.clear_sink_token}>
              <PlugZap size={14} /> {testingSink ? 'Testing…' : 'Test Log Server'}
            </button>
          {/if}
          <button type="submit" class="v-btn" disabled={savingCfg || !logStatus}>
            <Save size={14} /> {savingCfg ? 'Saving…' : 'Save Log Policy'}
          </button>
        </div>
      </section>
    </form>
  {/if}
</div>

<style>
  .lg-wrap { width: 100%; display: flex; flex-direction: column; gap: 14px; }
  .lg-actions { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

  .stream-pill {
    display: inline-flex; align-items: center; gap: 6px; height: 28px; padding: 0 10px; border-radius: 99px;
    font-size: 0.74rem; font-weight: 600; background: rgba(148, 163, 184, 0.12); color: var(--muted); border: 1px solid var(--stroke);
  }
  .stream-pill.on { background: rgba(34, 197, 94, 0.12); color: #4ade80; border-color: rgba(34, 197, 94, 0.35); }
  .dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }

  .lg-toolbar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; padding: 12px 14px; }
  .lvl-row { display: flex; align-items: center; gap: 6px; }
  .lvl-chip {
    height: 28px; padding: 0 10px; border-radius: 99px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.65); color: var(--muted); font-size: 0.74rem; font-weight: 600; cursor: pointer;
  }
  .lvl-chip.active { border-color: #6366f1; color: #e0e7ff; background: rgba(99, 102, 241, 0.22); }
  .search-box { position: relative; display: flex; align-items: center; flex: 1; min-width: 200px; }
  :global(.s-ic) { position: absolute; left: 10px; color: var(--muted); pointer-events: none; }
  .s-in { padding-left: 30px; height: 34px; font-size: 0.82rem; }
  .count-lbl { font-size: 0.75rem; color: var(--muted); }

  .console-card { padding: 0; overflow: hidden; }
  .console-body {
    height: min(540px, 60dvh); overflow-y: auto; padding: 12px 14px;
    background: #070b14; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.78rem; line-height: 1.55;
  }
  .console-empty { color: var(--muted); padding: 24px 8px; }
  .log-line { display: flex; gap: 9px; align-items: baseline; padding: 1px 0; word-break: break-word; }
  .l-ts { color: var(--dim); flex-shrink: 0; }
  .l-lvl { font-weight: 700; flex-shrink: 0; }
  .l-lvl.debug { color: #94a3b8; }
  .l-lvl.info { color: #60a5fa; }
  .l-lvl.warn { color: #fbbf24; }
  .l-lvl.error { color: #f87171; }
  .l-msg { color: #e2e8f0; }
  .l-attrs { color: #94a3b8; }

  .policy-stack { display: flex; flex-direction: column; gap: 16px; }
  .sec-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; margin-bottom: 14px; }
  .sec-head h3 { margin: 2px 0 0; font-size: 1rem; }
  .sub { margin: 4px 0 0; font-size: 0.8rem; color: var(--muted); }
  .toggle-row {
    display: flex; justify-content: space-between; align-items: center; gap: 16px;
    padding: 12px 14px; border-radius: 10px; background: rgba(15, 23, 42, 0.58); border: 1px solid var(--stroke);
  }
  .toggle-row strong { font-size: 0.86rem; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(260px, 100%), 1fr)); gap: 14px; }
  .warn-confirm { border-color: rgba(239, 68, 68, 0.55) !important; color: #fca5a5 !important; background: rgba(239, 68, 68, 0.14) !important; }
  @media (max-width: 600px) {
    .log-line { flex-wrap: wrap; gap: 4px 8px; padding: 4px 0; border-bottom: 1px solid rgba(148, 163, 184, 0.08); }
  }
  .sink-banner {
    margin-top: 12px; display: flex; align-items: center; gap: 8px; padding: 10px 12px;
    border-radius: 9px; font-size: 0.82rem; font-weight: 600;
  }
  .sink-banner.ok { background: rgba(34, 197, 94, 0.12); border: 1px solid rgba(34, 197, 94, 0.35); color: #86efac; }
  .sink-banner.err { background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .policy-foot { display: flex; justify-content: flex-end; gap: 10px; margin-top: 16px; flex-wrap: wrap; }
  .preset-chips { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 12px; }
  .p-chip {
    padding: 5px 11px; border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.65); color: #cbd5e1; font-size: 0.76rem; font-weight: 600; cursor: pointer;
  }
  .p-chip.active { border-color: #818cf8; background: rgba(99, 102, 241, 0.24); color: #e0e7ff; }
  .clear-tok-row { display: inline-flex; align-items: center; gap: 8px; font-size: 0.8rem; color: #cbd5e1; cursor: pointer; align-self: end; padding-bottom: 8px; }
</style>
