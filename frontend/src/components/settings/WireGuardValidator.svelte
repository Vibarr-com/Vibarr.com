<script>
  import { Lock, CheckCircle2, Sparkles, X, ShieldCheck, ShieldAlert, FileCode2 } from '@lucide/svelte';

  let { provider = '', onNotice } = $props();

  // WireGuard .conf Validator (in-memory only, never persisted)
  let wgText = $state('');
  let wgValidating = $state(false);
  let wgSampling = $state(false);
  let wgReport = $state(null);
  let wgError = $state('');
  let wgFileInputEl = $state(null);
  let validateSeq = 0;

  async function loadSampleWireGuard() {
    validateSeq++;
    wgValidating = false;
    wgSampling = true;
    wgError = '';
    try {
      const res = await fetch('/api/v1/vpn/wireguard/sample', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ provider: provider || 'protonvpn' }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok && data.config) {
        validateSeq++;
        wgValidating = false;
        wgText = data.config;
        wgReport = null;
        onNotice?.('Loaded throwaway sample WireGuard .conf — click Validate to inspect.');
      } else {
        wgError = data.detail || 'Failed to generate sample WireGuard config.';
      }
    } catch {
      wgError = 'Network error generating sample WireGuard config.';
    } finally {
      wgSampling = false;
    }
  }

  async function validateWireGuard(e) {
    e?.preventDefault?.();
    wgError = '';
    wgReport = null;
    if (!wgText.trim()) {
      wgError = 'Paste a WireGuard .conf file or upload one first.';
      return;
    }
    const seq = ++validateSeq;
    wgValidating = true;
    try {
      const res = await fetch('/api/v1/vpn/wireguard/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ config: wgText }),
      });
      const data = await res.json().catch(() => ({}));
      if (seq !== validateSeq) return;
      if (!res.ok) {
        wgError = data.detail || 'Validation failed.';
        return;
      }
      wgReport = data;
      wgText = '';
    } catch {
      if (seq === validateSeq) wgError = 'Network error validating WireGuard config.';
    } finally {
      if (seq === validateSeq) wgValidating = false;
    }
  }

  function onWgFilePicked(e) {
    const f = e.currentTarget.files?.[0];
    if (!f) return;
    if (f.size > 32 * 1024) {
      wgError = 'File exceeds 32 KiB WireGuard config limit.';
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      validateSeq++;
      wgValidating = false;
      wgText = String(reader.result || '');
      wgError = '';
      wgReport = null;
    };
    reader.onerror = () => {
      wgError = 'Failed to read the selected .conf file.';
    };
    reader.readAsText(f);
    e.currentTarget.value = '';
  }

  function clearWireGuard() {
    validateSeq++;
    wgValidating = false;
    wgText = '';
    wgReport = null;
    wgError = '';
  }
</script>

<section class="v-card">
  <div class="card-top">
    <div>
      <h3>3. WireGuard <code>.conf</code> Security Validator</h3>
      <p class="sub">Audits keys, Curve25519 derivation, CIDR masking, split-tunnel / IPv6 / DNS leaks, and forbidden shell hooks (<code>PreUp/PostUp</code>). Never stored, logged, or echoed.</p>
    </div>
    <div class="wg-top-btns">
      <button type="button" class="v-btn-ghost sm-upload" onclick={loadSampleWireGuard} disabled={wgSampling}>
        <Sparkles size={14} /> {wgSampling ? 'Generating…' : 'Load Sample .conf'}
      </button>
      <button type="button" class="v-btn-ghost sm-upload" onclick={() => wgFileInputEl?.click()}>
        <FileCode2 size={14} /> Load .conf
      </button>
      <input bind:this={wgFileInputEl} id="wg-file-input" name="wg_file" type="file" accept=".conf,.txt" onchange={onWgFilePicked} hidden />
    </div>
  </div>

  <form class="wg-form" onsubmit={validateWireGuard}>
    <label class="v-field">
      <span class="v-field-label">WireGuard Configuration (in-memory only)</span>
      <textarea
        id="wg-conf-textarea"
        name="wireguard_config"
        class="v-input wg-area"
        rows="7"
        spellcheck="false"
        autocomplete="off"
        autocapitalize="off"
        placeholder="[Interface]&#10;PrivateKey = ...&#10;Address = 10.2.0.2/32&#10;DNS = 10.2.0.1&#10;&#10;[Peer]&#10;PublicKey = ...&#10;Endpoint = 185.159.157.42:51820&#10;AllowedIPs = 0.0.0.0/0, ::/0"
        bind:value={wgText}
      ></textarea>
    </label>

    <div class="wg-actions">
      <button type="submit" class="v-btn" disabled={wgValidating || !wgText.trim()}>
        <ShieldCheck size={15} /> {wgValidating ? 'Validating…' : 'Validate WireGuard Config'}
      </button>
      <button type="button" class="v-btn-ghost" onclick={clearWireGuard} disabled={!wgText && !wgReport}>
        <X size={14} /> Clear
      </button>
      <span class="wg-priv-note"><Lock size={12} /> Private keys are derived to a public-key fingerprint only and wiped from memory.</span>
    </div>

    {#if wgError}
      <div class="probe-banner err"><ShieldAlert size={15} /><span>{wgError}</span></div>
    {/if}

    {#if wgReport}
      <div class="wg-result">
        <div class="wg-summary">
          <span class="v-pill" class:emerald={wgReport.valid} class:crimson={!wgReport.valid}>
            {wgReport.valid ? 'Structurally Valid' : 'Validation Failed'}
          </span>
          {#if wgReport.interface_public_key_fp}
            <span class="wg-chip mono">Interface PubKey FP: {wgReport.interface_public_key_fp}</span>
          {/if}
          {#if wgReport.addresses?.length}
            <span class="wg-chip mono">Addr: {wgReport.addresses.join(', ')}</span>
          {/if}
          {#if wgReport.dns?.length}
            <span class="wg-chip mono">DNS: {wgReport.dns.join(', ')}</span>
          {/if}
          {#if wgReport.mtu}
            <span class="wg-chip tnum">MTU {wgReport.mtu}</span>
          {/if}
        </div>

        {#if wgReport.peers?.length > 0}
          <div class="wg-table-wrap">
            <table class="wg-table">
              <thead>
                <tr>
                  <th>Peer PubKey FP</th>
                  <th>Endpoint</th>
                  <th>AllowedIPs</th>
                  <th>Tunnel Coverage</th>
                </tr>
              </thead>
              <tbody>
                {#each wgReport.peers as peer}
                  <tr>
                    <td class="mono">{peer.public_key_fp || '—'}{#if peer.has_preshared_key} <span class="v-pill cyan">PSK</span>{/if}</td>
                    <td class="mono">{peer.endpoint || '—'}</td>
                    <td class="mono">{peer.allowed_ips?.join(', ') || '—'}</td>
                    <td>
                      {#if peer.full_tunnel_v4 && peer.full_tunnel_v6}
                        <span class="v-pill emerald">Full Dual-Stack ✓</span>
                      {:else if peer.full_tunnel_v4}
                        <span class="v-pill amber">Full IPv4 (Check IPv6)</span>
                      {:else if peer.full_tunnel_v6}
                        <span class="v-pill amber">Full IPv6 Only</span>
                      {:else}
                        <span class="v-pill crimson">Split Tunnel ⚠</span>
                      {/if}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}

        {#if wgReport.findings?.length === 0}
          <div class="probe-banner ok">
            <CheckCircle2 size={15} />
            <span>Zero errors or leak warnings detected — clean full-tunnel WireGuard configuration.</span>
          </div>
        {:else}
          <div class="wg-findings">
            {#each wgReport.findings as f}
              <div class="wg-finding {f.severity}">
                <span class="wg-f-sev">{f.severity.toUpperCase()}</span>
                <code class="wg-f-code">{f.code}</code>
                {#if f.line > 0}<span class="wg-f-loc tnum">L{f.line}</span>{/if}
                {#if f.section}<span class="wg-f-loc">{f.section}</span>{/if}
                <span class="wg-f-msg">{f.message}</span>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </form>
</section>

<style>
  .wg-top-btns {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .probe-banner {
    margin-top: 12px;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 11px 14px;
    border-radius: 10px;
    font-size: 0.85rem;
    font-weight: 600;
    background: var(--coral-soft);
    border: 1px solid rgba(235, 87, 87, 0.35);
    color: var(--coral);
  }
  .probe-banner.ok {
    background: var(--emerald-soft);
    border-color: rgba(56, 189, 125, 0.35);
    color: var(--emerald-text);
  }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  .wg-form { display: flex; flex-direction: column; gap: 13px; }
  .probe-banner.err { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .sm-upload { cursor: pointer; height: 34px; font-size: 0.8rem; padding: 0 12px; }
  .wg-area { height: auto; min-height: 152px; padding: 10px 12px; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; line-height: 1.5; resize: vertical; }
  .wg-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .wg-priv-note { display: inline-flex; align-items: center; gap: 5px; font-size: 0.76rem; color: var(--muted); margin-left: auto; }
  .wg-result { display: flex; flex-direction: column; gap: 12px; padding-top: 8px; border-top: 1px solid var(--stroke); }
  .wg-summary { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .wg-chip { padding: 3px 9px; border-radius: 99px; font-size: 0.74rem; background: rgba(15, 23, 42, 0.75); border: 1px solid var(--stroke); color: #cbd5e1; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  .wg-table-wrap { overflow-x: auto; border-radius: 10px; border: 1px solid var(--stroke); }
  .wg-table { width: 100%; border-collapse: collapse; font-size: 0.8rem; }
  .wg-table th, .wg-table td { padding: 9px 12px; text-align: left; border-bottom: 1px solid var(--stroke); }
  .wg-table th { font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--muted); background: rgba(15, 23, 42, 0.75); }
  .wg-table tr:last-child td { border-bottom: none; }
  .wg-findings { display: flex; flex-direction: column; gap: 7px; }
  .wg-finding {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 9px 12px;
    border-radius: 9px; font-size: 0.8rem; border: 1px solid var(--stroke);
  }
  .wg-finding.error { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .wg-finding.warning { background: rgba(245, 158, 11, 0.1); border-color: rgba(245, 158, 11, 0.3); color: #fcd34d; }
  .wg-finding.info { background: rgba(99, 102, 241, 0.1); border-color: rgba(99, 102, 241, 0.3); color: #c7d2fe; }
  .wg-f-sev { font-size: 0.68rem; font-weight: 800; letter-spacing: 0.06em; }
  .wg-f-code { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.74rem; padding: 1px 6px; border-radius: 5px; background: rgba(15, 23, 42, 0.6); }
  .wg-f-loc { font-size: 0.72rem; opacity: 0.8; }
  .wg-f-msg { flex: 1; min-width: 180px; }
  @media (max-width: 960px) {
    .wg-priv-note { margin-left: 0; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
</style>
