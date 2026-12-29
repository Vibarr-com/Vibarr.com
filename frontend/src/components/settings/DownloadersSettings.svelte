<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { scrollMotion } from '../../lib/a11y.js';
  import { Plus, Trash2, Sparkles, PlugZap, Pencil, Zap, ShieldCheck } from '@lucide/svelte';
  import DownloadRoutingPanel from '../DownloadRoutingPanel.svelte';
  import DownloadClientDrawer from './DownloadClientDrawer.svelte';
  import NativeTorrentSettings from './NativeTorrentSettings.svelte';
  import { usenetProviderPresets, editFormFor, formatClientMeta } from './downloadClients.js';

  let {
    downloadClients = [],
    effTorrentsEnabled = false, effUsenetEnabled = true,
    protocolLabel = '', downloaderLabel = '',
    onRefresh, onNotice, onOpenGeneral,
  } = $props();

  const nativeUsenetClients = $derived(downloadClients.filter((c) => c.kind === 'vibarr_usenet'));
  const retiredClients = $derived(downloadClients.filter((c) => c.retired));

  let testingClients = $state({});
  let testingAllClients = $state(false);
  let clientTestResults = $state({});

  // The drawer is recreated (drawerSeq) every time it opens, starting from drawerForm.
  let drawerOpen = $state(false);
  let editingClientId = $state(0);
  let drawerForm = $state(null);
  let drawerSeq = $state(0);
  let drawerWrapEl = $state(null);

  function clientStatusLabel(res) {
    if (res?.ok === true) return t('Connected');
    if (res?.ok === false) return t('Failed');
    return t('Not tested');
  }

  function fill(text, values) {
    return text.replace(/\{(\w+)\}/g, (m, k) => (k in values ? String(values[k]) : m));
  }

  function openDrawer(id, form) {
    drawerOpen = true;
    editingClientId = id;
    drawerForm = form;
    drawerSeq += 1;
    queueMicrotask(() => {
      drawerWrapEl?.scrollIntoView({ behavior: scrollMotion(), block: 'nearest' });
    });
  }

  function openBuiltInUsenet(preset = null) {
    openDrawer(0, {
      kind: 'vibarr_usenet',
      name: preset ? preset.name : 'Primary Usenet',
      host: preset ? preset.host : '',
      port: preset ? preset.port : 563,
      tls: preset ? preset.tls !== false : true,
      conns: preset ? preset.conns : 12,
      rebuildURL: true,
    });
  }

  function startEditClient(c) {
    openDrawer(c.id, editFormFor(c));
  }

  function closeClientDrawer(seq = null) {
    if (seq !== null && seq !== drawerSeq) return;
    drawerOpen = false;
    editingClientId = 0;
  }

  function handleClientSaved(id) {
    if (id > 0 && clientTestResults[id]) {
      const next = { ...clientTestResults };
      delete next[id];
      clientTestResults = next;
    }
  }

  async function testClient(id, silent = false) {
    if (testingClients[id]) return;
    testingClients = { ...testingClients, [id]: true };
    try {
      const res = await fetch(`/api/v1/download-clients/${id}/test`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        clientTestResults = { ...clientTestResults, [id]: d };
        if (!silent) onNotice?.(d.ok ? `${d.detail} (${d.latency_ms} ms)` : (d.detail || t('Connection failed.')));
      } else {
        const errObj = { ok: false, detail: d.detail || fill(t('Test failed (HTTP {status})'), { status: res.status }) };
        clientTestResults = { ...clientTestResults, [id]: errObj };
        if (!silent) onNotice?.(errObj.detail);
      }
    } catch (err) {
      const errObj = { ok: false, detail: err?.message || t('Network error testing Usenet provider.') };
      clientTestResults = { ...clientTestResults, [id]: errObj };
      if (!silent) onNotice?.(errObj.detail);
    } finally {
      const next = { ...testingClients };
      delete next[id];
      testingClients = next;
    }
  }

  async function testAllClients() {
    if (testingAllClients || nativeUsenetClients.length === 0) return;
    testingAllClients = true;
    try {
      for (const c of nativeUsenetClients) {
        await testClient(c.id, true);
      }
      const okCount = nativeUsenetClients.filter((c) => clientTestResults[c.id]?.ok).length;
      onNotice?.(fill(t('Tested {count} provider(s): {ok} connected.'), { count: nativeUsenetClients.length, ok: okCount }));
    } finally {
      testingAllClients = false;
    }
  }

  async function removeRetired(c) {
    const ok = await confirmAction({
      title: t('Remove Download Client'),
      message: fill(t('Remove "{name}"?'), { name: c.name }),
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    try {
      const res = await fetch(`/api/v1/download-clients/${c.id}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(fill(t('Removed "{name}".'), { name: c.name }));
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Network error. Please try again.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    }
  }

  async function deleteClient(c) {
    const ok = await confirmAction({
      title: t('Remove Usenet Provider'),
      message: fill(t('Remove Usenet provider "{name}"?'), { name: c.name }),
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    try {
      const res = await fetch(`/api/v1/download-clients/${c.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (editingClientId === c.id) closeClientDrawer();
        onNotice?.(fill(t('Removed Usenet provider "{name}".'), { name: c.name }));
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to remove Usenet provider.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error removing Usenet provider.'));
    }
  }
</script>

<div class="dls-root">
  <!-- Full-width top command strip -->
  <div class="dls-header">
    <div class="dls-header-left">
      <div class="dls-title-row">
        <h2>{t('Downloaders')}</h2>
        <span class="dls-mode-chip">
          <Sparkles size={13} />
          <span>{t(protocolLabel)} · {t(downloaderLabel)}</span>
        </span>
        {#if onOpenGeneral}
          <button type="button" class="v-btn-ghost sm-b" onclick={() => onOpenGeneral?.()}>
            {t('Change in Mode Wizard →')}
          </button>
        {/if}
      </div>
      <p class="dls-subtitle">
        {t(effTorrentsEnabled
          ? 'Usenet and BitTorrent downloads are built into Vibarr, so there are no extra download apps to set up.'
          : 'Downloads go straight into your staging folder, are checked and unpacked, then moved into your library.')}
      </p>
    </div>

    <div class="dls-header-actions">
      {#if nativeUsenetClients.length > 0}
        <button type="button" class="v-btn-ghost dls-act-btn" onclick={testAllClients} disabled={testingAllClients} aria-label={testingAllClients ? t('Testing All…') : t('Test All')} title={testingAllClients ? t('Testing All…') : t('Test All')}>
          <PlugZap size={14} /> <span class="mob-lbl">{testingAllClients ? t('Testing All…') : t('Test All')}</span>
        </button>
      {/if}
      {#if effUsenetEnabled}
        <button type="button" class="v-btn dls-act-btn" onclick={() => openBuiltInUsenet()} aria-label={t(nativeUsenetClients.length > 0 ? 'Add Backup Provider' : 'Add Usenet Provider')} title={t(nativeUsenetClients.length > 0 ? 'Add Backup Provider' : 'Add Usenet Provider')}>
          <Plus size={15} /> <span class="mob-lbl">{t(nativeUsenetClients.length > 0 ? 'Add Backup Provider' : 'Add Usenet Provider')}</span>
        </button>
      {/if}
    </div>
  </div>

  <!-- Full-width 2-column workspace: Primary management left, Quick Setup & Engine info right -->
  <div class="dls-grid">
    <div class="dls-main-col">
      <!-- Inline Add / Edit Drawer -->
      {#if drawerOpen}
        <div bind:this={drawerWrapEl}>
          {#key drawerSeq}
            <DownloadClientDrawer
              form={drawerForm}
              {editingClientId}
              {drawerSeq}
              onClose={closeClientDrawer}
              onSaved={handleClientSaved}
              {onRefresh}
              {onNotice}
            />
          {/key}
        </div>
      {/if}

      {#if retiredClients.length > 0}
        <section class="v-card dls-panel retired-card" aria-labelledby="dls-retired-title">
          <h3 id="dls-retired-title">{t('Left over from an older version')}</h3>
          {#each retiredClients as c (c.id)}
            <div class="retired-row">
              <p class="sub">
                {fill(t('Vibarr now downloads by itself and no longer sends anything to {name}. Remove it and use your Usenet provider instead. Nothing on your disk is deleted.'), { name: c.name })}
              </p>
              <button type="button" class="v-btn-danger sm-act" onclick={() => removeRetired(c)} aria-label={`${t('Remove')} ${c.name}`}>
                <Trash2 size={14} /> {t('Remove')}
              </button>
            </div>
          {/each}
        </section>
      {/if}

      <!-- 1. Configured Usenet Providers -->
      {#if effUsenetEnabled}
        <section class="v-card dls-panel">
          <div class="dls-panel-head">
            <div class="dls-panel-title">
              <div class="dls-ic emerald">
                <Zap size={17} />
              </div>
              <div>
                <h3>{t('Configured Usenet Providers')}</h3>
                <p class="sub">
                  {nativeUsenetClients.length === 0
                    ? t('Add a Usenet provider on the right to start downloading natively into Staging.')
                    : `${nativeUsenetClients.length} ${t('Configured')}`}
                </p>
              </div>
            </div>
          </div>

          {#if nativeUsenetClients.length > 0}
            <div class="dls-table">
              <div class="dls-thead" aria-hidden="true">
                <span>{t('Server')}</span>
                <span>{t('Connection')}</span>
                <span class="num">{t('Actions')}</span>
              </div>
              {#each nativeUsenetClients as c (c.id)}
                <div class="dls-trow" class:is-off={!c.enabled}>
                  <div class="dls-cell-name">
                    <span class="status-dot" class:ok={clientTestResults[c.id]?.ok === true} class:err={clientTestResults[c.id]?.ok === false} role="img" aria-label={clientStatusLabel(clientTestResults[c.id])} title={clientStatusLabel(clientTestResults[c.id])}></span>
                    <div class="dls-name-stack">
                      <div class="dls-name-line">
                        <strong>{c.name}</strong>
                        <span class="v-pill emerald">{t('Built-In Usenet')}</span>
                        {#if c.provider_role === 'backup'}
                          <span class="v-pill">{t('Backup')}</span>
                        {:else}
                          <span class="v-pill">{t('Primary')}</span>
                        {/if}
                        {#if !c.enabled}
                          <span class="v-pill">{t('Switched off')}</span>
                        {/if}
                      </div>
                      {#if clientTestResults[c.id]}
                        <span class="dls-test-line" class:ok={clientTestResults[c.id].ok} class:err={!clientTestResults[c.id].ok}>
                          {clientTestResults[c.id].detail}{#if clientTestResults[c.id].ok && clientTestResults[c.id].latency_ms} · {clientTestResults[c.id].latency_ms} ms{/if}
                        </span>
                      {/if}
                    </div>
                  </div>

                  <div class="dls-cell-meta">
                    <span class="inst-meta mono">{formatClientMeta(c)}</span>
                    {#if clientTestResults[c.id]}
                      <span class="v-pill" class:emerald={clientTestResults[c.id].ok} class:crimson={!clientTestResults[c.id].ok}>
                        {clientTestResults[c.id].ok ? t('Connected') : t('Error')}
                      </span>
                    {/if}
                  </div>

                  <div class="dls-cell-act">
                    <button type="button" class="v-btn-ghost sm-act" onclick={() => testClient(c.id)} disabled={Boolean(testingClients[c.id]) || testingAllClients} aria-label={`${t('Test')} ${c.name}`} title={`${t('Test')} ${c.name}`}>
                      <PlugZap size={14} /> <span class="mob-lbl">{testingClients[c.id] ? t('Testing…') : t('Test')}</span>
                    </button>
                    <button type="button" class="v-btn-ghost sm-act" onclick={() => startEditClient(c)} aria-label={`${t('Edit')} ${c.name}`} title={`${t('Edit')} ${c.name}`}>
                      <Pencil size={14} /> <span class="mob-lbl">{t('Edit')}</span>
                    </button>
                    <button type="button" class="v-btn-danger sm-act" onclick={() => deleteClient(c)} aria-label={`${t('Remove')} ${c.name}`} title={`${t('Remove')} ${c.name}`}>
                      <Trash2 size={14} /> <span class="mob-lbl">{t('Remove')}</span>
                    </button>
                  </div>
                </div>
              {/each}
            </div>
          {:else}
            <div class="dls-empty">
              <p class="sub">{t('No Usenet providers configured yet.')}</p>
              <button type="button" class="v-btn sm-act" onclick={() => openBuiltInUsenet()}>
                <Plus size={14} /> {t('Add Usenet Provider')}
              </button>
            </div>
          {/if}
        </section>
      {/if}

      <!-- 2. Built-In BitTorrent Engine -->
      {#if effTorrentsEnabled}
        <NativeTorrentSettings {onRefresh} {onNotice} />
      {/if}

      <!-- 3. Download Routing (priority, ratio sharing, backup fill servers) -->
      {#if effUsenetEnabled}
        <DownloadRoutingPanel downloadClients={nativeUsenetClients} {onRefresh} {onNotice} />
      {/if}
    </div>

    <!-- RIGHT RAIL: Quick Usenet Provider Setup & Built-In Architecture note -->
    <aside class="dls-side-col">
      {#if effUsenetEnabled}
        <section class="v-card dls-side-card native-dl-card">
          <div class="dls-side-head">
            <div class="dls-ic emerald"><Zap size={16} /></div>
            <div>
              <h3>{t('Quick Provider Setup')}</h3>
              <p class="sub">{t('Built-In · Recommended')}</p>
            </div>
          </div>
          <div class="preset-grid">
            {#each usenetProviderPresets as p (p.id)}
              <button type="button" class="preset-btn" onclick={() => openBuiltInUsenet(p)}>
                <span class="preset-name">{p.name}</span>
                <span class="preset-host tnum">{p.host}:{p.port}</span>
              </button>
            {/each}
          </div>
          <button type="button" class="v-btn-ghost custom-server-btn" onclick={() => openBuiltInUsenet()}>
            <Plus size={14} /> {t('Custom NNTP Server')}
          </button>
        </section>
      {/if}

      <details class="v-card dls-side-card dls-about">
        <summary class="dls-side-head">
          <div class="dls-ic indigo"><ShieldCheck size={16} /></div>
          <div>
            <h3>{t('All-In-One Built-In Engine')}</h3>
            <p class="sub">{t('Direct staging & instant atomic imports')}</p>
          </div>
        </summary>
        <p class="sub">
          {t('Vibarr runs its own encrypted NNTP Usenet and VPN-guarded BitTorrent engines directly inside one container — no external download client APIs, no mismatched Docker volume paths, and automatic cleanup after import.')}
        </p>
        <p class="sub" style="margin-top: 8px;">
          {t('Using Sonarr or Radarr? Keep them connected in Apps — they manage their own downloaders while Vibarr tracks your requests gently in the background.')}
        </p>
      </details>
    </aside>
  </div>
</div>

<style>
  .retired-card { border-color: rgba(245, 158, 11, 0.4); }
  .retired-card h3 { margin: 0 0 8px; font-size: 1rem; }
  .retired-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .retired-row .sub { flex: 1 1 260px; margin: 0; }
  .dls-root {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .dls-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 16px;
    flex-wrap: wrap;
    padding: 14px 18px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .dls-header-left { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
  .dls-title-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .dls-title-row h2 { margin: 0; font-size: 1.2rem; font-weight: 700; color: #f8fafc; }
  .dls-mode-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 10px;
    border-radius: 999px;
    font-size: 0.78rem;
    font-weight: 600;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.32);
    color: #6ee7b7;
  }
  .dls-subtitle { margin: 0; font-size: 0.86rem; color: var(--muted); line-height: 1.4; max-width: 78ch; }
  .dls-header-actions { display: flex; align-items: center; gap: 8px; flex-shrink: 0; flex-wrap: wrap; }
  .dls-act-btn { height: 36px; padding: 0 14px; font-size: 0.86rem; }

  .dls-grid {
    display: grid;
    grid-template-columns: minmax(0, 1.55fr) minmax(340px, 0.85fr);
    gap: 18px;
    align-items: start;
    width: 100%;
  }
  .dls-main-col, .dls-side-col {
    display: flex;
    flex-direction: column;
    gap: 16px;
    min-width: 0;
  }

  .dls-panel { padding: 18px; }
  .dls-panel-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    margin-bottom: 14px;
    flex-wrap: wrap;
  }
  .dls-panel-title { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .dls-panel-title h3, .dls-side-head h3 { margin: 0; font-size: 1rem; font-weight: 700; color: #f8fafc; }
  .dls-ic {
    width: 36px;
    height: 36px;
    border-radius: 10px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
  }
  .dls-ic.emerald { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(52, 211, 153, 0.34); }
  .dls-ic.indigo { background: rgba(99, 102, 241, 0.18); color: #c7d2fe; border: 1px solid rgba(129, 140, 248, 0.36); }

  .dls-table {
    border: 1px solid rgba(148, 163, 184, 0.16);
    border-radius: 10px;
    overflow: hidden;
    background: rgba(2, 6, 23, 0.35);
  }
  .dls-thead, .dls-trow {
    display: grid;
    grid-template-columns: minmax(210px, 1.2fr) minmax(180px, 1fr) auto;
    align-items: center;
    gap: 12px;
    padding: 10px 14px;
  }
  .dls-thead {
    background: rgba(15, 23, 42, 0.85);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
    font-size: 0.74rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: #94a3b8;
  }
  .dls-thead .num { text-align: right; }
  .dls-trow {
    border-bottom: 1px solid rgba(148, 163, 184, 0.1);
    transition: background 0.12s ease;
  }
  .dls-trow:last-child { border-bottom: none; }
  .dls-trow.is-off .dls-name-stack, .dls-trow.is-off .dls-cell-meta { opacity: 0.6; }
  .dls-trow:hover { background: rgba(99, 102, 241, 0.06); }

  .dls-cell-name { display: flex; align-items: center; gap: 10px; min-width: 0; }
  .dls-name-stack { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  .dls-name-line { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .dls-name-line strong { font-size: 0.94rem; color: #f8fafc; }
  .dls-test-line { font-size: 0.78rem; }
  .dls-test-line.ok { color: #6ee7b7; }
  .dls-test-line.err { color: #fda4af; }

  .dls-cell-meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; }
  .inst-meta { font-size: 0.82rem; color: var(--muted); word-break: break-word; }
  .inst-meta.mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; color: #cbd5e1; }
  .dls-cell-act { display: flex; align-items: center; justify-content: flex-end; gap: 6px; flex-wrap: wrap; }

  .dls-empty {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 18px 16px;
    border-radius: 10px;
    border: 1px dashed rgba(148, 163, 184, 0.24);
    background: rgba(2, 6, 23, 0.28);
  }

  .dls-side-card { padding: 16px; }
  .dls-about > summary { cursor: pointer; list-style: none; margin-bottom: 0; }
  .dls-about > summary::-webkit-details-marker { display: none; }
  .dls-about[open] > summary { margin-bottom: 12px; }
  .native-dl-card {
    border-color: rgba(52, 211, 153, 0.3);
    background: linear-gradient(155deg, rgba(16, 185, 129, 0.08) 0%, rgba(15, 23, 42, 0.78) 65%);
  }
  .dls-side-head {
    display: flex;
    align-items: center;
    gap: 10px;
    margin-bottom: 12px;
  }
  .preset-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
    margin-bottom: 10px;
  }
  .preset-btn {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 2px;
    padding: 9px 11px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.72);
    color: #f8fafc;
    cursor: pointer;
    text-align: left;
    transition: border-color 0.14s ease, background 0.14s ease;
  }
  .preset-btn:hover {
    border-color: rgba(129, 140, 248, 0.65);
    background: rgba(30, 41, 59, 0.9);
  }
  .preset-name { font-size: 0.86rem; font-weight: 700; color: #f8fafc; }
  .preset-host { font-size: 0.74rem; color: #94a3b8; font-family: ui-monospace, SFMono-Regular, monospace; word-break: break-all; }
  .custom-server-btn { width: 100%; justify-content: center; height: 36px; font-size: 0.85rem; }

  .sm-act { height: 32px; padding: 0 11px; font-size: 0.82rem; }
  .sub { margin: 3px 0 0; font-size: 0.83rem; color: var(--muted); line-height: 1.42; }
  .status-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; background: var(--dim); }
  .status-dot.ok { background: var(--emerald); box-shadow: 0 0 8px rgba(56, 189, 125, 0.7); }
  .status-dot.err { background: var(--coral); }


  @media (max-width: 1120px) {
    .dls-grid { grid-template-columns: 1fr; }
  }
  @media (max-width: 768px) {
    .dls-thead { display: none; }
    .dls-trow {
      grid-template-columns: 1fr;
      gap: 8px;
      padding: 12px;
    }
    .dls-cell-act { justify-content: flex-start; }
    .preset-grid { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .dls-header { padding: 11px 12px; gap: 10px; }
    .dls-subtitle { display: none; }
    .mob-lbl { display: none; }
    .dls-act-btn, .sm-act { min-width: 38px; min-height: 38px; padding: 0 10px; justify-content: center; }
  }
  @media (pointer: coarse) {
    .v-btn-danger { min-height: 44px; min-width: 44px; }
  }
</style>
