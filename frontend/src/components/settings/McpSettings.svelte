<script>
  import { onMount, onDestroy } from 'svelte';
  import { t, uiLocale, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { KeyRound, Trash2, Copy, Check, Sparkles } from '@lucide/svelte';
  import { getBasePath } from '../../lib/base.js';
  import { copyText } from './clipboard.js';

  let { isOwner = true, onNotice } = $props();

  let newKeyName = $state('MCP Client');
  let newKeyScope = $state('read');
  let keyCreating = $state(false);
  let revokingPrefix = $state('');
  let createdKey = $state(null);
  let apiKeys = $state([]);
  let mcpTools = $state([]);
  let mcpTestOutput = $state('');
  let mcpTesting = $state(false);
  let copiedKey = $state(false);
  let copiedMcp = $state(false);
  let copiedSnippet = $state(false);
  let loadError = $state('');
  let requiresPasswordSession = $state(false);
  let copyTimers = [];

  async function loadAPIKeys() {
    loadError = '';
    try {
      const res = await fetch('/api/v1/auth/api-keys');
      if (res.ok) {
        apiKeys = await res.json();
      } else {
        const d = await res.json().catch(() => ({}));
        loadError = d.detail || `${t('Could not load API keys.')} (HTTP ${res.status})`;
      }
    } catch {
      loadError = t('Network error. Please try again.');
    }
  }

  async function loadMCPTools() {
    try {
      const res = await fetch('/api/v1/mcp', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list' }),
      });
      if (res.ok) {
        const data = await res.json().catch(() => ({}));
        mcpTools = data?.result?.tools || [];
      } else {
        onNotice?.(`${t('Could not load the MCP tool list.')} (HTTP ${res.status})`);
      }
    } catch {
      onNotice?.(t('Could not load the MCP tool list.'));
    }
  }

  async function loadAuthSessionState() {
    try {
      const res = await fetch('/api/v1/auth/status');
      if (res.ok) {
        const st = await res.json().catch(() => ({}));
        requiresPasswordSession = Boolean(st.bypass_active || st.no_auth_active);
      }
    } catch {}
  }

  async function testMCPStatus() {
    mcpTesting = true;
    mcpTestOutput = '';
    try {
      const res = await fetch('/api/v1/mcp', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          jsonrpc: '2.0',
          id: 2,
          method: 'tools/call',
          params: { name: 'system_status', arguments: {} },
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        mcpTestOutput = `HTTP ${res.status}: ${data.detail ?? data.error?.message ?? t('MCP request failed')}`;
      } else {
        mcpTestOutput = data?.result?.content?.[0]?.text || JSON.stringify(data, null, 2);
      }
    } catch (err) {
      mcpTestOutput = `${t('Network error')}: ${err?.message || '/api/v1/mcp'}`;
    } finally {
      mcpTesting = false;
    }
  }

  async function createAPIKey(e) {
    e.preventDefault();
    const label = newKeyName.trim();
    if (!label || keyCreating) return;
    if (newKeyScope === 'admin') {
      const ok = await confirmAction({
        title: t('Generate Admin API Key'),
        message: t('Admin keys have full owner REST and MCP access. Generate an admin key?'),
        confirmLabel: t('Generate'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    keyCreating = true;
    createdKey = null;
    try {
      const res = await fetch('/api/v1/auth/api-keys', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: label, scopes: [newKeyScope] }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        createdKey = data;
        newKeyName = '';
        onNotice?.(tf('API key "{name}" generated ({scope}). Copy it now — shown once.', { name: label, scope: newKeyScope }));
        await loadAPIKeys();
      } else {
        onNotice?.(data.detail || t('Failed to generate API key.'));
      }
    } catch (err) {
      onNotice?.(`${t('Failed to generate API key.')} ${err?.message || t('Network error')}`);
    } finally {
      keyCreating = false;
    }
  }

  async function revokeAPIKey(keyItem) {
    if (!keyItem?.prefix || revokingPrefix) return;
    const ok = await confirmAction({
      title: t('Revoke API Key'),
      message: tf('Revoke key “{name}” ({prefix})? Clients using it will stop working immediately.', { name: keyItem.name, prefix: `vbr_${keyItem.prefix}_…` }),
      confirmLabel: t('Revoke'),
      tone: 'danger',
    });
    if (!ok) return;
    revokingPrefix = keyItem.prefix;
    try {
      const res = await fetch(`/api/v1/auth/api-keys/${encodeURIComponent(keyItem.prefix)}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(tf('Revoked API key {prefix}', { prefix: `vbr_${keyItem.prefix}_…` }));
        await loadAPIKeys();
      } else {
        const err = await res.json().catch(() => ({}));
        onNotice?.(err.detail || t('Failed to revoke API key.'));
      }
    } catch (err) {
      onNotice?.(`${t('Failed to revoke API key.')} ${err?.message || t('Network error')}`);
    } finally {
      revokingPrefix = '';
    }
  }

  function mcpClientSnippet() {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:9705';
    const base = getBasePath();
    const keyVal = createdKey?.api_key || 'vbr_YOUR_SCOPED_KEY';
    return JSON.stringify({
      mcpServers: {
        vibarr: {
          type: 'http',
          url: `${origin}${base}/api/v1/mcp`,
          headers: { Authorization: `Bearer ${keyVal}` },
        },
      },
    }, null, 2);
  }

  async function copyVal(val, which) {
    if (!(await copyText(val, onNotice))) return;
    if (which === 'key') { copiedKey = true; copyTimers.push(setTimeout(() => (copiedKey = false), 1500)); }
    if (which === 'mcp') { copiedMcp = true; copyTimers.push(setTimeout(() => (copiedMcp = false), 1500)); }
    if (which === 'snippet') { copiedSnippet = true; copyTimers.push(setTimeout(() => (copiedSnippet = false), 1800)); }
  }

  onMount(() => {
    loadAuthSessionState();
    if (isOwner) {
      loadAPIKeys();
      loadMCPTools();
    }
  });
  onDestroy(() => {
    for (const id of copyTimers) clearTimeout(id);
    copyTimers = [];
  });
</script>

<div class="v-page-head">
  <div>
    <h2>{t('AI / MCP & Keys')}</h2>
    <p>{t('Let compatible MCP assistants inspect your library, run dry-run cleanup previews, simulate releases, and manage schedules safely.')}</p>
  </div>
</div>

<div class="s-stack">
  <section class="v-hero mcp-banner">
    <div class="mcp-top">
      <div>
        <h3 style="margin: 0; font-size: 1.15rem;">{t('Native Model Context Protocol Ready (')}{mcpTools.length} {t('Tools)')}</h3>
        <p class="mcp-sub">Point any MCP-compatible AI client to your local Vibarr endpoint with an <code>Authorization: Bearer vbr_…</code> or <code>X-Api-Key</code> header.</p>
      </div>
      <div class="mcp-btns">
        <button type="button" class="v-btn-ghost" onclick={testMCPStatus} disabled={mcpTesting}>
          <Sparkles size={14} /> {mcpTesting ? 'Testing…' : 'Test Live'}
        </button>
        <button type="button" class="v-btn" onclick={() => copyVal(`${window.location.origin}${getBasePath()}/api/v1/mcp`, 'mcp')}>
          {#if copiedMcp}<Check size={15} /> Copied{:else}<Copy size={15} /> Copy URL{/if}
        </button>
      </div>
    </div>
    <code class="mcp-url">POST {typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:9705'}{getBasePath()}/api/v1/mcp</code>
    <div class="mcp-snippet-head">
      <span class="v-field-label">{t('Remote MCP Client Config')}</span>
      <button type="button" class="v-btn-ghost sm-copy" onclick={() => copyVal(mcpClientSnippet(), 'snippet')}>
        {#if copiedSnippet}<Check size={13} /> Copied{:else}<Copy size={13} /> Copy JSON{/if}
      </button>
    </div>
    <pre class="mcp-pre">{mcpClientSnippet()}</pre>
    {#if mcpTestOutput}
      <div class="mcp-test-box">
        <span class="v-kicker">LIVE SYSTEM_STATUS RESULT</span>
        <pre class="mcp-pre">{mcpTestOutput}</pre>
      </div>
    {/if}
  </section>

  <form class="v-card" onsubmit={createAPIKey}>
    <div class="card-top">
      <div>
        <h3>Generate Scoped API Key</h3>
        <p class="sub">Copy your new key right away. It's only shown once. Keys start with <code>vbr_</code> and are stored securely as a one-way hash.</p>
      </div>
    </div>
    <div class="form-grid-2">
      <label class="v-field">
        <span class="v-field-label">Key Label</span>
        <input id="mcp-key-name" name="api_key_name" class="v-input" type="text" placeholder="My MCP Client" bind:value={newKeyName} required />
      </label>
      <label class="v-field">
        <span class="v-field-label">Permission Scope</span>
        <select id="mcp-key-scope" name="api_key_scope" class="v-input" bind:value={newKeyScope}>
          <option value="read">{t('read — Safe read-only MCP & REST queries')}</option>
          <option value="mcp:write">{t('mcp:write — Read + safe MCP write tools (add movie, events, scan, backup)')}</option>
          <option value="write">{t('write — REST write access + MCP write tools')}</option>
          <option value="admin">{t('admin — Full owner REST & MCP access (use with care)')}</option>
        </select>
      </label>
    </div>
    {#if requiresPasswordSession}
      <p class="sub" role="status" style="margin-bottom: 10px;">{t('Sign in with your password session to generate new API keys.')}</p>
    {/if}
    {#if loadError}
      <p class="sub" role="alert" style="color: var(--coral); margin-bottom: 10px;">{loadError}</p>
    {/if}
    <div class="drawer-foot">
      <button type="submit" class="v-btn" disabled={requiresPasswordSession || keyCreating || !newKeyName.trim()}>
        <Sparkles size={15} /> {keyCreating ? 'Generating…' : 'Generate Key'}
      </button>
    </div>
    {#if createdKey?.api_key}
      <div class="secret-plate" aria-live="polite">
        <div>
          <span class="v-kicker">COPY ONCE — WILL NOT BE SHOWN AGAIN</span>
          <code>{createdKey.api_key}</code>
        </div>
        <button type="button" class="v-btn" onclick={() => copyVal(createdKey.api_key, 'key')}>
          {#if copiedKey}<Check size={14} /> Copied{:else}<Copy size={14} /> Copy Key{/if}
        </button>
      </div>
    {/if}
  </form>

  <!-- Active API Keys (List & Revoke) -->
  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>{t('Active API Keys (')}{apiKeys.length})</h3>
        <p class="sub">Revoke compromised or unused AI client keys immediately.</p>
      </div>
    </div>
    {#if apiKeys.length === 0}
      <div class="empty-strip">
        <KeyRound size={18} />
        <span>No active API keys yet. Generate a scoped key above to connect an AI assistant.</span>
      </div>
    {:else}
      <div class="inst-list">
        {#each apiKeys as k}
          <div class="inst-row">
            <div class="inst-left">
              <span class="status-dot ok"></span>
              <div>
                <strong>{k.name}</strong>
                <span class="inst-meta mono">vbr_{k.prefix}_… · owner: {k.username} {t('· scopes:')} {(k.scopes || []).join(', ')}</span>
                <span class="inst-meta">{k.last_used_at ? `${t('Last used')} ${new Date(k.last_used_at).toLocaleString(uiLocale())}` : t('Never used')}</span>
              </div>
            </div>
            <button
              type="button"
              class="v-btn-danger"
              onclick={() => revokeAPIKey(k)}
              disabled={revokingPrefix === k.prefix}
              aria-label={`Revoke API key ${k.name}`}
              title="Revoke API key"
            ><Trash2 size={14} /></button>
          </div>
        {/each}
      </div>
    {/if}
  </section>

  <!-- Live Registered MCP Tools Catalog -->
  <details class="v-card mcp-tools-card">
    <summary class="card-top mcp-tools-sum">
      <div>
        <h3>{t('Registered MCP Tools (')}{mcpTools.length})</h3>
        <p class="sub">{t('What an AI assistant can do with a key. Deleting, restoring and editing users or keys are never offered.')}</p>
      </div>
      <span class="v-pill">{t('Show list')}</span>
    </summary>
    <div class="mcp-tool-grid">
      {#each mcpTools as tool}
        <div class="mcp-tool-card">
          <div class="mcp-tool-head">
            <code class="mcp-tool-name">{tool.name}</code>
            <div class="mcp-tool-tags">
              <span class="v-pill" class:emerald={tool['x-vibarr-scope'] === 'read'} class:amber={tool['x-vibarr-scope'] !== 'read'}>{tool['x-vibarr-scope'] || 'read'}</span>
              {#if tool['x-vibarr-owner-only']}<span class="v-pill cyan">Owner</span>{/if}
            </div>
          </div>
          <p class="mcp-tool-desc">{tool.description}</p>
        </div>
      {/each}
    </div>
  </details>
</div>

<style>
  .mcp-tools-sum { cursor: pointer; list-style: none; margin-bottom: 0; }
  .mcp-tools-sum::-webkit-details-marker { display: none; }
  .mcp-tools-card[open] .mcp-tools-sum { margin-bottom: 16px; }
  .mcp-tools-card[open] .mcp-tools-sum .v-pill { display: none; }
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
  .drawer-foot { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 10px; margin-top: 18px; }
  .inst-list { display: flex; flex-direction: column; gap: 9px; }
  .inst-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    padding: 12px 14px;
    border-radius: 11px;
    background: var(--canvas);
    border: 1px solid var(--stroke);
  }
  .inst-left { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .inst-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 2px; word-break: break-all; }
  .status-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; background: var(--dim); }
  .status-dot.ok { background: var(--emerald); box-shadow: 0 0 8px rgba(56, 189, 125, 0.7); }
  .empty-strip {
    display: flex;
    align-items: center;
    gap: 11px;
    padding: 14px 16px;
    border-radius: 11px;
    background: var(--canvas);
    border: 1px dashed var(--stroke-strong);
    color: var(--muted);
    font-size: 0.85rem;
    line-height: 1.45;
  }
  .mcp-banner { display: flex; flex-direction: column; gap: 14px; }
  .mcp-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 14px; flex-wrap: wrap; }
  .mcp-sub { margin: 5px 0 0; font-size: 0.86rem; color: #b7c8e0; }
  .mcp-url {
    display: block;
    padding: 11px 14px;
    border-radius: 10px;
    background: rgba(6, 15, 29, 0.65);
    border: 1px solid rgba(229, 185, 85, 0.25);
    color: var(--gold);
    font-size: 0.84rem;
    word-break: break-all;
  }
  .secret-plate {
    margin-top: 16px;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 14px;
    flex-wrap: wrap;
    padding: 14px 16px;
    border-radius: 12px;
    background: var(--canvas);
    border: 1px solid var(--stroke-gold);
  }
  .secret-plate code { display: block; color: var(--gold-text); font-weight: 700; font-size: 0.9rem; word-break: break-all; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  .mcp-btns { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .mcp-snippet-head { display: flex; justify-content: space-between; align-items: center; margin-top: 14px; margin-bottom: 6px; }
  .sm-copy { height: 28px; font-size: 0.74rem; padding: 0 10px; }
  .mcp-pre {
    margin: 0; padding: 12px 14px; border-radius: 10px; overflow-x: auto;
    background: rgba(7, 13, 25, 0.8); border: 1px solid var(--stroke);
    font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.76rem; color: #cbd5e1; line-height: 1.45;
  }
  .mcp-test-box { margin-top: 12px; display: flex; flex-direction: column; gap: 6px; }
  .mcp-tool-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  .mcp-tool-card {
    padding: 11px 13px; border-radius: 10px; background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke);
    display: flex; flex-direction: column; gap: 6px;
  }
  .mcp-tool-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .mcp-tool-name { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; font-weight: 700; color: #a5b4fc; }
  .mcp-tool-tags { display: flex; align-items: center; gap: 5px; }
  .mcp-tool-desc { margin: 0; font-size: 0.77rem; color: var(--muted); line-height: 1.4; }
  @media (max-width: 960px) {
    .form-grid-2, .mcp-tool-grid { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (max-width: 480px) {
    .drawer-foot > * { flex: 1 1 100%; }
    .inst-row { flex-wrap: wrap; }
  }
  @media (pointer: coarse) {
    .v-btn-danger { min-height: 44px; min-width: 44px; }
  }
</style>
