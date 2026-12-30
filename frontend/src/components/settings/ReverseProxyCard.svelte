<script>
  import { onMount, onDestroy } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { Copy, Check, Save, FileCode2 } from '@lucide/svelte';
  import { subscribeEvents } from '../../lib/events.js';
  import { passkeysLostByAddressChange } from '../../lib/passkeys.js';
  import { copyText } from './clipboard.js';

  let { onNotice } = $props();

  let hostingMeta = $state(null);
  let hostingBaseURL = $state('');
  let hostingProxiesText = $state('127.0.0.1/32, ::1/128');
  let hostingOriginsText = $state('');
  let hostingCookieMode = $state('auto');
  let hostingProxyHeader = $state('Remote-User');
  let hostingTrustCF = $state(false);
  let hostingLoaded = $state(false);
  let hostingLoadError = $state('');
  let hostingSaving = $state(false);
  let proxySnippetKind = $state('nginx');
  let proxySnippetDomain = $state('vibarr.example.com');
  let proxySnippetOut = $state(null);
  let snippetGenerating = $state(false);
  let copiedProxySnippet = $state(false);
  let copyTimer = null;
  let snippetSeq = 0;
  let trustingProxy = $state(false);
  let hostingSeq = 0;
  let unsubEvents = null;

  const hasWideProxyCIDR = $derived.by(() => {
    const entries = hostingProxiesText.split(/[\n,]+/).map((s) => s.trim()).filter(Boolean);
    return entries.some((entry) => {
      const parts = entry.split('/');
      if (parts.length !== 2) return false;
      const bits = Number(parts[1]);
      if (!Number.isInteger(bits)) return false;
      const isV6 = parts[0].includes(':');
      return isV6 ? bits < 128 : bits < 32;
    });
  });

  const trustedProxyPresets = [
    { label: 'Loopback Only (Safest)', cidr: '127.0.0.1/32, ::1/128', replace: true },
    { label: '+ Docker Bridge', cidr: '172.17.0.0/16', replace: false },
    { label: '+ Docker Internal', cidr: '172.16.0.0/12', replace: false },
    { label: '+ Home LAN', cidr: '192.168.0.0/16', replace: false },
  ];

  function applyProxyPreset(preset) {
    if (preset.replace) {
      hostingProxiesText = preset.cidr;
      return;
    }
    const existing = hostingProxiesText.split(',').map((s) => s.trim()).filter(Boolean);
    if (!existing.includes(preset.cidr)) {
      existing.push(preset.cidr);
      hostingProxiesText = existing.join(', ');
    }
  }

  const splitList = (s) => s.split(/[\n,]+/).map((x) => x.trim()).filter(Boolean);
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

  function formValues() {
    return {
      base_url: hostingBaseURL.trim(),
      trusted_proxies: splitList(hostingProxiesText),
      trusted_origins: splitList(hostingOriginsText),
      cookie_secure_mode: hostingCookieMode,
      proxy_auth_header: hostingProxyHeader,
      trust_cloudflare: hostingTrustCF,
    };
  }

  function savedValues(config) {
    return {
      base_url: config?.base_url || '',
      trusted_proxies: config?.trusted_proxies || [],
      trusted_origins: config?.trusted_origins || [],
      cookie_secure_mode: config?.cookie_secure_mode || 'auto',
      proxy_auth_header: config?.proxy_auth_header || 'Remote-User',
      trust_cloudflare: Boolean(config?.trust_cloudflare),
    };
  }

  function showValues(v) {
    hostingBaseURL = v.base_url;
    hostingProxiesText = v.trusted_proxies.join(', ');
    hostingOriginsText = v.trusted_origins.join(', ');
    hostingCookieMode = v.cookie_secure_mode;
    hostingProxyHeader = v.proxy_auth_header;
    hostingTrustCF = v.trust_cloudflare;
  }

  // Only what the owner changed here, so settings saved elsewhere in the meantime stay.
  function changedValues() {
    const saved = savedValues(hostingMeta?.config);
    return Object.fromEntries(Object.entries(formValues()).filter(([key, value]) => !same(value, saved[key])));
  }

  function mergeList(before, mine, after) {
    const kept = after.filter((x) => mine.includes(x) || !before.includes(x));
    const added = mine.filter((x) => !before.includes(x));
    return [...new Set([...kept, ...added])];
  }

  // Shows newly saved settings without losing unsaved edits: an edited list gets both changes.
  function mergeSaved(d) {
    const before = savedValues(hostingMeta?.config);
    const after = savedValues(d.config);
    const edits = changedValues();
    hostingMeta = d;
    if (same(before, after)) return;
    for (const [key, mine] of Object.entries(edits)) {
      after[key] = Array.isArray(mine) ? mergeList(before[key], mine, after[key]) : mine;
    }
    showValues(after);
  }

  async function refreshHosting() {
    if (!hostingLoaded) return;
    const seq = ++hostingSeq;
    try {
      const res = await fetch('/api/v1/system/hosting');
      if (!res.ok) return;
      const d = await res.json();
      if (seq === hostingSeq) mergeSaved(d);
    } catch {
      // The card keeps what it shows; saving reports a lost connection itself.
    }
  }

  async function loadHostingConfig() {
    hostingLoadError = '';
    try {
      const res = await fetch('/api/v1/system/hosting');
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        hostingLoadError = d.detail || t('Could not load reverse proxy settings.');
        onNotice?.(hostingLoadError);
        return;
      }
      const d = await res.json();
      hostingMeta = d;
      showValues(savedValues(d.config));
      hostingLoaded = true;
    } catch (err) {
      hostingLoadError = `${t('Could not load reverse proxy settings.')} ${err?.message || t('Network error')}`;
      onNotice?.(hostingLoadError);
    }
  }

  async function saveHostingConfig(e) {
    e?.preventDefault?.();
    if (hostingSaving || trustingProxy || !hostingLoaded) return;
    hostingSaving = true;
    try {
      await refreshHosting();
      const sent = formValues();
      const changes = changedValues();
      if (typeof window !== 'undefined' && hostingCookieMode === 'always' && window.location.protocol !== 'https:') {
        const ok = await confirmAction({
          title: t('Enable Always Secure Cookies'),
          message: t('You are currently connected over plain HTTP. Setting "Always Secure" cookies will log you out until accessed over HTTPS. Continue?'),
          confirmLabel: t('Continue'),
          tone: 'warning',
        });
        if (!ok) return;
      }
      if (changes.base_url !== undefined) {
        const ok = await confirmAction({
          title: t('Change Base URL Subpath'),
          message: tf('Changing Base URL Subpath to “{path}” changes how reverse proxies route Vibarr. Continue?', { path: changes.base_url || '/' }),
          confirmLabel: t('Continue'),
          tone: 'warning',
        });
        if (!ok) return;
      }
      const lostPasskeys = changes.trusted_origins ? await passkeysLostByAddressChange(changes.trusted_origins).catch(() => null) : 0;
      if (lostPasskeys === null) {
        const ok = await confirmAction({
          title: t('Update Trusted Addresses'),
          message: t('Could not check whether saved passkeys are affected by this address change. Removing a trusted address stops passkeys saved for it from working until trusted again. Password sign-in keeps working. Continue?'),
          confirmLabel: t('Continue'),
          tone: 'warning',
        });
        if (!ok) return;
      } else if (lostPasskeys > 0) {
        const ok = await confirmAction({
          title: t('Update Trusted Addresses'),
          message: t('Passkeys saved for an address you are removing will stop working until that address is trusted again. Password sign-in keeps working. Continue?'),
          confirmLabel: t('Continue'),
          tone: 'warning',
        });
        if (!ok) return;
      }
      const res = await fetch('/api/v1/system/hosting', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(changes),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        ++hostingSeq;
        hostingMeta = d;
        const next = savedValues(d.config);
        const current = formValues();
        for (const [key, val] of Object.entries(current)) {
          if (!same(val, sent[key])) next[key] = val;
        }
        showValues(next);
        onNotice?.(t('Reverse proxy & hosting settings saved.'));
      } else {
        onNotice?.(d.detail || t('Invalid reverse proxy configuration.'));
      }
    } catch (err) {
      onNotice?.(`${t('Could not save the reverse proxy settings.')} ${err?.message || t('Network error')}`);
    } finally {
      hostingSaving = false;
    }
  }

  async function trustDetectedProxy() {
    const peer = hostingMeta?.proxy_peer;
    if (!peer || trustingProxy || hostingSaving) return;
    trustingProxy = true;
    try {
      await refreshHosting();
      const entry = peer + (peer.includes(':') ? '/128' : '/32');
      const list = [...(hostingMeta.config?.trusted_proxies || [])];
      if (!list.includes(entry)) list.push(entry);
      const res = await fetch('/api/v1/system/hosting', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ trusted_proxies: list }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        ++hostingSeq;
        mergeSaved(d);
        onNotice?.(t('Proxy trusted. Vibarr now sees each visitor’s own address.'));
      } else {
        onNotice?.(d.detail || t('Could not trust the proxy.'));
      }
    } catch {
      onNotice?.(t('Could not trust the proxy.'));
    } finally {
      trustingProxy = false;
    }
  }

  async function generateProxySnippet() {
    const seq = ++snippetSeq;
    snippetGenerating = true;
    try {
      const res = await fetch('/api/v1/system/hosting/snippet', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ proxy: proxySnippetKind, domain: proxySnippetDomain.trim() }),
      });
      if (seq !== snippetSeq) return;
      const d = await res.json().catch(() => ({}));
      if (seq !== snippetSeq) return;
      if (res.ok) {
        proxySnippetOut = d;
      } else {
        onNotice?.(d.detail || t('Snippet generation failed.'));
      }
    } catch (err) {
      if (seq === snippetSeq) onNotice?.(`${t('Snippet generation failed.')} ${err?.message || t('Network error')}`);
    } finally {
      if (seq === snippetSeq) snippetGenerating = false;
    }
  }

  async function copyProxySnippet() {
    if (!proxySnippetOut?.content) return;
    if (await copyText(proxySnippetOut.content, onNotice)) {
      copiedProxySnippet = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedProxySnippet = false;
        copyTimer = null;
      }, 1800);
    }
  }

  onMount(() => {
    loadHostingConfig();
    unsubEvents = subscribeEvents('settings.updated', refreshHosting);
  });
  onDestroy(() => {
    unsubEvents?.();
    if (copyTimer) clearTimeout(copyTimer);
  });
</script>

<section class="v-card">
  <div class="card-top">
    <div>
      <h3>Reverse Proxy &amp; Self-Hosted Networking</h3>
      <p class="sub">Peer-gated <code>X-Forwarded-*</code> trust, auto-Secure HTTPS cookies, subpath Base URL, and CSRF origins for Nginx, Caddy, Traefik, and Cloudflare Tunnel.</p>
    </div>
    {#if hostingMeta}
      <span class="v-pill tnum" class:emerald={hostingMeta.trusted_peer}>
        {t('Client IP:')} {hostingMeta.detected_ip} · {t(hostingMeta.detected_https ? 'HTTPS' : 'HTTP')}
      </span>
    {/if}
  </div>

  {#if hostingLoadError && !hostingLoaded}
    <div class="v-card" role="alert" style="display:flex;align-items:center;justify-content:space-between;gap:10px;padding:10px 14px;margin-bottom:12px;">
      <span>{hostingLoadError}</span>
      <button type="button" class="v-btn-ghost xs-act" onclick={loadHostingConfig}>{t('Retry')}</button>
    </div>
  {/if}

  {#if hostingMeta?.untrusted_proxy}
    <div class="v-card" role="status" style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;padding:10px 14px;margin-bottom:12px;border-color:#fbbf24;font-size:0.86rem;line-height:1.45;">
      {#if hostingMeta.proxy_peer}
        <span style="flex:1 1 260px;">{tf('You are reaching Vibarr through a reverse proxy ({peer}) that is not trusted yet. Until it is trusted, every visitor looks like the proxy: one person’s wrong passwords can lock everyone out, and Vibarr cannot tell that the page is on HTTPS.', { peer: hostingMeta.proxy_peer })}</span>
        <button type="button" class="v-btn-ghost xs-act" disabled={trustingProxy || hostingSaving} onclick={trustDetectedProxy}>{t('Trust this proxy')}</button>
      {:else}
        <span>{t('This request came through a proxy that is not trusted, and its address is outside your home network, so Vibarr does not offer to trust it. If you run your own reverse proxy, add its address under Trusted Proxy CIDRs.')}</span>
      {/if}
    </div>
  {/if}

  <form class="ks-form" onsubmit={saveHostingConfig}>
    <div class="form-grid-2">
      <label class="v-field">
        <span class="v-field-label">Base URL Subpath (Optional)</span>
        <input id="host-base-url" name="host_base_url" class="v-input mono" type="text" placeholder="Leave blank for root / (or e.g. /vibarr)" bind:value={hostingBaseURL} disabled={!hostingLoaded} />
      </label>
      <label class="v-field">
        <span class="v-field-label">Session Cookie Secure Mode</span>
        <select id="host-cookie-mode" name="host_cookie_mode" class="v-input" bind:value={hostingCookieMode} disabled={!hostingLoaded}>
          <option value="auto">{t('Auto — Secure when TLS or Trusted HTTPS Proxy (Recommended)')}</option>
          <option value="always">{t('Always Secure (HTTPS Only)')}</option>
          <option value="never">{t('Never (HTTP Local LAN Only)')}</option>
        </select>
      </label>
      <div class="v-field">
        <label class="v-field-label" for="host-trusted-proxies">Trusted Proxy CIDRs (comma-separated)</label>
        <input id="host-trusted-proxies" name="host_trusted_proxies" class="v-input mono" type="text" bind:value={hostingProxiesText} placeholder="127.0.0.1/32, ::1/128" disabled={!hostingLoaded} />
        <div class="host-chips-row" style="margin-top: 4px;">
          {#each trustedProxyPresets as pr}
            <button type="button" class="host-chip" disabled={!hostingLoaded} onclick={() => applyProxyPreset(pr)}>{t(pr.label)}</button>
          {/each}
        </div>
        <span class="v-field-hint">Only peers inside these CIDRs may supply <code>X-Forwarded-*</code> or ForwardAuth identity headers.</span>
        {#if hasWideProxyCIDR}
          <span class="v-field-hint" style="color:#fbbf24;" role="status">
            {t('Warning: A subnet wider than a single proxy IP (/32 or /128) trusts every device in that range to supply forwarded IP and Reverse Proxy Auth identity headers. Pin your proxy’s exact IP if using Reverse Proxy Auth.')}
          </span>
        {/if}
      </div>
      <label class="v-field">
        <span class="v-field-label">Trusted HTTPS Origins (CSRF Allowlist)</span>
        <input id="host-trusted-origins" name="host_trusted_origins" class="v-input mono" type="text" bind:value={hostingOriginsText} placeholder="https://vibarr.example.com" disabled={!hostingLoaded} />
      </label>
      <label class="v-field">
        <span class="v-field-label">ForwardAuth Identity Header</span>
        <select id="host-proxy-header" name="host_proxy_header" class="v-input" bind:value={hostingProxyHeader} disabled={!hostingLoaded}>
          <option value="Remote-User">{t('Remote-User (Authelia)')}</option>
          <option value="X-Authentik-Username">{t('X-Authentik-Username (Authentik)')}</option>
          <option value="X-Forwarded-User">{t('X-Forwarded-User (Traefik / Caddy ForwardAuth)')}</option>
        </select>
      </label>
      <label class="ks-switch-row compact-sw">
        <input id="host-trust-cf" name="host_trust_cf" type="checkbox" bind:checked={hostingTrustCF} disabled={!hostingLoaded} />
        <div>
          <strong>Trust Cloudflare <code>CF-Connecting-IP</code></strong>
          <span>Enable only if traffic arrives via Cloudflare Tunnel / Proxy.</span>
        </div>
      </label>
    </div>
    <div class="drawer-foot">
      <button type="submit" class="v-btn" disabled={hostingSaving || trustingProxy || !hostingLoaded}>
        <Save size={14} /> {hostingSaving ? 'Saving…' : 'Save Proxy Settings'}
      </button>
    </div>
  </form>

  <div class="proxy-gen-box">
    <div class="form-grid-3">
      <label class="v-field">
        <span class="v-field-label">Reverse Proxy Platform</span>
        <select id="host-snip-proxy" name="host_snip_proxy" class="v-input" bind:value={proxySnippetKind} onchange={() => { ++snippetSeq; snippetGenerating = false; proxySnippetOut = null; }}>
          <option value="nginx">{t('Nginx (with SSE no-buffering)')}</option>
          <option value="caddy">Caddy (Caddyfile)</option>
          <option value="traefik">Traefik v3</option>
          <option value="cloudflare">Cloudflare Tunnel (cloudflared)</option>
        </select>
      </label>
      <label class="v-field">
        <span class="v-field-label">Your Domain</span>
        <input id="host-snip-domain" name="host_snip_domain" class="v-input mono" type="text" bind:value={proxySnippetDomain} oninput={() => { ++snippetSeq; snippetGenerating = false; proxySnippetOut = null; }} placeholder="vibarr.example.com" />
      </label>
      <div class="v-field" style="justify-content: flex-end;">
        <button type="button" class="v-btn-ghost" disabled={snippetGenerating} onclick={generateProxySnippet}>
          <FileCode2 size={14} /> {snippetGenerating ? t('Generating…') : t('Generate Proxy Config')}
        </button>
      </div>
    </div>
    {#if proxySnippetOut}
      <div class="compose-out" style="margin-top: 12px;">
        <div class="compose-hdr">
          <strong>{proxySnippetOut.filename}</strong>
          <button type="button" class="v-btn-ghost xs-act" onclick={copyProxySnippet}>
            {#if copiedProxySnippet}<Check size={13} /> Copied{:else}<Copy size={13} /> Copy Config{/if}
          </button>
        </div>
        <pre class="code-box">{proxySnippetOut.content}</pre>
      </div>
    {/if}
  </div>
</section>

<style>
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
  .drawer-foot { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 10px; margin-top: 18px; }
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
  .proxy-gen-box {
    margin-top: 16px; padding-top: 16px; border-top: 1px solid var(--stroke);
  }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  .ks-form { display: flex; flex-direction: column; gap: 13px; }
  .ks-switch-row {
    display: flex; align-items: flex-start; gap: 11px; padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke); cursor: pointer;
  }
  .ks-switch-row input[type="checkbox"] { margin-top: 3px; width: 16px; height: 16px; accent-color: #6366f1; flex-shrink: 0; }
  .ks-switch-row strong { display: block; font-size: 0.85rem; color: var(--text); }
  .ks-switch-row span { display: block; font-size: 0.77rem; color: var(--muted); margin-top: 2px; line-height: 1.4; }
  @media (max-width: 960px) {
    .form-grid-2 { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (max-width: 480px) {
    .drawer-foot > * { flex: 1 1 100%; }
  }
  @media (pointer: coarse) {
    .xs-act { min-height: 44px; min-width: 44px; }
  }
</style>
