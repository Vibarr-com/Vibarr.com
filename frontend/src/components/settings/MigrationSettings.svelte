<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { ArrowLeftRight, CheckCircle2, AlertTriangle, Eye, Undo2, FolderSearch } from '@lucide/svelte';

  let { onRefresh, onNotice } = $props();

  const migrateApps = [
    { id: 'radarr', name: 'Radarr', defaultURL: 'http://127.0.0.1:7878', desc: 'Movies, what you monitor, quality choices and the files you already have.' },
    { id: 'sonarr', name: 'Sonarr', defaultURL: 'http://127.0.0.1:8989', desc: 'Series with their real episodes, specials, anime numbering and the files you already have.' },
    { id: 'prowlarr', name: 'Prowlarr', defaultURL: 'http://127.0.0.1:9696', desc: 'Your indexers, searched through Prowlarr.' },
  ];
  let migApp = $state('radarr');
  let migURL = $state('http://127.0.0.1:7878');
  let migKey = $state('');
  let migMissing = $state('keep');
  /** @type {Record<string, string>} */
  let migMaps = $state({});
  let migBusy = $state('');
  let migPreview = $state(null);
  let previewedRequest = $state(null);
  let previewStale = $state(false);
  let migReport = $state(null);
  let migError = $state('');
  let migSeq = 0;

  const appName = $derived(migrateApps.find((m) => m.id === migApp)?.name || migApp);
  const isLibraryApp = $derived(migApp !== 'prowlarr');

  /** t() with {name} placeholders filled in. */
  function tf(key, vals = {}) {
    let out = t(key);
    for (const [k, v] of Object.entries(vals)) out = out.replaceAll(`{${k}}`, String(v));
    return out;
  }

  function resetResults() {
    ++migSeq;
    migPreview = null;
    previewedRequest = null;
    previewStale = false;
    migReport = null;
    migError = '';
  }

  function markPreviewStale() {
    if (migPreview) previewStale = true;
  }

  function selectMigrateApp(m) {
    if (migBusy) return;
    resetResults();
    migApp = m.id;
    migURL = m.defaultURL;
    migKey = '';
    migMaps = {};
  }

  function requestBody(dryRun) {
    const pathMappings = Object.entries(migMaps)
      .filter(([, to]) => to && to.trim())
      .map(([from, to]) => ({ from, to: to.trim() }));
    return {
      app: migApp,
      base_url: migURL.trim(),
      api_key: migKey.trim(),
      dry_run: dryRun,
      path_mappings: pathMappings,
      missing_files: migMissing,
    };
  }

  async function post(path, body) {
    const res = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined,
    });
    const d = await res.json().catch(() => ({}));
    return { ok: res.ok, status: res.status, d };
  }

  async function runPreview() {
    if (migBusy || !migURL.trim() || !migKey.trim()) return;
    const seq = ++migSeq;
    migBusy = 'preview';
    migReport = null;
    migError = '';
    try {
      const test = await post('/api/v1/bridge/test', { app: migApp, base_url: migURL.trim(), api_key: migKey.trim() });
      if (seq !== migSeq) return;
      if (!test.ok || !test.d.ok) {
        migPreview = null;
        previewedRequest = null;
        previewStale = false;
        migError = test.d.detail || t('Could not connect.');
        return;
      }
      const req = requestBody(true);
      const { ok, d } = await post('/api/v1/bridge/migrate', req);
      if (seq !== migSeq) return;
      if (!ok) {
        migPreview = null;
        previewedRequest = null;
        previewStale = false;
        migError = d.detail || t('Could not read the other app.');
        return;
      }
      previewedRequest = req;
      previewStale = false;
      migPreview = { ...d, version: test.d.version };
    } catch (err) {
      if (seq === migSeq) migError = err?.message || t('Network error');
    } finally {
      if (seq === migSeq) migBusy = '';
    }
  }

  async function runImport() {
    if (migBusy || !migPreview || !previewedRequest || previewStale) return;
    const seq = ++migSeq;
    migBusy = 'import';
    migError = '';
    try {
      const { ok, d } = await post('/api/v1/bridge/migrate', { ...previewedRequest, dry_run: false });
      if (seq !== migSeq) return;
      if (!ok) {
        migError = d.detail || t('Import failed.');
        return;
      }
      migReport = d;
      migPreview = null;
      previewedRequest = null;
      previewStale = false;
      migKey = '';
      await onRefresh?.();
    } catch (err) {
      if (seq === migSeq) migError = err?.message || t('Network error');
    } finally {
      if (seq === migSeq) migBusy = '';
    }
  }

  async function runUndo() {
    if (migBusy) return;
    const ok = await confirmAction({
      title: t('Undo the last import'),
      message: migReport?.can_undo
        ? t('Remove what this import added? Files on disk are kept.')
        : t('Remove everything the last import from Radarr, Sonarr or Prowlarr added? Files on disk are kept.'),
      confirmLabel: t('Undo'),
      tone: 'warning',
    });
    if (!ok || migBusy) return;
    migBusy = 'undo';
    migError = '';
    try {
      const { ok: undone, status, d } = await post('/api/v1/bridge/undo');
      if (undone) {
        migReport = null;
        onNotice?.(tf('Import undone: {titles} titles and {indexers} indexers removed.', { titles: d.titles || 0, indexers: d.indexers || 0 }));
        await onRefresh?.();
      } else {
        migError = status === 409 ? t('There is no recent import to undo.') : d.detail || t('Undo failed.');
      }
    } catch (err) {
      migError = err?.message || t('Network error');
    } finally {
      migBusy = '';
    }
  }

  const unit = $derived(migApp === 'sonarr' ? t('series') : migApp === 'radarr' ? t('movies') : t('indexers'));
  const hiddenFolders = $derived((migPreview?.folders || []).filter((f) => f.files > f.found));
</script>

<div class="v-page-head">
  <div>
    <h2>{t('Import from Radarr, Sonarr or Prowlarr')}</h2>
    <p>{t('Vibarr only reads from the other app. It never moves, renames or deletes your files, and you see everything before it is imported.')}</p>
  </div>
</div>

<div class="s-stack">
  <div class="tile-grid-3">
    {#each migrateApps as m (m.id)}
      <button type="button" class="v-tile" class:selected={migApp === m.id} aria-pressed={migApp === m.id} disabled={Boolean(migBusy)} onclick={() => selectMigrateApp(m)}>
        <div class="tile-head"><strong>{m.name}</strong></div>
        <p class="tile-desc">{t(m.desc)}</p>
      </button>
    {/each}
  </div>

  <div class="v-drawer">
    <div class="form-grid-2">
      <label class="v-field">
        <span class="v-field-label">{tf('{app} address', { app: appName })}</span>
        <input id="mig-base-url" name="mig_base_url" class="v-input" type="text" inputmode="url" autocapitalize="off" spellcheck="false" bind:value={migURL} oninput={resetResults} disabled={Boolean(migBusy)} required />
      </label>
      <label class="v-field">
        <span class="v-field-label">{t('API Key')}</span>
        <input id="mig-api-key" name="mig_api_key" class="v-input" type="password" autocomplete="new-password" placeholder={tf('{app}: Settings → General → API Key', { app: appName })} bind:value={migKey} oninput={resetResults} disabled={Boolean(migBusy)} required />
      </label>
    </div>
    <div class="drawer-foot">
      {#if !migReport?.can_undo}
        <button type="button" class="v-btn-ghost" data-test="mig-undo-last" onclick={runUndo} disabled={Boolean(migBusy)}><Undo2 size={14} /> {t('Undo the last import')}</button>
      {/if}
      <button type="button" class="v-btn" data-test="mig-preview" onclick={runPreview} disabled={Boolean(migBusy) || !migURL.trim() || !migKey.trim()}>
        <Eye size={15} /> {migBusy === 'preview' ? t('Checking…') : migPreview ? t('Check again') : t('Check and preview')}
      </button>
    </div>

    {#if migError}
      <div class="probe-banner err" role="alert"><AlertTriangle size={16} /><span>{migError}</span></div>
    {/if}

    {#if migPreview}
      <section class="mig-preview" aria-label={t('Preview')}>
        <p class="mig-summary">
          <CheckCircle2 size={16} />
          <span>
            {tf('{app} {version}: {found} {unit} found.', { app: appName, version: migPreview.version || '', found: migPreview.found, unit })}
            <strong>{tf('{n} to import', { n: migPreview.imported })}</strong>{#if migPreview.existing}, {tf('{n} already in Vibarr', { n: migPreview.existing })}{/if}.
          </span>
        </p>
        <ul class="mig-facts">
          {#if isLibraryApp && migPreview.with_files}
            <li>{tf('{found} of {files} files are already in your Vibarr library folders. They are linked where they are.', { found: migPreview.files_found, files: migPreview.with_files })}</li>
          {/if}
          {#if migPreview.files_missing}
            <li class="warn">{tf('Files Vibarr cannot see: {n}. Add their folder under Root Folders, or say below where this server sees it.', { n: migPreview.files_missing })}</li>
          {/if}
          {#if migPreview.not_monitored}
            <li>{tf('{n} not monitored in {app} stay not monitored.', { n: migPreview.not_monitored, app: appName })}</li>
          {/if}
          {#if migPreview.episodes_left_out}
            <li>{tf('{n} episodes without a file that Sonarr does not monitor are left out.', { n: migPreview.episodes_left_out })}</li>
          {/if}
          {#if migPreview.specials}
            <li>{tf('{n} specials come along.', { n: migPreview.specials })}</li>
          {/if}
          {#if migPreview.anime}
            <li>{tf('{n} anime series keep their absolute episode numbers.', { n: migPreview.anime })}</li>
          {/if}
          {#if migPreview.tagged}
            <li class="muted">{tf('Tags are not brought over ({n} have tags).', { n: migPreview.tagged })}</li>
          {/if}
          {#if migPreview.disabled}
            <li class="muted">{tf('{n} turned off in Prowlarr are skipped.', { n: migPreview.disabled })}</li>
          {/if}
        </ul>

        {#if hiddenFolders.length}
          <div class="mig-block">
            <p class="mig-block-title"><FolderSearch size={14} /> {t('Folders Vibarr cannot see yet')}</p>
            {#each hiddenFolders as f, i (f.path)}
              <label class="v-field mig-map">
                <span class="v-field-label"><code>{f.path}</code> · {tf('{found} of {files} files found', { found: f.found, files: f.files })}</span>
                <input id={`mig-map-${i}`} name={`mig_map_${i}`} class="v-input" type="text" autocapitalize="off" spellcheck="false"
                  placeholder={t('Where this server sees that folder, e.g. /mnt/media/movies')} bind:value={migMaps[f.path]} oninput={markPreviewStale} disabled={Boolean(migBusy)} />
              </label>
            {/each}
            <label class="v-field">
              <span class="v-field-label">{t('Titles whose file Vibarr cannot see')}</span>
              <select id="mig-missing" name="mig_missing" class="v-input" bind:value={migMissing} disabled={Boolean(migBusy)} onchange={() => { markPreviewStale(); runPreview(); }}>
                <option value="keep">{t('Add without downloading again (recommended)')}</option>
                <option value="skip">{t('Leave them out')}</option>
                <option value="download">{t('Add and download again')}</option>
              </select>
            </label>
          </div>
        {/if}

        {#if migPreview.profiles?.length}
          <div class="mig-block">
            <p class="mig-block-title">{t('Quality Profiles')}</p>
            <ul class="mig-profiles">
              {#each migPreview.profiles as p (p.name)}
                <li><span>{p.name}</span><span class="arrow">→</span><strong>{t(p.profile_name)}</strong><span class="muted">({p.titles})</span></li>
              {/each}
            </ul>
          </div>
        {/if}

        {#if previewStale}
          <p class="muted">{t('Settings changed — click Check again to refresh the preview before importing.')}</p>
        {/if}

        <div class="drawer-foot">
          <button type="button" class="v-btn" data-test="mig-run" onclick={runImport} disabled={Boolean(migBusy) || previewStale || (!migPreview.imported && !migPreview.files_found)}>
            <ArrowLeftRight size={15} /> {migBusy === 'import' ? t('Importing…') : tf('Import {n} {unit}', { n: migPreview.imported, unit })}
          </button>
        </div>
      </section>
    {/if}

    {#if migReport}
      <div class="probe-banner ok" role="status">
        <CheckCircle2 size={16} />
        <span class="tnum">
          {tf('Imported {n} {unit} from {app}.', { n: migReport.imported, unit, app: appName })}
          {#if migReport.files_linked}{tf('{n} files linked where they are.', { n: migReport.files_linked })}{/if}
          {#if migReport.existing}{tf('{n} were already in Vibarr.', { n: migReport.existing })}{/if}
        </span>
        {#if migReport.can_undo}
          <button type="button" class="v-btn-ghost mig-undo" onclick={runUndo} disabled={Boolean(migBusy)}><Undo2 size={14} /> {t('Undo')}</button>
        {/if}
      </div>
      {#if migReport.skip_reasons?.length}
        <div class="skip-notes">
          {#each migReport.skip_reasons as reason, i (i)}
            <span>• {reason}</span>
          {/each}
        </div>
      {/if}
    {/if}
  </div>
</div>

<style>
  .s-stack { display: flex; flex-direction: column; gap: 18px; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px; }
  .tile-grid-3 { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px; }
  .tile-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; width: 100%; }
  .tile-desc { margin: 0; font-size: 0.81rem; color: var(--muted); line-height: 1.45; }
  .drawer-foot { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 10px; margin-top: 18px; }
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
  .probe-banner > span { flex: 1; }
  .mig-undo { flex: none; }
  .mig-preview {
    margin-top: 16px; padding: 14px 16px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.45); border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .mig-summary { display: flex; gap: 8px; align-items: flex-start; margin: 0 0 8px; font-size: 0.9rem; color: var(--emerald-text); }
  .mig-summary :global(svg) { flex: none; margin-top: 2px; }
  .mig-facts { margin: 0; padding-left: 20px; display: flex; flex-direction: column; gap: 4px; font-size: 0.84rem; line-height: 1.45; }
  .mig-facts .warn { color: var(--amber, #fbbf24); }
  .muted { color: var(--muted); }
  .mig-block { margin-top: 14px; display: flex; flex-direction: column; gap: 10px; }
  .mig-block-title { margin: 0; display: flex; align-items: center; gap: 6px; font-size: 0.8rem; font-weight: 700; letter-spacing: 0.02em; color: var(--muted); }
  .mig-map code { font-size: 0.78rem; overflow-wrap: anywhere; }
  .mig-profiles { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 4px; font-size: 0.84rem; }
  .mig-profiles li { display: flex; flex-wrap: wrap; gap: 6px; align-items: baseline; }
  .mig-profiles .arrow { color: var(--muted); }
  .skip-notes {
    margin-top: 8px; padding: 9px 12px; border-radius: 9px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(148, 163, 184, 0.18);
    display: flex; flex-direction: column; gap: 3px; font-size: 0.78rem; color: var(--muted);
    overflow-wrap: anywhere;
  }
  @media (max-width: 960px) {
    .form-grid-2, .tile-grid-3 { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .tile-grid-3 { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
    .tile-desc { display: none; }
  }
  @media (max-width: 480px) {
    .drawer-foot > * { flex: 1 1 100%; }
  }
</style>
