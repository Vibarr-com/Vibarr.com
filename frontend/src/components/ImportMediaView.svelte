<script module>
  // Files already in the library count toward the server's cap, so always ask for its maximum.
  const MAX_SCAN_FILES = 20000;
  const ROWS_PER_PAGE = 200;

  export function scanRequest(options) {
    return { ...options, max_files: MAX_SCAN_FILES };
  }

  // A full path inside a library folder picks that folder; anything else is inside the chosen one.
  export function scanTarget(roots, rootId, raw) {
    const p = String(raw || '').trim();
    for (const r of roots) {
      const base = String(r.path || '').replace(/\/+$/, '');
      if (base && (p === base || p.startsWith(base + '/'))) {
        return { root_id: r.id, sub_path: p.slice(base.length).replace(/^\/+/, '') };
      }
    }
    return { root_id: rootId, sub_path: p.replace(/^\/+/, '') };
  }

  export function importRequest(rootId, items) {
    return { root_id: rootId, items };
  }

  export function newFilesFirst(rows) {
    return [...rows.filter((r) => !r.already_imported), ...rows.filter((r) => r.already_imported)];
  }
</script>

<script>
  import { portal } from '../lib/portal.js';
  import { onDestroy, onMount } from 'svelte';
  import {
    ArrowLeft, FileInput, FolderOpen, Search, CheckCircle2, AlertTriangle,
    Film, Tv, Sparkles, Download, Square, RefreshCw
  } from '@lucide/svelte';
  import FolderPicker from './FolderPicker.svelte';
  import { t, fmtNum } from '../lib/i18n.svelte.js';

  let { onBack, onOpenRoots, onRefresh, onNotice } = $props();

  let subPath = $state('');
  let includeCreators = $state(false);
  let scannedIncludeCreators = $state(false);
  let offline = $state(false);
  let scanning = $state(false);
  let scanBtn = $state(null);
  let mediaDir = $state('');
  let mainDir = $state('');
  let roots = $state([]);
  let rootId = $state('');
  let scannedRootId = $state('');
  // The main folder's path comes from settings, as it does on the server.
  let folders = $derived(roots.length
    ? roots.map((r) => (r.is_main && mainDir ? { ...r, path: mainDir } : r))
    : [{ id: '', path: mainDir }]);
  let folderDir = $derived(folders.find((r) => r.id === rootId)?.path || mainDir);

  onMount(async () => {
    try {
      const res = await fetch('/api/v1/settings');
      if (res.ok) {
        const st = await res.json();
        if (st.media_dir) mainDir = st.media_dir;
      }
    } catch {}
  });
  onMount(async () => {
    try {
      const res = await fetch('/api/v1/library/roots');
      if (!res.ok) return;
      const d = await res.json();
      const list = Array.isArray(d.roots) ? d.roots : [];
      rootId = list.find((r) => r.is_main)?.id || '';
      roots = list;
    } catch {}
  });
  onDestroy(() => {
    stopRequested = true;
  });

  function chooseFolder(id) {
    if (scanTarget(folders, id, subPath).root_id !== id) subPath = '';
    rootId = id;
  }

  let tmdbStatus = $state('');
  let stats = $state(null);
  let items = $state.raw([]);
  let shownRows = $state(ROWS_PER_PAGE);
  let selectedPaths = $state({});

  let importing = $state(false);
  let stopRequested = $state(false);
  let importDone = $state(0);
  let importTotal = $state(0);
  let importCurrent = $state('');
  let importPct = $derived(importTotal > 0 ? Math.round((importDone / importTotal) * 100) : 0);

  let selectedList = $derived(items.filter((it) => selectedPaths[it.rel_path] && !it.already_imported));
  let matchedCount = $derived(items.filter((it) => it.confidence >= 85 && !it.already_imported).length);
  let reviewCount = $derived(items.filter((it) => it.confidence >= 60 && it.confidence < 85 && !it.already_imported).length);
  let noMatchCount = $derived(items.filter((it) => it.confidence < 60 && !it.already_imported).length);

  async function runScan() {
    if (scanning || importing) return;
    scanning = true;
    try {
      const scanIncCreators = includeCreators;
      const scanOffline = offline;
      const target = scanTarget(folders, rootId, subPath);
      rootId = target.root_id;
      const res = await fetch('/api/v1/scanner/scan', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(scanRequest({
          ...target,
          include_creators: scanIncCreators,
          offline: scanOffline,
        })),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(t(data.detail || data.error || 'Could not scan media directory.'));
        return;
      }
      scannedIncludeCreators = scanIncCreators;
      scannedRootId = data.root_id || '';
      mediaDir = data.media_dir || '';
      tmdbStatus = data.tmdb_status || 'offline';
      stats = data.stats || null;
      items = newFilesFirst(data.items || []);
      shownRows = ROWS_PER_PAGE;
      const nextSel = {};
      for (const it of items) {
        if (!it.already_imported && (it.confidence >= 85 || scanOffline)) {
          nextSel[it.rel_path] = true;
        }
      }
      selectedPaths = nextSel;
    } catch {
      onNotice?.(t('Network error scanning media directory.'));
    } finally {
      scanning = false;
    }
  }

  function toggleAll(checked) {
    const next = {};
    if (checked) {
      for (const it of items) {
        if (!it.already_imported) next[it.rel_path] = true;
      }
    }
    selectedPaths = next;
  }

  function toPayload(it) {
    const m = it.match;
    return {
      rel_path: it.rel_path,
      kind: it.parsed.kind === 'episode' ? 'episode' : 'movie',
      tmdb_id: m?.tmdb_id || it.parsed.tmdb_id || 0,
      title: m?.title || it.parsed.title,
      year: m?.year || it.parsed.year || 0,
      overview: m?.overview || '',
      poster_url: m?.poster_url || '',
      season: it.parsed.season || 0,
      episode: it.parsed.episode || 0,
      episode_end: it.parsed.episode_end || 0,
      absolute: it.parsed.absolute || 0,
      slot_label: it.parsed.slot_label || 'Imported',
      profile: it.parsed.profile || 'any',
      include_creators: scannedIncludeCreators,
    };
  }

  async function importBatch(targetItems) {
    if (importing || !targetItems.length) return;
    importing = true;
    stopRequested = false;
    importDone = 0;
    importTotal = targetItems.length;
    const importRootId = scannedRootId;
    let totalImported = 0;
    let totalUpdated = 0;
    let totalSkipped = 0;
    let totalErrors = 0;
    let firstError = '';

    try {
      const chunkSize = 50;
      for (let i = 0; i < targetItems.length; i += chunkSize) {
        if (stopRequested) break;
        const chunk = targetItems.slice(i, i + chunkSize);
        importCurrent = chunk[0].rel_path;
        const res = await fetch('/api/v1/scanner/import', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(importRequest(importRootId, chunk.map(toPayload))),
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          totalErrors += chunk.length;
          if (!firstError) {
            firstError = data.detail || data.error || `HTTP ${res.status}`;
          }
          break;
        }
        totalImported += data.imported || 0;
        totalUpdated += data.updated || 0;
        const skippedRows = Array.isArray(data.skipped) ? data.skipped : [];
        const errorRows = Array.isArray(data.errors) ? data.errors : [];
        totalSkipped += skippedRows.length;
        totalErrors += errorRows.length;
        if (!firstError && errorRows.length > 0) {
          firstError = errorRows[0]?.error || '';
        }
        const failedSet = new Set(errorRows.map((e) => e.rel_path));
        const nonImportedSkipped = new Set(
          skippedRows
            .filter((s) => s.reason !== 'already imported' && s.reason !== 'episode already has a file')
            .map((s) => s.rel_path)
        );
        const importedSet = new Set(
          chunk
            .map((c) => c.rel_path)
            .filter((p) => !failedSet.has(p) && !nonImportedSkipped.has(p))
        );
        if (importedSet.size > 0) {
          items = items.map((row) => importedSet.has(row.rel_path) ? { ...row, already_imported: true } : row);
          const nextSel = { ...selectedPaths };
          for (const p of importedSet) delete nextSel[p];
          selectedPaths = nextSel;
        }
        importDone = Math.min(importTotal, i + chunk.length);
      }
      if (stopRequested) {
        onNotice?.(`${t('Import stopped')}: ${totalImported} ${t('imported')}, ${totalUpdated} ${t('slots filled')}, ${totalSkipped} ${t('skipped')}${totalErrors > 0 ? `, ${totalErrors} ${t('failed')}` : ''}.`);
      } else if (totalErrors > 0) {
        onNotice?.(`${t('Import finished with errors')}: ${totalImported} ${t('imported')}, ${totalUpdated} ${t('slots filled')}, ${totalSkipped} ${t('skipped')}, ${totalErrors} ${t('failed')}${firstError ? ` (${firstError})` : ''}.`);
      } else {
        onNotice?.(`${t('Import finished')}: ${totalImported} ${t('imported')}, ${totalUpdated} ${t('slots filled')}, ${totalSkipped} ${t('skipped')}.`);
      }
    } catch {
      if (totalImported > 0 || totalUpdated > 0 || totalSkipped > 0) {
        onNotice?.(`${t('Network error while importing media files')}: ${totalImported} ${t('imported')}, ${totalUpdated} ${t('slots filled')}, ${totalSkipped} ${t('skipped')}.`);
      } else {
        onNotice?.(t('Network error while importing media files.'));
      }
    } finally {
      importing = false;
      importCurrent = '';
      if (totalImported > 0 || totalUpdated > 0) {
        await onRefresh?.();
      }
    }
  }

  function confClass(c) {
    if (c >= 85) return 'c-green';
    if (c >= 60) return 'c-amber';
    return 'c-slate';
  }

  function fmtSize(b) {
    if (!b || b <= 0) return '—';
    const gb = b / (1024 * 1024 * 1024);
    if (gb >= 1) return `${fmtNum(gb, 2)} GB`;
    return `${Math.max(1, Math.round(b / (1024 * 1024)))} MB`;
  }
</script>

<div class="im-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> {t('Back')}</button>
      <span class="crumb-path"><FileInput size={14} class="c-ic" /> {t('Library')} <span class="c-sep">›</span> <strong>{t('Import Media')}</strong></span>
      {#if tmdbStatus}
        <span class="st-pill {tmdbStatus === 'ok' ? 'c-green' : 'c-amber'}">
          {tmdbStatus === 'ok' ? t('TMDB Matched') : tmdbStatus === 'partial' ? t('TMDB Partial') : t('Filename Only (Offline)')}
        </span>
      {/if}
    </div>
    <div class="crumb-r">
      <button type="button" class="v-btn-ghost sm-b" onclick={onOpenRoots}><FolderOpen size={14} /> {t('Root Folder')}</button>
      <button type="button" class="v-btn sm-b" bind:this={scanBtn} onclick={runScan} aria-disabled={scanning || importing}>
        <RefreshCw size={14} class={scanning ? 'spin' : ''} /> {scanning ? t('Scanning…') : t('Scan Folders')}
      </button>
    </div>
  </div>

  <section class="v-card opts-bar">
    {#if roots.length > 1}
      <div class="v-field opt-root">
        <label class="v-field-label" for="im-root">{t('Library folder')}</label>
        <select id="im-root" name="root_id" class="v-input" disabled={scanning || importing} bind:value={() => rootId, chooseFolder}>
          {#each roots as r (r.id)}
            <option value={r.id}>{r.label}{r.online === false ? ` · ${t('Offline')}` : ''}</option>
          {/each}
        </select>
      </div>
    {/if}
    <div class="opt-sub">
      <FolderPicker
        inputId="im-subpath"
        inputName="sub_path"
        label={t('Optional Sub-Folder (inside Media Library Root)')}
        hint={t('Browse or leave blank to scan your entire Media Library Root.')}
        placeholder={folderDir ? `${folderDir}/Movies (${t('or leave blank for full library')})` : t('e.g. Movies or TV/Sci-Fi (leave blank for full library)')}
        bind:value={subPath}
      />
    </div>
    <div class="opt-toggles">
      <label class="chk-pill">
        <input id="importmediaview-input-extra-1"  type="checkbox" name="include_creators" bind:checked={includeCreators} />
        <span>{t('Include')} <code>Creators/</code></span>
      </label>
      <label class="chk-pill">
        <input id="importmediaview-input-extra-2"  type="checkbox" name="offline_mode" bind:checked={offline} />
        <span>{t('Offline (filename only)')}</span>
      </label>
    </div>
  </section>

  {#if stats}
    <div class="stats-strip tnum">
      <div class="stat-box"><span>{t('Found')}</span><strong>{stats.candidates}</strong></div>
      <div class="stat-box ok"><span>{t('Matched')}</span><strong>{matchedCount}</strong></div>
      <div class="stat-box warn"><span>{t('Review')}</span><strong>{reviewCount}</strong></div>
      <div class="stat-box"><span>{t('No Match')}</span><strong>{noMatchCount}</strong></div>
      <div class="stat-box"><span>{t('In Library')}</span><strong>{stats.already_imported}</strong></div>
      <div class="stat-box"><span>{t('Skipped')}</span><strong>{stats.skipped_sample + stats.skipped_small + stats.skipped_symlink_escape + stats.skipped_creators}</strong></div>
    </div>
    {#if stats.truncated}
      <div class="warn-banner">
        <AlertTriangle size={15} />
        <span>{t('Scan cap reached — showing first')} {stats.candidates} {t('files. Enter a sub-folder above to scan specific directories.')}</span>
      </div>
    {/if}
    {#if tmdbStatus === 'partial'}
      <div class="warn-banner">
        <AlertTriangle size={15} />
        <span>{t('Not every title was looked up in this scan. Import the matched files, then scan again to match the rest.')}</span>
      </div>
    {/if}
  {/if}

  {#if !stats && !scanning}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><FileInput size={28} /></div>
      <h3>{t('Scan Your Existing Media Library')}</h3>
      <p>{t('Click')} <strong>{t('Scan Folders')}</strong> {t('to discover movies and TV episodes on disk, detect 4K/1080p quality slots automatically, match TMDB metadata, and import them without creating duplicates.')}</p>
      <button type="button" class="v-btn" onclick={() => { runScan(); scanBtn?.focus(); }}><Search size={15} /> {t('Scan Folders Now')}</button>
    </div>
  {:else if items.length === 0 && !scanning}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><CheckCircle2 size={28} /></div>
      <h3>{t('No Unimported Video Files Found')}</h3>
      <p>{t('Scanned')} <code>{mediaDir}</code> — {t('no playable video files matched your scan options.')}</p>
    </div>
  {:else if items.length > 0}
    <section class="v-card tbl-card">
      <div class="tbl-head">
        <div>
          <p class="v-kicker">{t('SCAN PREVIEW')}</p>
          <h3><code>{mediaDir}</code></h3>
        </div>
        <div class="tbl-acts">
          <button type="button" class="v-btn-ghost xs-b" disabled={importing} onclick={() => toggleAll(true)}>{t('Select All New')}</button>
          <button type="button" class="v-btn-ghost xs-b" disabled={importing} onclick={() => toggleAll(false)}>{t('Clear')}</button>
          <button type="button" class="v-btn sm-b" disabled={selectedList.length === 0 || importing} onclick={() => importBatch(selectedList)}>
            <Download size={14} /> {t('Import')} {selectedList.length} {t('Selected')}
          </button>
        </div>
      </div>

      <div class="tbl-scroll">
        <table class="im-tbl">
          <thead>
            <tr>
              <th style="width: 34px;"><span class="v-sr-only">{t('Select')}</span></th>
              <th>{t('File & Parsed Info')}</th>
              <th>{t('TMDB / Library Match')}</th>
              <th>{t('Confidence')}</th>
              <th style="width: 96px;">{t('Action')}</th>
            </tr>
          </thead>
          <tbody>
            {#each items.slice(0, shownRows) as it, i (it.rel_path)}
              <tr class:in-lib={it.already_imported}>
                <td>
                  <input id="importmediaview-sel-{i}" name="importmediaview_sel_{i}"
                    type="checkbox"
                    aria-label="{t('Select')} {it.rel_path}"
                    disabled={it.already_imported}
                    checked={!!selectedPaths[it.rel_path]}
                    onchange={(e) => {
                      const next = { ...selectedPaths };
                      if (e.currentTarget.checked) next[it.rel_path] = true;
                      else delete next[it.rel_path];
                      selectedPaths = next;
                    }}
                  />
                </td>
                <td>
                  <div class="file-cell">
                    <span class="kind-ic">{#if it.parsed.kind === 'episode'}<Tv size={14} />{:else}<Film size={14} />{/if}</span>
                    <div class="f-col">
                      <strong class="f-path">{it.rel_path}</strong>
                      <div class="f-sub tnum">
                        <span>{fmtSize(it.size_bytes)}</span>
                        <span>·</span>
                        <span class="q-chip">{it.parsed.slot_label}</span>
                        {#if it.parsed.kind === 'episode'}
                          <span class="ep-chip">S{String(it.parsed.season).padStart(2, '0')}E{String(it.parsed.episode).padStart(2, '0')}</span>
                        {:else if it.parsed.year > 0}
                          <span>{it.parsed.year}</span>
                        {/if}
                      </div>
                    </div>
                  </div>
                </td>
                <td>
                  <div class="match-cell">
                    {#if it.match?.poster_url}
                      <img class="mini-poster" loading="lazy" src={it.match.poster_url} alt={it.match.title} />
                    {/if}
                    <div>
                      <strong>{it.match?.title || it.parsed.title}</strong>
                      <span class="m-sub tnum">{it.match?.year || it.parsed.year || '—'}{#if it.match?.tmdb_id} · TMDB #{it.match.tmdb_id}{/if}</span>
                    </div>
                  </div>
                </td>
                <td>
                  {#if it.already_imported}
                    <span class="st-pill c-green">{t('In Library')}</span>
                  {:else if it.confidence > 0}
                    <span class="st-pill {confClass(it.confidence)} tnum"><Sparkles size={11} /> {it.confidence}%</span>
                  {:else}
                    <span class="st-pill c-slate">{t('Filename')}</span>
                  {/if}
                </td>
                <td>
                  {#if it.already_imported}
                    <span class="done-lbl">{t('Imported')}</span>
                  {:else}
                    <button type="button" class="v-btn-ghost xs-b" disabled={importing} onclick={() => importBatch([it])}>{t('Import')}</button>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if items.length > shownRows}
        <button type="button" class="v-btn-ghost xs-b more-rows" onclick={() => (shownRows += ROWS_PER_PAGE)}>{t('Load More')} ({fmtNum(items.length - shownRows)})</button>
      {/if}
    </section>
  {/if}
</div>

{#if importing}
  <div class="prog-backdrop" use:portal>
    <div class="v-card prog-modal" role="dialog" aria-modal="true" aria-label={t('Importing media library')}>
      <p class="v-kicker">{t('IMPORTING MEDIA LIBRARY')}</p>
      <h3 class="tnum">{importDone} / {importTotal} {t('Processed')}</h3>
      <div class="prog-bar" role="progressbar" aria-valuenow={importPct} aria-valuemin={0} aria-valuemax={100} aria-label={t('Import progress')}><div class="prog-fill" style="width: {importPct}%"></div></div>
      <p class="prog-path">{importCurrent}</p>
      <div class="prog-foot">
        <button type="button" class="v-btn-ghost xs-b" onclick={() => (stopRequested = true)}><Square size={12} /> {t('Stop')}</button>
      </div>
    </div>
  </div>
{/if}

<style>
  .im-wrap { display: flex; flex-direction: column; gap: 14px; }
  .crumb-r { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .xs-b { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  :global(.spin) { animation: imspin 1s linear infinite; }
  @keyframes imspin { to { transform: rotate(360deg); } }

  .opts-bar { display: flex; align-items: flex-end; justify-content: space-between; gap: 16px; flex-wrap: wrap; padding: 14px 16px; }
  .opt-root { min-width: 200px; }
  .opt-sub { flex: 1; min-width: 260px; }
  .opt-toggles { display: flex; gap: 10px; flex-wrap: wrap; }
  .chk-pill {
    display: inline-flex; align-items: center; gap: 7px; padding: 7px 12px; border-radius: 8px; cursor: pointer;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.18); font-size: 0.8rem; color: #cbd5e1;
  }

  .stats-strip { display: grid; grid-template-columns: repeat(auto-fit, minmax(115px, 1fr)); gap: 10px; }
  .stat-box {
    padding: 10px 12px; border-radius: 10px;
    background: rgba(17, 24, 39, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .stat-box span { display: block; font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8; }
  .stat-box strong { font-size: 1.2rem; color: #f8fafc; }
  .stat-box.ok strong { color: #6ee7b7; }
  .stat-box.warn strong { color: #fcd34d; }

  .warn-banner {
    display: flex; align-items: center; gap: 8px; padding: 10px 14px; border-radius: 9px;
    background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35); color: #fde68a; font-size: 0.82rem;
  }
  .empty-dashed {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 10px;
    padding: 48px 24px; border: 1px dashed rgba(99, 102, 241, 0.35); background: rgba(15, 23, 42, 0.45);
  }
  .empty-ic {
    width: 56px; height: 56px; border-radius: 14px; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.16); border: 1px solid rgba(129, 140, 248, 0.35); color: #a5b4fc;
  }
  .empty-dashed h3 { margin: 4px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .empty-dashed p { margin: 0; max-width: 500px; color: #94a3b8; font-size: 0.86rem; }

  .tbl-card { padding: 16px; }
  .tbl-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 12px; }
  .tbl-head h3 { margin: 2px 0 0; font-size: 0.92rem; }
  .tbl-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .tbl-scroll { overflow-x: auto; }
  .more-rows { display: flex; margin: 12px auto 0; }
  .im-tbl { width: 100%; border-collapse: collapse; font-size: 0.82rem; }
  .im-tbl th { text-align: left; padding: 8px 10px; color: #94a3b8; font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.05em; border-bottom: 1px solid rgba(148, 163, 184, 0.14); }
  .im-tbl td { padding: 10px; border-bottom: 1px solid rgba(148, 163, 184, 0.08); vertical-align: middle; }
  .im-tbl tr.in-lib { opacity: 0.55; }
  .file-cell { display: flex; align-items: flex-start; gap: 8px; }
  .kind-ic { color: #818cf8; margin-top: 2px; flex-shrink: 0; }
  .f-col { min-width: 0; }
  .f-path { display: block; color: #e2e8f0; word-break: break-word; font-size: 0.8rem; }
  .f-sub { display: flex; align-items: center; gap: 6px; margin-top: 3px; color: #94a3b8; font-size: 0.72rem; flex-wrap: wrap; }
  .q-chip { padding: 1px 6px; border-radius: 999px; background: rgba(99, 102, 241, 0.16); color: #a5b4fc; font-weight: 700; }
  .ep-chip { padding: 1px 6px; border-radius: 999px; background: rgba(245, 158, 11, 0.15); color: #fcd34d; font-weight: 700; }
  .match-cell { display: flex; align-items: center; gap: 10px; }
  .mini-poster { width: 30px; height: 44px; border-radius: 4px; object-fit: cover; flex-shrink: 0; }
  .match-cell strong { display: block; color: #f8fafc; font-size: 0.83rem; }
  .m-sub { font-size: 0.72rem; color: #94a3b8; }
  .done-lbl { font-size: 0.74rem; color: #6ee7b7; font-weight: 600; }

  .st-pill {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 999px;
    font-size: 0.69rem; font-weight: 700; letter-spacing: 0.04em;
  }
  .c-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .c-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .c-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.24); }

  .prog-backdrop {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
  }
  .prog-modal { width: min(440px, 92vw); padding: 20px; display: flex; flex-direction: column; gap: 10px; }
  .prog-modal h3 { margin: 0; font-size: 1.1rem; }
  .prog-bar { height: 8px; border-radius: 999px; background: rgba(30, 41, 59, 0.9); overflow: hidden; }
  .prog-fill { height: 100%; background: linear-gradient(90deg, #6366f1, #f59e0b); transition: width 0.2s; }
  .prog-path { margin: 0; font-size: 0.76rem; color: #94a3b8; word-break: break-all; }
  .prog-foot { display: flex; justify-content: flex-end; }
</style>
