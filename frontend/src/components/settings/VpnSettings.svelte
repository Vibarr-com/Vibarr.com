<script>
  import { onMount, onDestroy } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { Shield, CheckCircle2, Copy, Check, Globe, Save, AlertTriangle, ShieldAlert, FileCode2, Download, PlugZap } from '@lucide/svelte';
  import NumericSelect from '../NumericSelect.svelte';
  import WireGuardValidator from './WireGuardValidator.svelte';
  import { copyText } from './clipboard.js';
  import { downloadTextFile } from '../../lib/format.js';
  import { registerUnsaved } from '../../lib/unsavedGuard.js';

  let {
    vpnPresets = [], isOwner = true, onNotice,
  } = $props();
  let loadedPresets = $state([]);
  const presets = $derived(vpnPresets.length > 0 ? vpnPresets : loadedPresets);

  // VPN guard: provider profiles, Gluetun v3 auth and Compose generator
  let selectedVpn = $state('protonvpn');
  let vpnProto = $state('wireguard');
  let vpnCountries = $state('Switzerland');
  let vpnRegions = $state('Netherlands');
  let vpnPortForward = $state(true);
  let vpnStaticPort = $state(51413);
  let gluetunURL = $state('http://gluetun:8000');
  let gluetunAuth = $state('apikey');
  let gluetunUsername = $state('');
  let gluetunAPIKeyInput = $state('');
  let hasGluetunAPIKey = $state(false);
  let gluetunStatus = $state(null);
  let gluetunError = $state('');
  let vpnKillSwitch = $state(false);
  let vpnFailClosed = $state(true);
  let vpnLastStatus = $state('unknown');
  let vpnLastIP = $state('');
  let vpnLastChecked = $state('');
  let vpnSaving = $state(false);
  let vpnLoaded = $state(false);
  let vpnProbing = $state(false);
  let vpnSyncingPort = $state(false);
  let vpnPortSyncResult = $state(null);

  // Gluetun Docker Compose Generator
  let composeCtrlPort = $state(8000);
  let composeGenerating = $state(false);
  let composeResult = $state(null);
  let composeError = $state('');
  let copiedCompose = $state(false);
  let copiedEnv = $state(false);
  let copyComposeTimer = null;
  let copyEnvTimer = null;

  let activeVpnPreset = $derived(
    presets.find((p) => p.id === selectedVpn) || presets[0] || null
  );

  const vpnQuickRegions = $derived(activeVpnPreset?.quick_regions || []);
  const vpnStaticPortOptions = [
    { value: 51413, label: '51413 (Standard Torrent)' },
    { value: 6881, label: '6881 (Classic BitTorrent)' },
    { value: 49152, label: '49152 (High Ephemeral)' },
  ];
  const vpnControlPortOptions = [
    { value: 8000, label: '8000 (Gluetun Default)' },
    { value: 8001, label: '8001 (Alt Control Port)' },
    { value: 18000, label: '18000 (Lab / Non-Conflicting)' },
  ];

  // What the server holds, as [policy fields, provider fields], to tell when the form has unsaved edits.
  let vpnBase = $state(null);
  function vpnPolicyNow() {
    return [vpnKillSwitch, vpnFailClosed, gluetunURL, gluetunAuth, gluetunUsername];
  }
  function vpnProviderNow() {
    return [selectedVpn, vpnProto, vpnCountries, vpnRegions, vpnPortForward, Number(vpnStaticPort) || 0];
  }
  const vpnDirty = $derived(
    vpnLoaded && vpnBase !== null
      && (JSON.stringify([vpnPolicyNow(), vpnProviderNow()]) !== JSON.stringify(vpnBase) || gluetunAPIKeyInput.trim() !== '')
  );

  // A name from another provider's buttons may not exist at this one; typed names stay.
  function regionFor(p, current) {
    const unknown = !(p.quick_regions || []).includes(current) && presets.some((x) => x.quick_regions?.includes(current));
    return (!current || unknown) && p.default_region ? p.default_region : current;
  }

  function selectVpnProvider(p) {
    selectedVpn = p.id;
    composeResult = null;
    composeError = '';
    if (p.protocols?.length && !p.protocols.includes(vpnProto)) {
      vpnProto = p.protocols[0];
    }
    if (p.port_forward === 'none') {
      vpnPortForward = false;
    } else {
      vpnPortForward = true;
    }
    if (p.region_var === 'SERVER_COUNTRIES') vpnCountries = regionFor(p, vpnCountries);
    if (p.region_var === 'SERVER_REGIONS') vpnRegions = regionFor(p, vpnRegions);
  }

  async function loadVpnConfig() {
    try {
      const res = await fetch('/api/v1/vpn/config');
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        gluetunError = d.detail || 'Could not load VPN settings.';
        return;
      }
      const cfg = await res.json();
      vpnKillSwitch = Boolean(cfg.kill_switch_enabled);
      vpnFailClosed = cfg.fail_closed_on_probe_error !== false;
      if (cfg.gluetun_control_url) gluetunURL = cfg.gluetun_control_url;
      gluetunAuth = cfg.gluetun_auth || 'none';
      gluetunUsername = cfg.gluetun_username || '';
      hasGluetunAPIKey = Boolean(cfg.has_gluetun_api_key);
      if (cfg.provider) selectedVpn = cfg.provider;
      if (cfg.vpn_type) vpnProto = cfg.vpn_type;
      if (cfg.server_countries) vpnCountries = cfg.server_countries;
      if (cfg.server_regions) vpnRegions = cfg.server_regions;
      vpnPortForward = Boolean(cfg.port_forwarding);
      if (cfg.static_forwarded_port) vpnStaticPort = cfg.static_forwarded_port;
      vpnLastStatus = cfg.last_status || 'unknown';
      vpnLastIP = cfg.last_public_ip || '';
      vpnLastChecked = cfg.last_checked_at || '';
      vpnBase = [vpnPolicyNow(), vpnProviderNow()];
      vpnLoaded = true;
    } catch {
      gluetunError = 'Network error loading VPN settings.';
    }
  }

  // Only static-port providers show the port field. Without the provider list, leave the saved port as it is.
  function staticPortToSave() {
    if (!activeVpnPreset) return undefined;
    return activeVpnPreset.port_forward === 'static' ? Number(vpnStaticPort) || 0 : 0;
  }

  async function saveVpnProviderProfile() {
    if (!vpnLoaded || vpnSaving) return;
    vpnSaving = true;
    gluetunError = '';
    try {
      const payload = {
        provider: selectedVpn || '',
        vpn_type: vpnProto || '',
        server_countries: activeVpnPreset?.region_var === 'SERVER_COUNTRIES' ? vpnCountries.trim() : '',
        server_regions: activeVpnPreset?.region_var === 'SERVER_REGIONS' ? vpnRegions.trim() : '',
        port_forwarding: vpnPortForward,
        static_forwarded_port: staticPortToSave(),
      };
      const res = await fetch('/api/v1/vpn/config', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        gluetunError = data.detail || 'Failed to save VPN provider profile.';
        return;
      }
      if (data.provider) selectedVpn = data.provider;
      if (data.vpn_type) vpnProto = data.vpn_type;
      vpnPortForward = Boolean(data.port_forwarding);
      vpnBase = [vpnBase?.[0] ?? vpnPolicyNow(), vpnProviderNow()];
      onNotice?.('VPN provider profile saved.');
    } catch {
      gluetunError = 'Network error saving VPN provider profile.';
    } finally {
      vpnSaving = false;
    }
  }

  async function saveVpnConfig(e) {
    e?.preventDefault?.();
    if (!vpnLoaded || vpnSaving) return;
    vpnSaving = true;
    gluetunError = '';
    try {
      const payload = {
        kill_switch_enabled: vpnKillSwitch,
        gluetun_control_url: gluetunURL.trim(),
        gluetun_auth: gluetunAuth,
        gluetun_username: gluetunUsername.trim(),
        fail_closed_on_probe_error: vpnFailClosed,
        provider: selectedVpn || '',
        vpn_type: vpnProto || '',
        server_countries: activeVpnPreset?.region_var === 'SERVER_COUNTRIES' ? vpnCountries.trim() : '',
        server_regions: activeVpnPreset?.region_var === 'SERVER_REGIONS' ? vpnRegions.trim() : '',
        port_forwarding: vpnPortForward,
        static_forwarded_port: staticPortToSave(),
      };
      if (gluetunAPIKeyInput.trim() !== '') {
        payload.gluetun_api_key = gluetunAPIKeyInput.trim();
      }
      const res = await fetch('/api/v1/vpn/config', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        gluetunError = data.detail || 'Failed to save VPN policy.';
        return;
      }
      gluetunAPIKeyInput = '';
      vpnKillSwitch = Boolean(data.kill_switch_enabled);
      vpnFailClosed = data.fail_closed_on_probe_error !== false;
      gluetunURL = data.gluetun_control_url || '';
      gluetunAuth = data.gluetun_auth || 'none';
      gluetunUsername = data.gluetun_username || '';
      hasGluetunAPIKey = Boolean(data.has_gluetun_api_key);
      if (data.provider) selectedVpn = data.provider;
      if (data.vpn_type) vpnProto = data.vpn_type;
      vpnPortForward = Boolean(data.port_forwarding);
      vpnLastStatus = data.last_status || 'unknown';
      vpnLastIP = data.last_public_ip || '';
      vpnLastChecked = data.last_checked_at || '';
      vpnBase = [vpnPolicyNow(), vpnProviderNow()];
      onNotice?.(vpnKillSwitch ? 'VPN profile & Kill-Switch saved and armed.' : 'VPN profile & Kill-Switch settings saved.');
    } catch {
      gluetunError = 'Network error saving VPN policy.';
    } finally {
      vpnSaving = false;
    }
  }

  async function checkGluetun(e) {
    e?.preventDefault?.();
    vpnProbing = true;
    gluetunError = '';
    gluetunStatus = null;
    try {
      const body = {
        control_url: gluetunURL.trim(),
        gluetun_auth: gluetunAuth,
        gluetun_username: gluetunUsername.trim(),
      };
      if (gluetunAPIKeyInput.trim() !== '') {
        body.gluetun_api_key = gluetunAPIKeyInput.trim();
      }
      const res = await fetch('/api/v1/vpn/gluetun/probe', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        gluetunStatus = data;
      } else {
        gluetunError = data.detail || `Gluetun probe failed (HTTP ${res.status})`;
      }
      // Refresh only persisted status indicators so probing a draft URL never wipes unsaved edits.
      const stRes = await fetch('/api/v1/vpn/config');
      if (stRes.ok) {
        const stCfg = await stRes.json().catch(() => ({}));
        vpnLastStatus = stCfg.last_status || 'unknown';
        vpnLastIP = stCfg.last_public_ip || '';
        vpnLastChecked = stCfg.last_checked_at || '';
      }
    } catch {
      gluetunError = 'Network error probing Gluetun control server.';
    } finally {
      vpnProbing = false;
    }
  }

  async function syncVPNPortToQBit() {
    vpnSyncingPort = true;
    vpnPortSyncResult = null;
    try {
      const res = await fetch('/api/v1/vpn/sync-port', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        vpnPortSyncResult = { ok: true, ...data };
        onNotice?.(data.detail || 'Forwarded port synced to Built-In BitTorrent.');
      } else {
        vpnPortSyncResult = { ok: false, detail: data.detail || 'Port sync failed.' };
        onNotice?.(data.detail || 'Port sync failed.');
      }
    } catch (err) {
      vpnPortSyncResult = { ok: false, detail: err?.message || 'Network error syncing forwarded port.' };
      onNotice?.(vpnPortSyncResult.detail);
    } finally {
      vpnSyncingPort = false;
    }
  }

  async function generateVpnCompose() {
    composeGenerating = true;
    composeError = '';
    try {
      const clients = ['vibarr'];
      const res = await fetch('/api/v1/vpn/compose', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          provider: selectedVpn || 'protonvpn',
          vpn_type: vpnProto || 'wireguard',
          server_countries: activeVpnPreset?.region_var === 'SERVER_COUNTRIES' ? vpnCountries.trim() : '',
          server_regions: activeVpnPreset?.region_var === 'SERVER_REGIONS' ? vpnRegions.trim() : '',
          port_forwarding: vpnPortForward,
          static_forwarded_port: Number(vpnStaticPort) || 0,
          clients,
          control_auth: gluetunAuth === 'none' ? 'none' : gluetunAuth,
          control_port: Number(composeCtrlPort) || 8000,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        composeError = data.detail || 'Failed to generate Gluetun Compose stack.';
        return;
      }
      composeResult = data;
    } catch {
      composeError = 'Network error generating Gluetun Compose stack.';
    } finally {
      composeGenerating = false;
    }
  }

  function applyComposeHints() {
    if (!composeResult?.hints) return;
    if (composeResult.hints.gluetun_control_url) gluetunURL = composeResult.hints.gluetun_control_url;
    if (composeResult.hints.gluetun_auth) gluetunAuth = composeResult.hints.gluetun_auth;
    onNotice?.('Applied Gluetun control URL & auth mode to Kill-Switch settings below.');
  }

  async function copyVal(val, which) {
    if (!(await copyText(val, onNotice))) return;
    if (which === 'compose') {
      copiedCompose = true;
      if (copyComposeTimer) clearTimeout(copyComposeTimer);
      copyComposeTimer = setTimeout(() => { copiedCompose = false; copyComposeTimer = null; }, 1500);
    }
    if (which === 'env') {
      copiedEnv = true;
      if (copyEnvTimer) clearTimeout(copyEnvTimer);
      copyEnvTimer = setTimeout(() => { copiedEnv = false; copyEnvTimer = null; }, 1500);
    }
  }

  async function loadPresets() {
    try {
      const res = await fetch('/api/v1/vpn/presets');
      if (res.ok) loadedPresets = await res.json();
    } catch {
      // The provider list stays empty; the rest of the page still works.
    }
  }

  onMount(() => {
    if (!isOwner) return;
    loadVpnConfig();
    if (vpnPresets.length === 0) loadPresets();
    return registerUnsaved(() => vpnDirty);
  });
  onDestroy(() => {
    if (copyComposeTimer) clearTimeout(copyComposeTimer);
    if (copyEnvTimer) clearTimeout(copyEnvTimer);
  });
</script>

<svelte:window onbeforeunload={(e) => { if (vpnDirty) { e.preventDefault(); e.returnValue = ''; } }} />

<div class="v-page-head">
  <div>
    <h2>{t('VPN Guard')}</h2>
    <p>{t('Choose your VPN provider, generate a ready-to-run Gluetun v3 Docker stack, and enforce a real torrent Kill-Switch.')}</p>
  </div>
</div>

<div class="s-stack">
  <!-- 1. Provider, Protocol & Gluetun Compose Generator -->
  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>1. VPN Provider &amp; Gluetun Stack Builder</h3>
        <p class="sub">Pick your provider and protocol to configure Gluetun v3, port forwarding, and torrent client routing.</p>
      </div>
      {#if activeVpnPreset}
        <span class="v-pill" class:emerald={activeVpnPreset.port_forward !== 'none'} class:cyan={activeVpnPreset.port_forward === 'none'}>
          {activeVpnPreset.port_forward === 'auto' ? 'Auto Port-Fwd' : activeVpnPreset.port_forward === 'static' ? 'Static Port-Fwd' : 'No Port-Fwd'}
        </span>
      {/if}
    </div>

    <div class="vpn-grid">
      {#each presets as p (p.id)}
        <button type="button" class="v-tile compact" class:selected={selectedVpn === p.id} onclick={() => selectVpnProvider(p)}>
          <div class="tile-head">
            <strong>{p.name}</strong>
            <span class="v-pill" class:emerald={p.port_forward === 'auto'} class:gold={p.port_forward === 'static'} class:cyan={p.port_forward === 'none'}>
              {p.port_forward === 'auto' ? 'Auto PF' : p.port_forward === 'static' ? 'Static PF' : (p.protocols?.includes('wireguard') ? 'WireGuard' : 'OpenVPN')}
            </span>
          </div>
          <p class="tile-desc">{p.port_forward_note || 'Ready for Gluetun v3 sidecar.'}</p>
        </button>
      {/each}
    </div>

    {#if activeVpnPreset}
      <div class="vpn-config-box">
        <div class="form-grid-3">
          <label class="v-field">
            <span class="v-field-label">Tunnel Protocol</span>
            <select id="vpn-proto-select" name="vpn_type" class="v-input" bind:value={vpnProto}>
              <option value="wireguard" disabled={!activeVpnPreset.protocols?.includes('wireguard')}>
                WireGuard{t(!activeVpnPreset.protocols?.includes('wireguard') ? ' (Not supported in Gluetun)' : '')}
              </option>
              <option value="openvpn" disabled={!activeVpnPreset.protocols?.includes('openvpn')}>
                OpenVPN{t(!activeVpnPreset.protocols?.includes('openvpn') ? ' (Not supported in Gluetun)' : '')}
              </option>
            </select>
          </label>

          {#if activeVpnPreset.region_var === 'SERVER_COUNTRIES'}
            <div class="v-field">
              <label class="v-field-label" for="vpn-countries-input">Server Country</label>
              <input id="vpn-countries-input" name="server_countries" class="v-input" type="text" placeholder={activeVpnPreset.default_region || 'Switzerland'} bind:value={vpnCountries} />
              <div class="host-chips-row" style="margin-top: 4px;">
                {#each vpnQuickRegions as ctry}
                  <button type="button" class="host-chip" class:active={vpnCountries === ctry} aria-pressed={vpnCountries === ctry} onclick={() => (vpnCountries = ctry)}>{ctry}</button>
                {/each}
              </div>
            </div>
          {:else if activeVpnPreset.region_var === 'SERVER_REGIONS'}
            <div class="v-field">
              <label class="v-field-label" for="vpn-regions-input">Server Region</label>
              <input id="vpn-regions-input" name="server_regions" class="v-input" type="text" placeholder={activeVpnPreset.default_region || 'Netherlands'} bind:value={vpnRegions} />
              <div class="host-chips-row" style="margin-top: 4px;">
                {#each vpnQuickRegions as reg}
                  <button type="button" class="host-chip" class:active={vpnRegions === reg} aria-pressed={vpnRegions === reg} onclick={() => (vpnRegions = reg)}>{reg}</button>
                {/each}
              </div>
            </div>
          {:else}
            <div class="v-field">
              <span class="v-field-label">Custom Tunnel Config</span>
              <span class="v-field-hint" style="margin-top: 6px;">Uses your mounted <code>wg0.conf</code> or <code>.ovpn</code> file inside <code>./gluetun</code>.</span>
            </div>
          {/if}

          {#if activeVpnPreset.port_forward === 'static'}
            <div class="v-field">
              <label class="v-field-label" for="vpn-static-port">Static Forwarded Port</label>
              <NumericSelect id="vpn-static-port" name="static_forwarded_port" bind:value={vpnStaticPort} options={vpnStaticPortOptions} min={1024} max={65535} />
            </div>
          {:else if activeVpnPreset.port_forward === 'auto'}
            <label class="ks-switch-row compact-sw">
              <input id="vpn-port-forward-toggle" name="port_forwarding" type="checkbox" bind:checked={vpnPortForward} />
              <div>
                <strong>Dynamic Port Forwarding</strong>
                <span>Enables Gluetun NAT-PMP / auto PF</span>
              </div>
            </label>
          {:else}
            <div class="v-field">
              <span class="v-field-label">Port Forwarding</span>
              <span class="v-field-hint" style="margin-top: 6px;">{t('Not offered by')} {activeVpnPreset.name}.</span>
            </div>
          {/if}
        </div>

        <div class="compose-controls">
          <div class="compose-checks">
            <span class="v-field-label" style="margin-right: 4px;">Routed Through Gluetun:</span>
            <span class="v-pill cyan">Vibarr (Built-In BitTorrent)</span>
            <div class="chk-inline">
              <label for="vpn-compose-port">Control Port</label>
              <div style="width: 195px;">
                <NumericSelect id="vpn-compose-port" name="compose_control_port" bind:value={composeCtrlPort} options={vpnControlPortOptions} min={1024} max={65535} />
              </div>
            </div>
          </div>
          <div class="compose-btns">
            <button type="button" class="v-btn-ghost" onclick={saveVpnProviderProfile} disabled={vpnSaving || !vpnLoaded}>
              <Save size={14} /> {vpnSaving ? t('Saving…') : t('Save Provider Profile')}
            </button>
            <button type="button" class="v-btn" onclick={generateVpnCompose} disabled={composeGenerating}>
              <FileCode2 size={14} /> {composeGenerating ? 'Generating…' : 'Generate Gluetun Docker Compose'}
            </button>
          </div>
        </div>

        {#if gluetunError}
          <div class="probe-banner err" role="alert"><ShieldAlert size={15} /><span>{gluetunError}</span></div>
        {/if}

        {#if composeError}
          <div class="probe-banner err"><AlertTriangle size={15} /><span>{composeError}</span></div>
        {/if}

        {#if composeResult}
          <div class="compose-out">
            {#if composeResult.warnings?.length > 0}
              <div class="ks-warn">
                <AlertTriangle size={15} />
                <span>{composeResult.warnings.join(' ')}</span>
              </div>
            {/if}
            <div class="compose-hdr">
              <strong>docker-compose.yml</strong>
              <div class="compose-hdr-acts">
                <button type="button" class="v-btn-ghost xs-act" onclick={applyComposeHints}>
                  <CheckCircle2 size={13} /> Apply URL &amp; Auth Below
                </button>
                <button type="button" class="v-btn-ghost xs-act" onclick={() => copyVal(composeResult.compose_yaml, 'compose')}>
                  {#if copiedCompose}<Check size={13} /> Copied{:else}<Copy size={13} /> Copy YAML{/if}
                </button>
                <button type="button" class="v-btn-ghost xs-act" onclick={() => downloadTextFile('docker-compose.vpn.yml', composeResult.compose_yaml)}>
                  <Download size={13} /> Download .yml
                </button>
              </div>
            </div>
            <pre class="code-box">{composeResult.compose_yaml}</pre>

            <div class="compose-hdr" style="margin-top: 10px;">
              <strong>.env.example (zero real secrets stored)</strong>
              <div class="compose-hdr-acts">
                <button type="button" class="v-btn-ghost xs-act" onclick={() => copyVal(composeResult.env_example, 'env')}>
                  {#if copiedEnv}<Check size={13} /> Copied{:else}<Copy size={13} /> Copy .env{/if}
                </button>
                <button type="button" class="v-btn-ghost xs-act" onclick={() => downloadTextFile('.env.vpn.example', composeResult.env_example)}>
                  <Download size={13} /> Download .env
                </button>
              </div>
            </div>
            <pre class="code-box">{composeResult.env_example}</pre>
          </div>
        {/if}
      </div>
    {/if}
  </section>

  <!-- 2. Gluetun Control Connection & Torrent VPN Kill-Switch -->
  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>2. Gluetun Connection &amp; Torrent VPN Kill-Switch</h3>
        <p class="sub">Blocks every torrent grab with HTTP 503 whenever Gluetun is disconnected, unreachable, or fails auth. Usenet grabs are never blocked.</p>
      </div>
      {#if !vpnKillSwitch}
        <span class="v-pill">Kill-Switch Off</span>
      {:else if vpnLastStatus === 'connected'}
        <span class="v-pill emerald">{t('Protected')}{vpnLastIP ? ` · ${vpnLastIP}` : ''}</span>
      {:else}
        <span class="v-pill crimson">{t('Blocking Torrents (')}{vpnLastStatus})</span>
      {/if}
    </div>

    <form class="ks-form" onsubmit={saveVpnConfig}>
      <div class="ks-toggles">
        <label class="ks-switch-row">
          <input id="vpn-kill-switch" name="kill_switch_enabled" type="checkbox" bind:checked={vpnKillSwitch} />
          <div>
            <strong>Arm VPN Kill-Switch for Torrents</strong>
            <span>Verifies Gluetun health (30s healthy / 5s unhealthy cache) before accepting any torrent/torznab/magnet download.</span>
          </div>
        </label>

        <label class="ks-switch-row">
          <input id="vpn-fail-closed" name="fail_closed_on_probe_error" type="checkbox" bind:checked={vpnFailClosed} />
          <div>
            <strong>Fail closed if Gluetun is unreachable</strong>
            <span>Recommended. Auth failures always fail closed even if this toggle is off.</span>
          </div>
        </label>
      </div>

      {#if vpnKillSwitch && !vpnFailClosed}
        <div class="ks-warn">
          <AlertTriangle size={15} />
          <span>Fail-open enabled: if Gluetun cannot be reached, torrents may start without VPN protection (a warning event will be logged).</span>
        </div>
      {/if}

      <div class="host-chips-row">
        <span class="v-field-label">Quick Gluetun URL:</span>
        {#each ['http://gluetun:8000', 'http://127.0.0.1:8000', 'http://127.0.0.1:18000'] as gUrl}
          <button type="button" class="host-chip" class:active={gluetunURL === gUrl} aria-pressed={gluetunURL === gUrl} onclick={() => (gluetunURL = gUrl)}>
            {gUrl}
          </button>
        {/each}
      </div>

      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">Gluetun Control Server URL</span>
          <input id="vpn-gluetun-url" name="gluetun_control_url" class="v-input" type="text" inputmode="url" autocapitalize="off" spellcheck="false" bind:value={gluetunURL} placeholder="http://gluetun:8000" />
        </label>
        <label class="v-field">
          <span class="v-field-label">Gluetun v3 Control Auth Mode</span>
          <select id="vpn-gluetun-auth" name="gluetun_auth" class="v-input" bind:value={gluetunAuth}>
            <option value="apikey">{t('API Key (X-API-Key — Gluetun v3 Recommended)')}</option>
            <option value="basic">{t('HTTP Basic Auth (Username + Password)')}</option>
            <option value="none">{t('No Auth (Localhost / Trusted Docker Network Only)')}</option>
          </select>
        </label>
        {#if gluetunAuth === 'basic'}
          <label class="v-field">
            <span class="v-field-label">Gluetun Control Username</span>
            <input id="vpn-gluetun-user" name="gluetun_username" class="v-input" type="text" placeholder="vibarr" bind:value={gluetunUsername} />
          </label>
        {/if}
        {#if gluetunAuth !== 'none'}
          <label class="v-field">
            <span class="v-field-label">{t(gluetunAuth === 'basic' ? 'Control Password' : 'Gluetun X-API-Key')} {t(hasGluetunAPIKey ? '(Saved)' : '')}</span>
            <input id="vpn-gluetun-key" name="gluetun_api_key" class="v-input" type="password" autocomplete="new-password" placeholder={hasGluetunAPIKey ? '•••••••••••• (leave blank to keep saved key)' : 'Paste Gluetun control API key'} bind:value={gluetunAPIKeyInput} />
          </label>
        {/if}
      </div>

      <div class="inline-probe">
        <button type="submit" class="v-btn" disabled={vpnSaving || !vpnLoaded}>
          <Save size={15} /> {vpnSaving ? 'Saving…' : 'Save VPN Policy'}
        </button>
        <button type="button" class="v-btn-ghost" onclick={checkGluetun} disabled={vpnProbing || !gluetunURL.trim()}>
          <Shield size={15} /> {vpnProbing ? 'Probing…' : 'Test Tunnel'}
        </button>
        <button type="button" class="v-btn-ghost" onclick={syncVPNPortToQBit} disabled={vpnSyncingPort || !gluetunURL.trim()}>
          <PlugZap size={15} /> {vpnSyncingPort ? 'Syncing Port…' : 'Sync Forwarded Port → Built-In BitTorrent'}
        </button>
        {#if vpnDirty}<span class="vpn-unsaved" role="status">{t('Unsaved changes')}</span>{/if}
      </div>

      {#if vpnPortSyncResult}
        <div class="probe-banner" class:ok={vpnPortSyncResult.ok} class:err={!vpnPortSyncResult.ok}>
          {#if vpnPortSyncResult.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
          <span>
            {vpnPortSyncResult.detail}
            {#if vpnPortSyncResult.interface_warning} · {vpnPortSyncResult.interface_warning}{/if}
          </span>
        </div>
      {/if}

      {#if vpnLastChecked}
        <div class="ks-meta tnum">
          Last saved probe: <strong>{vpnLastStatus}</strong>{vpnLastIP ? ` · IP ${vpnLastIP}` : ''} · {vpnLastChecked}
        </div>
      {/if}

      {#if gluetunError}
        <div class="probe-banner err">
          <ShieldAlert size={16} />
          <span>{gluetunError}</span>
        </div>
      {:else if gluetunStatus}
        <div class="probe-banner" class:ok={gluetunStatus.connected}>
          <Globe size={16} />
          <span>
            {#if gluetunStatus.connected}
              {t('Tunnel Active')}{gluetunStatus.public_ip ? ` · Public IP: ${gluetunStatus.public_ip}` : ''}{gluetunStatus.country ? ` (${gluetunStatus.country})` : ''}{gluetunStatus.forwarded_port ? ` · Port ${gluetunStatus.forwarded_port}` : ''}{t(gluetunStatus.saved === false ? ' · (Unsaved URL — click Save VPN Policy to persist)' : '')}
            {:else}
              {gluetunStatus.detail || 'Gluetun reachable, but VPN tunnel is not active.'}
            {/if}
          </span>
        </div>
      {/if}
    </form>
  </section>

  <!-- 3. WireGuard Config Security Validator -->
  <WireGuardValidator provider={selectedVpn} {onNotice} />
</div>

<style>
  .vpn-config-box {
    margin-top: 16px;
    padding-top: 16px;
    border-top: 1px solid var(--stroke);
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .form-grid-3 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
    gap: 14px;
    align-items: start;
  }
  .compact-sw {
    padding: 10px 12px !important;
    margin-top: 18px;
  }
  .compose-controls {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 12px 14px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.6);
    border: 1px solid var(--stroke);
  }
  .compose-checks {
    display: flex;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
  }
  .chk-inline {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.82rem;
    color: var(--text-secondary);
    cursor: pointer;
  }
  .compose-btns {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .compose-out {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .compose-hdr {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    font-size: 0.82rem;
    color: var(--text-secondary);
  }
  .compose-hdr-acts {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .xs-act {
    height: 28px;
    padding: 0 10px;
    font-size: 0.75rem;
  }
  .code-box {
    margin: 0;
    padding: 12px 14px;
    border-radius: 10px;
    background: #070d19;
    border: 1px solid rgba(99, 102, 241, 0.22);
    color: #cbd5e1;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.74rem;
    line-height: 1.5;
    max-height: 280px;
    overflow: auto;
  }
  .s-stack { display: flex; flex-direction: column; gap: 18px; }
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px; }
  .vpn-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); gap: 12px; }
  .tile-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; width: 100%; }
  .tile-desc { margin: 0; font-size: 0.81rem; color: var(--muted); line-height: 1.45; }
  .v-tile.compact { padding: 14px 16px; gap: 8px; }
  .inline-probe { display: flex; gap: 12px; align-items: flex-end; flex-wrap: wrap; }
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
  .host-chips-row {
    display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-bottom: 14px;
  }
  .host-chip {
    height: 28px; padding: 0 10px; border-radius: 7px; font-size: 0.76rem; font-weight: 600;
    font-family: var(--font-mono, monospace); cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.22); background: rgba(15, 23, 42, 0.7); color: #cbd5e1;
    transition: all 0.14s ease;
  }
  .host-chip:hover { border-color: rgba(99, 102, 241, 0.55); color: #fff; }
  .host-chip.active { background: rgba(99, 102, 241, 0.22); border-color: #818cf8; color: #e0e7ff; }
  .ks-form { display: flex; flex-direction: column; gap: 13px; }
  .ks-toggles { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .ks-switch-row {
    display: flex; align-items: flex-start; gap: 11px; padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke); cursor: pointer;
  }
  .ks-switch-row input[type="checkbox"] { margin-top: 3px; width: 16px; height: 16px; accent-color: #6366f1; flex-shrink: 0; }
  .ks-switch-row strong { display: block; font-size: 0.85rem; color: var(--text); }
  .ks-switch-row span { display: block; font-size: 0.77rem; color: var(--muted); margin-top: 2px; line-height: 1.4; }
  .ks-warn {
    display: flex; align-items: center; gap: 9px; padding: 10px 12px; border-radius: 9px;
    background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fcd34d; font-size: 0.8rem;
  }
  .ks-meta { font-size: 0.76rem; color: var(--muted); }
  .probe-banner.err { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
  @media (max-width: 960px) {
    .form-grid-2, .ks-toggles { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (pointer: coarse) {
    .xs-act { min-height: 44px; min-width: 44px; }
  }
  .vpn-unsaved { align-self: center; font-size: 0.82rem; font-weight: 600; color: var(--gold); }
</style>
