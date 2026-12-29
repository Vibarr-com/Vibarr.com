<script>
  import { untrack } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { CheckCircle2, X, Save, AlertTriangle, PlugZap } from '@lucide/svelte';
  import NumericSelect from '../NumericSelect.svelte';
  import {
    usenetProviderPresets, nntpPortOptions, nntpConnOptions,
    buildClientURL, isAuthRejected,
  } from './downloadClients.js';

  let {
    form = null, editingClientId = 0, drawerSeq = 0,
    onClose, onSaved = null, onRefresh, onNotice,
  } = $props();

  const init = untrack(() => ({
    kind: 'vibarr_usenet', name: 'Primary Usenet', host: '', port: 563, url: '',
    user: '', category: 'vibarr', tls: true, conns: 12, enabled: true, ...(form || {}),
  }));

  let newClientName = $state(init.name);
  let newClientHost = $state(init.host);
  let newClientPort = $state(init.port);
  let newClientTLS = $state(init.tls);
  let newClientConns = $state(init.conns);
  let newClientURL = $state(init.rebuildURL || !init.url ? buildClientURL(init) : init.url);
  let newClientUser = $state(init.user);
  let newClientSecret = $state('');
  let newClientEnabled = $state(init.enabled !== false);
  let testingDraftClient = $state(false);
  let draftClientTest = $state(null);
  let savingClient = $state(false);
  let saveNeedsForce = $state(false);
  let testSeq = 0;

  // A test result belongs to the values it was run with.
  $effect(() => {
    newClientUser; newClientSecret;
    untrack(() => {
      saveNeedsForce = false;
      if (draftClientTest || testingDraftClient) {
        ++testSeq;
        draftClientTest = null;
        testingDraftClient = false;
      }
    });
  });

  const draftAuthRejected = $derived(isAuthRejected(draftClientTest));

  function currentBuiltURL() {
    if (newClientHost.trim()) {
      return buildClientURL({
        kind: 'vibarr_usenet', host: newClientHost,
        port: newClientPort, tls: newClientTLS, conns: newClientConns,
      });
    }
    return newClientURL.trim();
  }

  function rebuildClientURL() {
    saveNeedsForce = false;
    ++testSeq;
    testingDraftClient = false;
    newClientURL = buildClientURL({
      kind: 'vibarr_usenet', host: newClientHost,
      port: newClientPort, tls: newClientTLS, conns: newClientConns,
    });
    draftClientTest = null;
  }

  function applyUsenetPreset(preset) {
    if (!newClientName || usenetProviderPresets.some((p) => p.name === newClientName) || newClientName === 'Primary Usenet') {
      newClientName = preset.name;
    }
    newClientHost = preset.host;
    newClientPort = preset.port;
    newClientTLS = preset.tls !== false;
    newClientConns = preset.conns;
    rebuildClientURL();
  }

  function closeClientDrawer() {
    onClose?.(drawerSeq);
  }

  async function testDraftClient() {
    const builtURL = currentBuiltURL();
    newClientURL = builtURL;
    draftClientTest = null;
    if (!builtURL) return null;
    if (editingClientId > 0 && !newClientSecret.trim()) {
      draftClientTest = {
        ok: false,
        detail: t('Enter the provider password above to test draft edits, or click Test on the saved provider row.'),
      };
      return null;
    }
    const seq = ++testSeq;
    testingDraftClient = true;
    try {
      const res = await fetch('/api/v1/download-clients/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: newClientName || 'vibarr_usenet',
          kind: 'vibarr_usenet',
          base_url: builtURL,
          username: newClientUser.trim(),
          secret: newClientSecret,
        }),
      });
      if (seq !== testSeq) return;
      const d = await res.json().catch(() => ({}));
      if (seq !== testSeq) return;
      draftClientTest = res.ok ? d : { ok: false, detail: d.detail || t('Invalid provider settings.') };
    } catch (err) {
      if (seq === testSeq) {
        draftClientTest = { ok: false, detail: err?.message || t('Network error testing Usenet provider.') };
      }
    } finally {
      if (seq === testSeq) testingDraftClient = false;
    }
    return seq === testSeq ? draftClientTest : null;
  }

  async function addClient(e, force = false) {
    e?.preventDefault?.();
    if (savingClient) return;
    savingClient = true;
    try {
      const isEdit = editingClientId > 0;
      if (!force && (!isEdit || newClientSecret.trim() !== '')) {
        const tested = draftClientTest?.ok ? draftClientTest : await testDraftClient();
        if (!tested) return;
        if (!tested.ok) {
          saveNeedsForce = true;
          return;
        }
      }
      const builtURL = currentBuiltURL();
      newClientURL = builtURL;
      const payload = {
        name: newClientName.trim(),
        kind: 'vibarr_usenet',
        base_url: builtURL,
        username: newClientUser.trim(),
        category: 'vibarr',
      };
      if (!isEdit || newClientSecret.trim() !== '') {
        payload.secret = newClientSecret;
      }
      if (isEdit) payload.enabled = newClientEnabled;
      const res = await fetch(isEdit ? `/api/v1/download-clients/${editingClientId}` : '/api/v1/download-clients', {
        method: isEdit ? 'PATCH' : 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (res.ok) {
        onSaved?.(editingClientId);
        closeClientDrawer();
        onNotice?.(isEdit ? t('Usenet provider updated.') : t('Usenet provider connected.'));
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to save Usenet provider.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error saving Usenet provider.'));
    } finally {
      savingClient = false;
    }
  }
</script>

<form class="v-drawer" onsubmit={addClient}>
  <div class="card-top">
    <div>
      <p class="v-kicker">{t(editingClientId ? 'EDIT USENET PROVIDER' : 'VIBARR BUILT-IN USENET')}</p>
      <h3>{editingClientId ? tf('Edit {name}', { name: newClientName }) : t('Add Usenet Server Provider')}</h3>
    </div>
    <button type="button" class="v-btn-ghost sm-icon" aria-label={t('Close')} onclick={closeClientDrawer}><X size={16} /></button>
  </div>

  <div class="host-chips-row">
    <span class="v-field-label">{t('Provider Presets:')}</span>
    {#each usenetProviderPresets as p (p.id)}
      <button type="button" class="host-chip" class:active={newClientHost === p.host} aria-pressed={newClientHost === p.host} onclick={() => applyUsenetPreset(p)}>{p.name}</button>
    {/each}
  </div>

  <div class="form-grid-2">
    <label class="v-field">
      <span class="v-field-label">{t('Provider Name')}</span>
      <input id="nntp-provider-name" name="nntp_provider_name" class="v-input" type="text" bind:value={newClientName} placeholder="Easynews" required />
    </label>
    <label class="v-field">
      <span class="v-field-label">{t('Usenet Server Host')}</span>
      <input id="nntp-provider-host" name="nntp_provider_host" class="v-input mono" type="text" autocapitalize="off" spellcheck="false" bind:value={newClientHost} oninput={rebuildClientURL} placeholder="news.easynews.com" required />
    </label>
    <div class="v-field">
      <label class="v-field-label" for="nntp-port-select">{t('NNTP Port')}</label>
      <NumericSelect
        id="nntp-port-select"
        name="nntp_port"
        bind:value={newClientPort}
        options={nntpPortOptions}
        min={1}
        max={65535}
        onchange={() => { newClientTLS = Number(newClientPort) !== 119; rebuildClientURL(); }}
      />
    </div>
    <div class="v-field">
      <label class="v-field-label" for="nntp-conns-select">{t('Max Simultaneous Connections')}</label>
      <NumericSelect
        id="nntp-conns-select"
        name="nntp_conns"
        bind:value={newClientConns}
        options={nntpConnOptions}
        min={1}
        max={100}
        onchange={rebuildClientURL}
      />
      <span class="v-field-hint">{t('12–20 connections saturates most gigabit lines with low RAM.')}</span>
    </div>
    <label class="v-field">
      <span class="v-field-label">{t('Usenet Username')}</span>
      <input id="nntp-provider-user" name="nntp_provider_user" class="v-input" type="text" autocomplete="off" autocapitalize="off" spellcheck="false" bind:value={newClientUser} placeholder="Your provider username" required />
    </label>
    <label class="v-field">
      <span class="v-field-label">{t('Usenet Password')} {t(editingClientId ? '(leave blank to keep saved)' : '')}</span>
      <input id="nntp-provider-pass" name="nntp_provider_pass" class="v-input mono" type="password" autocomplete="new-password" bind:value={newClientSecret} placeholder={editingClientId ? '••••••••' : 'Stored write-only'} required={!editingClientId} />
    </label>
    <label class="v-field" style="grid-column: 1 / -1;">
      <span class="v-field-label">{t('Connection Security')}</span>
      <div style="display:flex; align-items:center; gap:10px; padding:8px 12px; border-radius:9px; background:rgba(15,23,42,0.5); border:1px solid rgba(148,163,184,0.16);">
        <input id="nntp-tls-toggle" name="nntp_tls" type="checkbox" bind:checked={newClientTLS} onchange={() => { if (newClientTLS && Number(newClientPort) === 119) newClientPort = 563; if (!newClientTLS && Number(newClientPort) === 563) newClientPort = 119; rebuildClientURL(); }} />
        <span style="font-size:0.84rem; color:#e2e8f0;">{t('Encrypt traffic with SSL/TLS (NNTPS — strongly recommended)')}</span>
      </div>
    </label>
    {#if editingClientId}
      <label class="v-field" style="grid-column: 1 / -1;">
        <span class="v-field-label">{t('Status')}</span>
        <div style="display:flex; align-items:center; gap:10px; padding:8px 12px; border-radius:9px; background:rgba(15,23,42,0.5); border:1px solid rgba(148,163,184,0.16);">
          <input id="nntp-provider-enabled" name="nntp_provider_enabled" type="checkbox" bind:checked={newClientEnabled} />
          <span style="font-size:0.84rem; color:#e2e8f0;">{t('Use this provider for downloads (turn off to pause it without removing it)')}</span>
        </div>
      </label>
    {/if}
  </div>

  {#if draftClientTest}
    <div class="probe-banner" class:ok={draftClientTest.ok} class:err={!draftClientTest.ok} style="margin-top: 12px;">
      {#if draftClientTest.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
      <span>{draftClientTest.detail}{#if draftClientTest.ok && draftClientTest.latency_ms} · {draftClientTest.latency_ms} ms{/if}</span>
    </div>
    {#if draftAuthRejected}
      <p class="probe-help">{t('Your provider did not accept this sign-in. Check the username and password for typos, make sure the account is still active, and if you typed an email address try the account username instead (or the other way round).')}</p>
    {/if}
    {#if saveNeedsForce && !draftClientTest.ok}
      <p class="probe-help">{t('The test did not pass, so nothing was saved. Fix the settings above and test again, or save anyway if the provider is only down for now.')}</p>
    {/if}
  {/if}

  <div class="drawer-foot">
    <button type="button" class="v-btn-ghost" onclick={closeClientDrawer}>{t('Cancel')}</button>
    <button type="button" class="v-btn-ghost" onclick={testDraftClient} disabled={testingDraftClient || !newClientHost.trim()}>
      <PlugZap size={14} /> {testingDraftClient ? t('Testing NNTP…') : t('Test Connection')}
    </button>
    {#if saveNeedsForce}
      <button type="button" class="v-btn-ghost" onclick={(e) => addClient(e, true)} disabled={savingClient}>{t('Save anyway')}</button>
    {/if}
    <button type="submit" class="v-btn" disabled={savingClient || testingDraftClient || !newClientHost.trim()}>
      <Save size={15} /> {savingClient ? t('Saving…') : editingClientId ? t('Save Provider') : t('Save Usenet Provider')}
    </button>
  </div>
</form>

<style>
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px; }
  .drawer-foot { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 10px; margin-top: 18px; }
  .sm-icon { width: 34px; height: 34px; padding: 0; }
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
  .probe-banner.err { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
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
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  .probe-help { margin: 8px 0 0; font-size: 0.84rem; line-height: 1.5; color: var(--text); }
  @media (max-width: 960px) {
    .form-grid-2 { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (max-width: 480px) {
    .drawer-foot > * { flex: 1 1 100%; }
  }
</style>
