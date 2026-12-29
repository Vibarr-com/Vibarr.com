<script>
  import { onMount, untrack } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { Search, Plus, Trash2, CheckCircle2, X, AlertTriangle, PlugZap, Download } from '@lucide/svelte';
  import { prowlarrRoot, offersProwlarrImport } from './indexerForm.js';

  let { indexers = [], profiles = [], isOwner = true, onRefresh, onNotice } = $props();

  let indexerPresets = $state([]);
  let selectedIdxPreset = $state('');
  let showAddIndexer = $state(false);
  let newIdxName = $state('');
  let newIdxProto = $state('newznab');
  let newIdxURL = $state('');
  let newIdxKey = $state('');
  let idxTestingFeed = $state(false);
  let idxFeedTest = $state(null);
  let testingIdxMap = $state({});
  let idxQuery = $state('');
  let idxProfileId = $state('2160p-dv-remux');
  let idxVerdicts = $state([]);
  let searchingIdx = $state(false);
  let savingIdx = $state(false);
  let feedTestSeq = 0;
  let searchSeq = 0;
  let saveNeedsForce = $state(false);
  let importingProwlarr = $state(false);
  const showProwlarrImport = $derived(offersProwlarrImport({ preset: selectedIdxPreset, url: newIdxURL, test: idxFeedTest }));

  // A test result belongs to the values it was run with.
  $effect(() => {
    newIdxURL; newIdxKey; newIdxProto;
    untrack(() => {
      saveNeedsForce = false;
      if (idxFeedTest || idxTestingFeed) {
        ++feedTestSeq;
        idxFeedTest = null;
        idxTestingFeed = false;
      }
    });
  });

  $effect(() => {
    if (profiles.length > 0 && !profiles.some((p) => p.id === idxProfileId)) {
      idxProfileId = profiles[0].id;
    }
  });

  let activeIdxPreset = $derived(
    indexerPresets.find((p) => p.id === selectedIdxPreset) || null
  );

  async function loadIndexerPresets() {
    try {
      const res = await fetch('/api/v1/indexers/presets');
      if (res.ok) indexerPresets = await res.json();
    } catch {
      onNotice?.(t('Could not load indexer presets.'));
    }
  }

  function applyIndexerPreset(presetId) {
    ++feedTestSeq;
    idxTestingFeed = false;
    selectedIdxPreset = presetId;
    idxFeedTest = null;
    const p = indexerPresets.find((x) => x.id === presetId);
    if (!p) return;
    newIdxProto = p.protocol || 'newznab';
    const nextURL = p.group === 'custom' ? '' : p.base_url;
    if (nextURL !== newIdxURL) {
      newIdxKey = '';
    }
    if (p.group === 'custom') {
      newIdxName = '';
      newIdxURL = '';
    } else {
      newIdxName = p.name;
      newIdxURL = p.base_url;
    }
  }

  async function testIndexerFeed() {
    if (!newIdxURL.trim()) return;
    const seq = ++feedTestSeq;
    idxTestingFeed = true;
    idxFeedTest = null;
    try {
      const res = await fetch('/api/v1/indexers/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ protocol: newIdxProto, base_url: newIdxURL.trim(), api_key: newIdxKey }),
      });
      if (seq !== feedTestSeq) return;
      const data = await res.json().catch(() => ({}));
      if (seq !== feedTestSeq) return;
      if (res.ok) {
        idxFeedTest = data;
      } else {
        idxFeedTest = { ok: false, detail: data.detail || tf('Test failed (HTTP {status})', { status: res.status }) };
      }
    } catch (err) {
      if (seq === feedTestSeq) {
        idxFeedTest = { ok: false, detail: err?.message || t('Network error. Please try again.') };
      }
    } finally {
      if (seq === feedTestSeq) idxTestingFeed = false;
    }
    return seq === feedTestSeq ? idxFeedTest : null;
  }

  async function importFromProwlarr() {
    if (importingProwlarr) return;
    const base = prowlarrRoot(newIdxURL);
    if (!base || !newIdxKey.trim()) {
      onNotice?.(t("Enter Prowlarr's address and API key first (Prowlarr → Settings → General)."));
      return;
    }
    importingProwlarr = true;
    try {
      const res = await fetch('/api/v1/bridge/migrate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ app: 'prowlarr', base_url: base, api_key: newIdxKey }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(d.detail || `${t('Import failed.')} (HTTP ${res.status})`);
        return;
      }
      if ((d.found || 0) === 0) {
        onNotice?.(t('Prowlarr has no indexers switched on yet. Add them in Prowlarr first.'));
        return;
      }
      onNotice?.(tf('Imported {n} indexers from Prowlarr ({skipped} skipped).', { n: d.imported || 0, skipped: d.skipped || 0 }));
      selectedIdxPreset = '';
      newIdxName = ''; newIdxURL = ''; newIdxKey = '';
      idxFeedTest = null;
      showAddIndexer = false;
      await onRefresh?.();
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    } finally {
      importingProwlarr = false;
    }
  }

  async function testSavedIndexer(id) {
    if (testingIdxMap[id]) return;
    testingIdxMap = { ...testingIdxMap, [id]: true };
    try {
      const res = await fetch(`/api/v1/indexers/${id}/test`, { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(data.health_status === 'healthy'
          ? tf('Indexer "{name}" is healthy.', { name: data.name })
          : tf('Indexer "{name}" failed: {error}', { name: data.name, error: data.last_error || data.health_status }));
        await onRefresh?.();
      } else {
        onNotice?.(data.detail || tf('Test failed (HTTP {status})', { status: res.status }));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    } finally {
      const next = { ...testingIdxMap };
      delete next[id];
      testingIdxMap = next;
    }
  }

  async function addIndexer(e, force = false) {
    e?.preventDefault?.();
    if (savingIdx) return;
    savingIdx = true;
    try {
      if (!force) {
        const tested = idxFeedTest?.ok ? idxFeedTest : await testIndexerFeed();
        if (!tested) return;
        if (!tested.ok) {
          saveNeedsForce = true;
          return;
        }
      }
      const res = await fetch('/api/v1/indexers', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: newIdxName.trim(), protocol: newIdxProto, base_url: newIdxURL.trim(), api_key: newIdxKey }),
      });
      if (res.ok) {
        const created = await res.json().catch(() => ({}));
        selectedIdxPreset = '';
        newIdxName = ''; newIdxURL = ''; newIdxKey = '';
        idxFeedTest = null;
        saveNeedsForce = false;
        showAddIndexer = false;
        onNotice?.(t('Indexer connected.'));
        if (created?.id && !force) await fetch(`/api/v1/indexers/${created.id}/test`, { method: 'POST' }).catch(() => {});
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to save indexer.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    } finally {
      savingIdx = false;
    }
  }

  let togglingIdxMap = $state({});

  async function patchIndexer(ix, change, notice = '') {
    if (togglingIdxMap[ix.id]) return;
    togglingIdxMap = { ...togglingIdxMap, [ix.id]: true };
    try {
      const res = await fetch(`/api/v1/indexers/${ix.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(change),
      });
      if (res.ok) {
        if (notice) onNotice?.(notice);
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to update indexer.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    } finally {
      const next = { ...togglingIdxMap };
      delete next[ix.id];
      togglingIdxMap = next;
    }
  }

  function toggleIndexerAutoHunt(ix) {
    const nextVal = !(ix.auto_hunt !== false);
    return patchIndexer(ix, { auto_hunt: nextVal }, nextVal
      ? tf('"{name}" included in automated background hunts.', { name: ix.name })
      : tf('"{name}" set to Manual Search only (excluded from Auto Hunt).', { name: ix.name }));
  }

  function turnOnIndexer(ix) {
    return patchIndexer(ix, { enabled: true });
  }

  async function deleteIndexer(ix) {
    const ok = await confirmAction({
      title: t('Remove Indexer'),
      message: tf('Remove indexer “{name}”?', { name: ix.name }),
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    try {
      const res = await fetch(`/api/v1/indexers/${ix.id}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(tf('Removed indexer "{name}".', { name: ix.name }));
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to remove indexer.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error. Please try again.'));
    }
  }

  async function runIndexerSearch(e) {
    e.preventDefault();
    const seq = ++searchSeq;
    searchingIdx = true;
    idxVerdicts = [];
    try {
      const res = await fetch('/api/v1/indexers/search', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query: idxQuery, profile_id: idxProfileId }),
      });
      if (seq !== searchSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (seq !== searchSeq) return;
        idxVerdicts = data.verdicts || [];
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || tf('Search failed (HTTP {status}).', { status: res.status }));
      }
    } catch (err) {
      if (seq === searchSeq) onNotice?.(err?.message || t('Network error searching indexers.'));
    } finally {
      if (seq === searchSeq) searchingIdx = false;
    }
  }

  onMount(() => {
    if (isOwner) loadIndexerPresets();
  });
</script>

<div class="v-page-head">
  <div>
    <h2>{t('Indexers')}</h2>
    <p>{t('Where Vibarr searches for new releases. An indexer that keeps failing is paused for 2 minutes, then tried again.')}</p>
  </div>
  <div class="v-head-actions">
    <button type="button" class="v-btn" onclick={() => {
      if (showAddIndexer) {
        ++feedTestSeq;
        idxTestingFeed = false;
        idxFeedTest = null;
        newIdxKey = '';
      }
      showAddIndexer = !showAddIndexer;
    }}>
      {#if showAddIndexer}<X size={15} /> Close{:else}<Plus size={15} /> Add Indexer{/if}
    </button>
  </div>
</div>

<div class="s-stack">
  {#if showAddIndexer}
    <form class="v-drawer" onsubmit={addIndexer}>
      <div class="card-top">
        <div>
          <p class="v-kicker">NEW INDEXER</p>
          <h3>Connect Newznab or Torznab Feed</h3>
        </div>
      </div>

      <label class="v-field" style="margin-bottom: 14px;">
        <span class="v-field-label">Provider Preset (Prefills Name, Protocol &amp; API URL)</span>
        <select
          id="idx-preset-select"
          name="indexer_preset"
          class="v-input"
          value={selectedIdxPreset}
          onchange={(e) => applyIndexerPreset(e.currentTarget.value)}
        >
          <option value="">{t('— Select a Usenet provider, proxy, or custom feed —')}</option>
          <optgroup label="Usenet Indexers (Newznab — Prefilled URLs)">
            {#each indexerPresets.filter((p) => p.group === 'usenet') as p}
              <option value={p.id}>{p.name} — {p.base_url}</option>
            {/each}
          </optgroup>
          <optgroup label="Indexer Proxies (Torznab)">
            {#each indexerPresets.filter((p) => p.group === 'proxy') as p}
              <option value={p.id}>{p.name} — {p.base_url}</option>
            {/each}
          </optgroup>
          <optgroup label="Custom Feed">
            {#each indexerPresets.filter((p) => p.group === 'custom') as p}
              <option value={p.id}>{p.name}</option>
            {/each}
          </optgroup>
        </select>
        {#if activeIdxPreset?.note}
          <span class="v-field-hint">{activeIdxPreset.note}</span>
        {/if}
      </label>

      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">Indexer Name</span>
          <input id="settingsview-input-16" name="settingsview_input_16" class="v-input" type="text" placeholder="e.g. NZBgeek or Prowlarr" bind:value={newIdxName} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">Protocol</span>
          <select id="settingsview-select-17" name="settingsview_select_17" class="v-input" bind:value={newIdxProto}>
            <option value="newznab">{t('Newznab (Usenet)')}</option>
            <option value="torznab">{t('Torznab (BitTorrent)')}</option>
          </select>
        </label>
        <label class="v-field">
          <span class="v-field-label">API Base URL</span>
          <input id="settingsview-input-18" name="settingsview_input_18" class="v-input" type="text" inputmode="url" autocapitalize="off" spellcheck="false" placeholder="https://api.nzbgeek.info" bind:value={newIdxURL} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">API Key</span>
          <input id="settingsview-input-19" name="settingsview_input_19" class="v-input" type="password" autocomplete="new-password" placeholder="Paste your indexer API key" bind:value={newIdxKey} />
        </label>
      </div>

      {#if idxFeedTest}
        <div class="probe-banner" class:ok={idxFeedTest.ok} class:err={!idxFeedTest.ok} style="margin-top: 12px;">
          {#if idxFeedTest.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
          <span>{idxFeedTest.detail}</span>
        </div>
        {#if saveNeedsForce && !idxFeedTest.ok}
          <p class="probe-help">{t('The test did not pass, so nothing was saved. Fix the address or API key and test again, or save anyway if the indexer is only down for now.')}</p>
        {/if}
      {/if}

      {#if showProwlarrImport}
        <div class="prowlarr-import">
          <p class="sub">{t('Adds every indexer you have in Prowlarr in one go, using the address and API key above.')}</p>
          <button type="button" class="v-btn-ghost" onclick={importFromProwlarr} disabled={importingProwlarr || !newIdxURL.trim()}>
            <Download size={14} /> {importingProwlarr ? t('Importing…') : t('Import from Prowlarr')}
          </button>
        </div>
      {/if}

      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" onclick={() => { showAddIndexer = false; newIdxKey = ''; idxFeedTest = null; }}>Cancel</button>
        <button type="button" class="v-btn-ghost" onclick={testIndexerFeed} disabled={idxTestingFeed || !newIdxURL.trim()}>
          <PlugZap size={14} /> {idxTestingFeed ? 'Testing…' : 'Test Connection'}
        </button>
        {#if saveNeedsForce}
          <button type="button" class="v-btn-ghost" onclick={(e) => addIndexer(e, true)} disabled={savingIdx}>{t('Save anyway')}</button>
        {/if}
        <button type="submit" class="v-btn" disabled={savingIdx || idxTestingFeed}><Plus size={15} /> {savingIdx ? 'Saving…' : 'Save Indexer'}</button>
      </div>
    </form>
  {/if}

  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>{t('Your Indexers')}</h3>
      </div>
      <span class="v-pill cyan tnum">{indexers.length} {t('Total')}</span>
    </div>
    {#if indexers.length === 0}
      <button type="button" class="dashed-add" onclick={() => (showAddIndexer = true)}>
        <span class="da-circle"><Plus size={22} /></span>
        <strong>Add Indexer Feed</strong>
        <span>Pick a prefilled Usenet provider or custom Torznab/Prowlarr feed</span>
      </button>
    {:else}
      <div class="inst-list">
        {#each indexers as ix (ix.id)}
          <div class="inst-row">
            <div class="inst-left">
              <span class="status-dot" class:ok={ix.health_status === 'healthy'} class:warn={ix.health_status !== 'healthy'} role="img" aria-label={ix.health_status === 'healthy' ? t('Healthy') : t('Needs attention')} title={ix.health_status === 'healthy' ? t('Healthy') : t('Needs attention')}></span>
              <div>
                <strong>{ix.name}</strong>
                <span class="inst-meta">{String(ix.protocol || 'newznab').toUpperCase()} · {ix.base_url}</span>
                {#if ix.last_error}
                  <span class="inst-meta" style="color: #fca5a5;">{ix.last_error}</span>
                {/if}
              </div>
            </div>
            <div class="row-right">
              {#if ix.enabled === false}
                <span class="v-pill">{t('Switched off')}</span>
                <button type="button" class="v-btn-ghost sm-act" aria-label={`${t('Turn on')}: ${ix.name}`} onclick={() => turnOnIndexer(ix)} disabled={Boolean(togglingIdxMap[ix.id])}>{t('Turn on')}</button>
              {/if}
              <span class="v-pill" class:emerald={ix.health_status === 'healthy'} class:gold={ix.health_status !== 'healthy'}>{ix.health_status || 'unknown'}</span>
              <button
                type="button"
                class="v-btn-ghost sm-act"
                aria-pressed={ix.auto_hunt !== false}
                title={ix.auto_hunt !== false
                  ? 'Included in automated background hunts — click to restrict this indexer to manual search only'
                  : 'Manual search only (excluded from automated background hunts) — click to re-enable for Auto Hunt'}
                onclick={() => toggleIndexerAutoHunt(ix)}
                disabled={Boolean(togglingIdxMap[ix.id])}
              >
                {ix.auto_hunt !== false ? t('Auto Hunt: ON') : t('Manual Only')}
              </button>
              <button type="button" class="v-btn-ghost sm-act" onclick={() => testSavedIndexer(ix.id)} disabled={Boolean(testingIdxMap[ix.id])}>
                <PlugZap size={13} /> {testingIdxMap[ix.id] ? 'Testing…' : 'Test'}
              </button>
              <button type="button" class="v-btn-danger" aria-label={`Remove indexer ${ix.name}`} title={`Remove ${ix.name}`} onclick={() => deleteIndexer(ix)}><Trash2 size={14} /></button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>

  <form class="v-card" onsubmit={runIndexerSearch}>
    <div class="card-top">
      <div>
        <h3>{t('Test a Search')}</h3>
        <p class="sub">{t('See what your indexers find and how your quality profile ranks each result.')}</p>
      </div>
    </div>
    <div class="form-grid-2">
      <label class="v-field">
        <span class="v-field-label">Search Query</span>
        <input id="settingsview-input-20" name="settingsview_input_20"  class="v-input" type="text" placeholder="e.g. Dune Part Two 2024" bind:value={idxQuery} required />
      </label>
      <label class="v-field">
        <span class="v-field-label">Intent Profile</span>
        <select id="settingsview-select-21" name="settingsview_select_21" class="v-input" bind:value={idxProfileId}>
          {#each profiles as p}<option value={p.id}>{p.name}</option>{/each}
        </select>
      </label>
    </div>
    <div class="drawer-foot">
      <button type="submit" class="v-btn" disabled={searchingIdx}><Search size={15} /> {searchingIdx ? t('Searching…') : t('Search & Rank')}</button>
    </div>
    {#if idxVerdicts.length > 0}
      <div class="inst-list" style="margin-top: 16px;">
        {#each idxVerdicts as v}
          <div class="inst-row">
            <div class="inst-left">
              <span class="status-dot" class:ok={v.accepted} class:err={!v.accepted} aria-hidden="true"></span>
              <div>
                <strong class="mono">{v.release?.raw || ''}</strong>
                <span class="inst-meta">{v.accepted ? tf('Score {n}', { n: v.score }) : t('Rejected by Intent Profile')}</span>
              </div>
            </div>
            <span class="v-pill tnum" class:emerald={v.accepted} class:coral={!v.accepted}>{v.accepted ? `+${v.score}` : 'REJECT'}</span>
          </div>
        {/each}
      </div>
    {/if}
  </form>
</div>

<style>
  .sm-act { height: 34px; padding: 0 14px; font-size: 0.82rem; }
  .dashed-add {
    width: 100%;
    min-height: 170px;
    border-radius: 14px;
    border: 2px dashed rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.28);
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    padding: 24px;
    color: var(--text);
    cursor: pointer;
    transition: all 0.18s ease;
  }
  .dashed-add:hover {
    border-color: #6366f1;
    background: rgba(99, 102, 241, 0.08);
  }
  .da-circle {
    width: 46px; height: 46px; border-radius: 50%; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(99, 102, 241, 0.38);
    transition: box-shadow 0.18s ease, transform 0.18s ease;
  }
  .dashed-add:hover .da-circle {
    transform: scale(1.06);
    box-shadow: 0 0 22px rgba(99, 102, 241, 0.45);
  }
  .dashed-add strong { font-size: 0.96rem; }
  .dashed-add span { font-size: 0.8rem; color: var(--muted); }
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
  .row-right { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }
  .status-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; background: var(--dim); }
  .status-dot.ok { background: var(--emerald); box-shadow: 0 0 8px rgba(56, 189, 125, 0.7); }
  .status-dot.warn { background: var(--gold); }
  .status-dot.err { background: var(--coral); }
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
  .probe-help { margin: 8px 0 0; font-size: 0.84rem; line-height: 1.5; color: var(--text); }
  .prowlarr-import {
    margin-top: 12px; display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px; border: 1px dashed rgba(148, 163, 184, 0.3);
  }
  .prowlarr-import .sub { margin: 0; flex: 1 1 240px; }
  .probe-banner.err { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  @media (max-width: 960px) {
    .form-grid-2 { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top, .row-right { flex-wrap: wrap; }
    .row-right { flex-shrink: 1; }
  }
  @media (max-width: 480px) {
    .drawer-foot > * { flex: 1 1 100%; }
    .inst-row { flex-wrap: wrap; }
  }
  @media (pointer: coarse) {
    .v-btn-danger { min-height: 44px; min-width: 44px; }
  }
</style>
