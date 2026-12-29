<script>
  import { onMount } from 'svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import {
    RefreshCw, Trash2, EyeOff, RotateCcw, HardDrive, Copy, Link2, Layers, AlertTriangle, Check, Search, X
  } from '@lucide/svelte';

  let { isOwner = true, onNotice } = $props();

  let report = $state(null);
  let loading = $state(false);
  let loadError = $state('');
  let filterTab = $state('wasted'); // 'wasted' | 'orphans' | 'hardlinks' | 'multislot' | 'ignored'
  let searchQuery = $state('');
  let busyFileKey = $state('');
  let busyIgnoreKey = $state('');
  let confirmTrashKey = $state('');
  let scanSeq = 0;

  function formatBytes(bytes) {
    const n = Number(bytes) || 0;
    if (n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let idx = 0;
    let val = n;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx += 1;
    }
    return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
  }

  function fileActionKey(file) {
    return `${file?.root_id || ''}::${file?.rel_path || ''}`;
  }

  async function runAudit() {
    if (!isOwner) return;
    const seq = ++scanSeq;
    loading = true;
    loadError = '';
    confirmTrashKey = '';
    try {
      const res = await fetch('/api/v1/cleanup/duplicates');
      if (seq !== scanSeq) return;
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        loadError = body.detail || t('Unable to scan library folders for duplicates.');
        return;
      }
      const data = await res.json();
      if (seq === scanSeq) {
        report = data;
      }
    } catch {
      if (seq === scanSeq) {
        loadError = t('Network error scanning library folders.');
      }
    } finally {
      if (seq === scanSeq) loading = false;
    }
  }

  onMount(() => {
    if (isOwner) runAudit();
  });

  async function trashFile(file) {
    const fkey = fileActionKey(file);
    if (!file?.rel_path || busyFileKey) return;
    busyFileKey = fkey;
    try {
      const res = await fetch('/api/v1/cleanup/duplicates/trash', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          root_id: file.root_id || '',
          rel_path: file.rel_path,
          detach_redundant: Boolean(file.referenced && !file.suggested_keep),
        }),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        onNotice?.(body.detail || t('Could not move file to the recycle bin.'));
        return;
      }
      confirmTrashKey = '';
      onNotice?.(t('Moved duplicate file to the recycle bin.'));
      await runAudit();
    } catch {
      onNotice?.(t('Network error moving file to the recycle bin.'));
    } finally {
      busyFileKey = '';
    }
  }

  async function ignoreGroup(group) {
    if (!group?.pair_key || busyIgnoreKey) return;
    busyIgnoreKey = group.pair_key;
    try {
      const res = await fetch('/api/v1/cleanup/duplicates/ignore', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          pair_key: group.pair_key,
          note: group.title_name || '',
        }),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        onNotice?.(body.detail || t('Could not save ignore rule.'));
        return;
      }
      onNotice?.(t('Duplicate group hidden from future scans.'));
      await runAudit();
    } catch {
      onNotice?.(t('Network error saving ignore rule.'));
    } finally {
      busyIgnoreKey = '';
    }
  }

  async function removeIgnore(entry) {
    const id = entry?.id || entry?.pair_key;
    if (!id || busyIgnoreKey) return;
    busyIgnoreKey = id;
    try {
      const res = await fetch(`/api/v1/cleanup/duplicates/ignore/${encodeURIComponent(id)}`, {
        method: 'DELETE',
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        onNotice?.(body.detail || t('Could not restore ignored group.'));
        return;
      }
      onNotice?.(t('Removed duplicate ignore rule.'));
      await runAudit();
    } catch {
      onNotice?.(t('Network error removing ignore rule.'));
    } finally {
      busyIgnoreKey = '';
    }
  }

  const allGroups = $derived(Array.isArray(report?.groups) ? report.groups : []);
  const ignores = $derived(Array.isArray(report?.ignores) ? report.ignores : []);

  const wastedGroups = $derived(
    allGroups.filter((g) => !g.intentional_multi_slot && g.category !== 'hardlink' && g.wasted_bytes > 0)
  );
  const orphanGroups = $derived(allGroups.filter((g) => g.category === 'orphan'));
  const hardlinkGroups = $derived(allGroups.filter((g) => g.is_hardlink || g.category === 'hardlink'));
  const multiSlotGroups = $derived(allGroups.filter((g) => g.intentional_multi_slot));

  const visibleGroups = $derived.by(() => {
    let base = wastedGroups;
    if (filterTab === 'orphans') base = orphanGroups;
    else if (filterTab === 'hardlinks') base = hardlinkGroups;
    else if (filterTab === 'multislot') base = multiSlotGroups;

    const q = searchQuery.trim().toLowerCase();
    if (!q) return base;
    return base.filter((g) => {
      if (String(g.title_name || '').toLowerCase().includes(q)) return true;
      if (String(g.episode_label || '').toLowerCase().includes(q)) return true;
      return (g.files || []).some((f) => String(f.rel_path || '').toLowerCase().includes(q));
    });
  });

  // A hardlinked file shares its data with another name, so removing it frees nothing.
  function canTrashFile(grp, file) {
    if (!file || file.suggested_keep || file.is_hardlink) return false;
    if (grp?.intentional_multi_slot) return false;
    return !file.referenced || (grp?.files?.length || 0) > 1;
  }

  function categoryLabel(cat) {
    if (cat === 'orphan') return t('Unreferenced Orphan');
    if (cat === 'hardlink') return t('Hardlink (0 Wasted)');
    if (cat === 'intentional_multi_slot') return t('Intentional Multi-Slot');
    return t('Duplicate Copy');
  }
</script>

<div class="v-card dup-panel">
  <div class="dup-head">
    <div>
      <h3 class="sec-title">{t('Duplicate & Wasted-Space Auditor')}</h3>
      <p class="sec-sub">
        {t('Finds redundant copies and unreferenced video files across all library folders without penalizing hardlinks or intentional multi-version slots.')}
      </p>
    </div>
    <button type="button" class="v-btn-ghost" disabled={loading || !isOwner} onclick={runAudit}>
      <RefreshCw size={14} /> {loading ? t('Scanning…') : t('Rescan Folders')}
    </button>
  </div>

  {#if report}
    <div class="dup-stats tnum">
      <div class="stat-box accent">
        <span class="stat-lbl">{t('Reclaimable Space')}</span>
        <strong>{formatBytes(report.wasted_bytes)}</strong>
      </div>
      <div class="stat-box">
        <span class="stat-lbl">{t('Duplicate Groups')}</span>
        <strong>{report.duplicate_group_count || 0}</strong>
      </div>
      <div class="stat-box">
        <span class="stat-lbl">{t('Orphan Videos')}</span>
        <strong>{report.orphan_count || 0}</strong>
      </div>
      <div class="stat-box">
        <span class="stat-lbl">{t('Hardlinks (0 B Wasted)')}</span>
        <strong>{report.hardlink_group_count || 0}</strong>
      </div>
      <div class="stat-box">
        <span class="stat-lbl">{t('Multi-Slot Editions')}</span>
        <strong>{report.multi_slot_count || 0}</strong>
      </div>
    </div>

    {#if report.truncated}
      <p class="guard-note" role="status">
        <AlertTriangle size={13} />
        {t('This library is too large to scan completely, so some unreferenced files may be missing from this list.')}
      </p>
    {/if}

    {#if report.skipped_recent > 0}
      <p class="guard-note">
        <HardDrive size={13} />
        {tf('Skipped {n} recently modified file(s) protected by the 24-hour import guard.', { n: report.skipped_recent })}
      </p>
    {/if}
  {/if}

  <div class="dup-toolbar">
    <div class="dup-tabs" role="group" aria-label={t('Filter duplicate results')}>
      <button
        type="button"
        class="dup-tab"
        class:active={filterTab === 'wasted'}
        aria-pressed={filterTab === 'wasted'}
        onclick={() => (filterTab = 'wasted')}
      >
        <Copy size={13} /> {t('Reclaimable')} <span class="tnum">({wastedGroups.length})</span>
      </button>
      <button
        type="button"
        class="dup-tab"
        class:active={filterTab === 'orphans'}
        aria-pressed={filterTab === 'orphans'}
        onclick={() => (filterTab = 'orphans')}
      >
        <AlertTriangle size={13} /> {t('Orphans')} <span class="tnum">({orphanGroups.length})</span>
      </button>
      <button
        type="button"
        class="dup-tab"
        class:active={filterTab === 'hardlinks'}
        aria-pressed={filterTab === 'hardlinks'}
        onclick={() => (filterTab = 'hardlinks')}
      >
        <Link2 size={13} /> {t('Hardlinks')} <span class="tnum">({hardlinkGroups.length})</span>
      </button>
      <button
        type="button"
        class="dup-tab"
        class:active={filterTab === 'multislot'}
        aria-pressed={filterTab === 'multislot'}
        onclick={() => (filterTab = 'multislot')}
      >
        <Layers size={13} /> {t('Multi-Slot')} <span class="tnum">({multiSlotGroups.length})</span>
      </button>
      <button
        type="button"
        class="dup-tab"
        class:active={filterTab === 'ignored'}
        aria-pressed={filterTab === 'ignored'}
        onclick={() => (filterTab = 'ignored')}
      >
        <EyeOff size={13} /> {t('Ignored')} <span class="tnum">({ignores.length})</span>
      </button>
    </div>

    {#if filterTab !== 'ignored'}
      <div class="dup-search">
        <Search size={14} class="dup-s-ic" />
        <input
          id="duplicate-auditor-search"
          name="duplicate_auditor_search"
          type="search"
          class="dup-s-in"
          placeholder={t('Filter titles or paths…')}
          aria-label={t('Filter duplicate files')}
          bind:value={searchQuery}
        />
        {#if searchQuery}
          <button type="button" class="dup-s-clr" aria-label={t('Clear search')} onclick={() => (searchQuery = '')}>
            <X size={13} />
          </button>
        {/if}
      </div>
    {/if}
  </div>

  {#if loadError}
    <div class="dup-err" role="alert">
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost xs-act" onclick={runAudit}>
        <RefreshCw size={13} /> {t('Retry')}
      </button>
    </div>
  {:else if loading && !report}
    <p class="dup-empty" role="status">{t('Scanning library folders for duplicates and unreferenced files…')}</p>
  {:else if filterTab === 'ignored'}
    {#if ignores.length === 0}
      <p class="dup-empty">{t('No ignored duplicate rules saved.')}</p>
    {:else}
      <ul class="ig-list">
        {#each ignores as ig (ig.id || ig.pair_key)}
          <li>
            <div class="ig-meta">
              <strong>{ig.note || ig.pair_key}</strong>
              <code>{ig.pair_key}</code>
            </div>
            <button
              type="button"
              class="v-btn-ghost xs-act"
              disabled={busyIgnoreKey === (ig.id || ig.pair_key)}
              onclick={() => removeIgnore(ig)}
            >
              <RotateCcw size={12} /> {t('Unignore')}
            </button>
          </li>
        {/each}
      </ul>
    {/if}
  {:else if visibleGroups.length === 0}
    <p class="dup-empty">
      {searchQuery.trim()
        ? t('No files match your filter.')
        : filterTab === 'wasted'
          ? t('No wasted space or duplicate video files detected across your library folders.')
          : t('No items in this category.')}
    </p>
  {:else}
    <div class="grp-list">
      {#each visibleGroups as grp (grp.pair_key)}
        <div class="grp-card" class:is-multi={grp.intentional_multi_slot}>
          <div class="grp-top">
            <div class="grp-title">
              <strong>{grp.title_name}</strong>
              {#if grp.episode_label}
                <span class="v-pill tnum">{grp.episode_label}</span>
              {/if}
              <span
                class="v-pill"
                class:emerald={grp.intentional_multi_slot || grp.category === 'hardlink'}
                class:gold={grp.category === 'orphan'}
                class:coral={grp.category === 'duplicate'}
              >
                {categoryLabel(grp.category)}
              </span>
            </div>
            <div class="grp-acts tnum">
              {#if grp.wasted_bytes > 0}
                <span class="wasted-pill">{tf('{size} reclaimable', { size: formatBytes(grp.wasted_bytes) })}</span>
              {:else}
                <span class="zero-pill">{t('0 B wasted')}</span>
              {/if}
              {#if !grp.intentional_multi_slot}
                <button
                  type="button"
                  class="v-btn-ghost xs-act"
                  disabled={busyIgnoreKey === grp.pair_key}
                  onclick={() => ignoreGroup(grp)}
                >
                  <EyeOff size={12} /> {t('Ignore')}
                </button>
              {/if}
            </div>
          </div>

          <ul class="file-list">
            {#each grp.files as file (fileActionKey(file))}
              {@const fkey = fileActionKey(file)}
              {@const canTrash = canTrashFile(grp, file)}
              <li class:is-keep={file.suggested_keep}>
                <div class="file-info">
                  <div class="file-badges">
                    <span class="root-tag">{file.root_label || t('Main library')}</span>
                    {#if file.slot_label}
                      <span class="v-pill">{file.slot_label}</span>
                    {/if}
                    {#if file.quality}
                      <span class="v-pill tnum">{file.quality}</span>
                    {/if}
                    {#if file.is_hardlink}
                      <span class="v-pill emerald"><Link2 size={11} /> {t('Hardlink')}</span>
                    {/if}
                    {#if file.suggested_keep}
                      <span class="v-pill emerald"><Check size={11} /> {t('Suggested Keep')}</span>
                    {:else if !file.referenced}
                      <span class="v-pill gold">{t('Unreferenced')}</span>
                    {/if}
                  </div>
                  <code class="file-path">{file.rel_path}</code>
                </div>

                <div class="file-right tnum">
                  <div class="size-col">
                    <strong>{formatBytes(file.size_bytes)}</strong>
                    {#if !file.suggested_keep}
                      <span class="reclaim-sub">
                        {file.is_hardlink ? t('Frees 0 B') : tf('Frees {size}', { size: formatBytes(file.reclaimable_bytes) })}
                      </span>
                    {/if}
                  </div>

                  {#if canTrash}
                    {#if confirmTrashKey === fkey}
                      <button
                        type="button"
                        class="v-btn xs-act danger-btn"
                        disabled={busyFileKey === fkey}
                        onclick={() => trashFile(file)}
                      >
                        <Trash2 size={12} /> {busyFileKey === fkey ? t('Moving…') : t('Confirm Trash')}
                      </button>
                      <button
                        type="button"
                        class="v-btn-ghost xs-act"
                        onclick={() => (confirmTrashKey = '')}
                      >
                        {t('Cancel')}
                      </button>
                    {:else}
                      <button
                        type="button"
                        class="v-btn-ghost xs-act"
                        disabled={Boolean(busyFileKey)}
                        onclick={() => (confirmTrashKey = fkey)}
                      >
                        <Trash2 size={12} /> {t('Move to Trash')}
                      </button>
                    {/if}
                  {/if}
                </div>
              </li>
            {/each}
          </ul>
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .dup-panel { display: flex; flex-direction: column; gap: 14px; }
  .dup-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .sec-title { margin: 0; font-size: 1.04rem; font-weight: 700; color: #f8fafc; }
  .sec-sub { margin: 4px 0 0; font-size: 0.83rem; color: var(--muted); line-height: 1.45; max-width: 720px; }

  .dup-stats {
    display: grid; grid-template-columns: repeat(auto-fit, minmax(145px, 1fr)); gap: 10px;
  }
  .stat-box {
    padding: 10px 13px; border-radius: 10px;
    background: var(--canvas); border: 1px solid var(--stroke);
    display: flex; flex-direction: column; gap: 4px;
  }
  .stat-box.accent {
    border-color: rgba(99, 102, 241, 0.4);
    background: rgba(99, 102, 241, 0.09);
  }
  .stat-lbl { font-size: 0.73rem; color: #94a3b8; font-weight: 600; }
  .stat-box strong { font-size: 1.05rem; color: #f8fafc; }

  .guard-note {
    margin: 0; display: flex; align-items: center; gap: 6px;
    font-size: 0.77rem; color: #94a3b8;
  }

  .dup-toolbar {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
  }
  .dup-tabs { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .dup-tab {
    height: 31px; padding: 0 11px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.75); color: #cbd5e1;
    font-size: 0.77rem; font-weight: 700; cursor: pointer;
    display: inline-flex; align-items: center; gap: 6px;
  }
  .dup-tab:hover { border-color: rgba(129, 140, 248, 0.48); color: #fff; }
  .dup-tab.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }

  .dup-search { position: relative; width: 220px; }
  :global(.dup-s-ic) {
    position: absolute; left: 9px; top: 50%; transform: translateY(-50%);
    color: #64748b; pointer-events: none;
  }
  .dup-s-in {
    width: 100%; height: 31px; padding: 0 26px 0 29px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.85); color: #f8fafc; font-size: 0.78rem;
  }
  .dup-s-in:focus { outline: none; border-color: #6366f1; }
  .dup-s-clr {
    position: absolute; right: 4px; top: 50%; transform: translateY(-50%);
    width: 22px; height: 22px; border: none; background: transparent;
    color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }

  .dup-err {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 13px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.82rem;
  }
  .dup-empty { margin: 4px 0; font-size: 0.84rem; color: #94a3b8; }
  .xs-act {
    height: 28px; padding: 0 10px; font-size: 0.75rem;
    display: inline-flex; align-items: center; gap: 5px; white-space: nowrap;
  }
  .danger-btn { background: #e11d48; border-color: #fb7185; color: #fff; }

  .grp-list { display: flex; flex-direction: column; gap: 11px; }
  .grp-card {
    border-radius: 11px; padding: 12px 14px;
    background: var(--canvas); border: 1px solid var(--stroke);
    display: flex; flex-direction: column; gap: 10px;
  }
  .grp-card.is-multi { border-color: rgba(16, 185, 129, 0.28); }
  .grp-top { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .grp-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; color: #f8fafc; font-size: 0.9rem; }
  .grp-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .wasted-pill {
    font-size: 0.75rem; font-weight: 700; color: #fda4af;
    padding: 3px 8px; border-radius: 999px;
    background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.3);
  }
  .zero-pill {
    font-size: 0.75rem; font-weight: 600; color: #6ee7b7;
    padding: 3px 8px; border-radius: 999px;
    background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(16, 185, 129, 0.28);
  }

  .file-list, .ig-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 7px; }
  .file-list li, .ig-list li {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 8px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .file-list li.is-keep { border-color: rgba(16, 185, 129, 0.34); }
  .file-info, .ig-meta { display: flex; flex-direction: column; gap: 5px; min-width: 0; flex: 1; }
  .file-badges { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .root-tag {
    font-size: 0.68rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;
    padding: 2px 6px; border-radius: 5px;
    background: rgba(99, 102, 241, 0.18); color: #c7d2fe;
  }
  .file-path, .ig-meta code {
    font-size: 0.75rem; color: #cbd5e1;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .file-right { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }
  .size-col { display: flex; flex-direction: column; align-items: flex-end; font-size: 0.78rem; color: #f8fafc; }
  .reclaim-sub { font-size: 0.7rem; color: #94a3b8; }

  @media (max-width: 640px) {
    .dup-tab, .xs-act { min-height: 40px; }
    .dup-search { width: 100%; }
    .dup-s-in { height: 40px; }
    .dup-s-clr { width: 40px; height: 40px; right: 0; }
    .file-right { flex-shrink: 1; flex-wrap: wrap; }
    .xs-act { white-space: normal; }
  }
</style>
