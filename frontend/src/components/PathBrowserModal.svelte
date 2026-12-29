<script>
  import { onMount, tick } from 'svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';
  import { Folder, FolderOpen, FolderPlus, ChevronUp, ChevronRight, X, Check, Lock, HardDrive, Search, RefreshCw } from '@lucide/svelte';

  // Visual server-side folder browser. Mount it only while it should be visible:
  //   {#if browseOpen}<PathBrowserModal initialPath={value} onSelect={(p) => value = p} onClose={() => browseOpen = false} />{/if}
  let {
    initialPath = '',
    title = 'Choose a Server Folder',
    idPrefix = 'pathbrowser',
    onSelect,
    onClose,
  } = $props();

  let data = $state(null);
  let loading = $state(false);
  let loadError = $state('');
  let filter = $state('');
  let newOpen = $state(false);
  let newName = $state('');
  let creating = $state(false);
  let mkError = $state('');
  let dialogEl = $state(null);
  let newInputEl = $state(null);
  let crumbsEl = $state(null);
  let seq = 0;

  const filtered = $derived.by(() => {
    const list = data?.entries ?? [];
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter((e) => e.name.toLowerCase().includes(q));
  });

  function formatBytes(n) {
    if (typeof n !== 'number' || !isFinite(n) || n < 0) return '';
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    let v = n;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${units[i]}`;
  }

  async function load(path) {
    const mySeq = ++seq;
    loading = true;
    loadError = '';
    try {
      const res = await fetch(`/api/v1/system/fs/browse?path=${encodeURIComponent(path ?? '')}`);
      if (mySeq !== seq) return;
      if (res.ok) {
        const payload = await res.json();
        if (mySeq !== seq) return;
        data = payload;
        filter = '';
        newOpen = false;
        newName = '';
        mkError = '';
        await tick();
        if (crumbsEl) crumbsEl.scrollLeft = crumbsEl.scrollWidth;
      } else {
        const d = await res.json().catch(() => ({}));
        if (mySeq !== seq) return;
        loadError = d.detail || d.error || `Could not open folder (HTTP ${res.status}).`;
      }
    } catch (err) {
      if (mySeq === seq) loadError = err?.message || 'Network error browsing server folders.';
    } finally {
      if (mySeq === seq) loading = false;
    }
  }

  async function openNewFolder() {
    newOpen = true;
    newName = '';
    mkError = '';
    await tick();
    newInputEl?.focus();
  }

  async function createFolder(e) {
    e?.preventDefault?.();
    const name = newName.trim();
    if (!name || !data?.current_path || creating) return;
    if (/[\\/]/.test(name) || name === '.' || name === '..' || name.includes('..')) {
      mkError = t('Use a single folder name without slashes or "..".');
      return;
    }
    creating = true;
    mkError = '';
    try {
      const res = await fetch('/api/v1/system/fs/mkdir', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ parent: data.current_path, name }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok && d.path) {
        await load(d.path);
      } else {
        mkError = d.detail || d.error || `Could not create folder (HTTP ${res.status}).`;
      }
    } catch (err) {
      mkError = err?.message || 'Network error creating folder.';
    } finally {
      creating = false;
    }
  }

  function choose() {
    if (!data?.current_path) return;
    onSelect?.(data.current_path);
    onClose?.();
  }

  function onKey(e) {
    if (e.key === 'Escape') {
      e.stopPropagation();
      if (newOpen) newOpen = false;
      else onClose?.();
    }
  }

  onMount(() => {
    load(initialPath);
    dialogEl?.focus();
  });
</script>

<svelte:window onkeydown={onKey} />

<div class="pb-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}>
  <div class="pb-dialog" role="dialog" aria-modal="true" aria-labelledby="{idPrefix}-title" tabindex="-1" bind:this={dialogEl}>
    <div class="pb-head">
      <div class="pb-head-l">
        <span class="pb-head-ic"><FolderOpen size={17} /></span>
        <div>
          <p class="v-kicker">{t('SERVER FOLDER BROWSER')}</p>
          <h3 id="{idPrefix}-title">{t(title)}</h3>
        </div>
      </div>
      <button type="button" class="pb-close" aria-label={t('Close')} onclick={() => onClose?.()}><X size={16} /></button>
    </div>

    {#if data?.quick_roots?.length}
      <div class="pb-roots" data-no-i18n>
        <HardDrive size={13} class="pb-roots-ic" />
        {#each data.quick_roots as rt (rt.path)}
          <button type="button" class="pb-root-pill" class:active={data.current_path === rt.path} aria-pressed={data.current_path === rt.path} title={rt.path} onclick={() => load(rt.path)}>{t(rt.label)}</button>
        {/each}
      </div>
    {/if}

    <div class="pb-crumbs" data-no-i18n>
      <button type="button" class="pb-up" aria-label={t('Up one folder')} title={t('Up one folder')} disabled={!data?.parent_path || loading} onclick={() => load(data.parent_path)}>
        <ChevronUp size={15} />
      </button>
      <div class="pb-crumb-list" bind:this={crumbsEl}>
        {#each (data?.breadcrumbs ?? []) as bc, i (bc.path)}
          {#if i > 0}<ChevronRight size={12} class="pb-crumb-sep" />{/if}
          <button type="button" class="pb-crumb" class:last={i === (data?.breadcrumbs?.length ?? 0) - 1} onclick={() => load(bc.path)}>{bc.label}</button>
        {/each}
      </div>
      <button type="button" class="pb-up" aria-label={t('Refresh')} title={t('Refresh')} disabled={loading} onclick={() => load(data?.current_path ?? initialPath)}>
        <RefreshCw size={13} class={loading ? 'spin' : ''} />
      </button>
    </div>

    <div class="pb-meta">
      {#if data}
        <span class="pb-tag" class:ok={data.writable} class:warn={!data.writable}>
          {#if data.writable}<Check size={11} /> {t('Writable')}{:else}<Lock size={11} /> {t('Read-only')}{/if}
        </span>
        {#if typeof data.free_bytes === 'number'}
          <span class="pb-tag tnum">{formatBytes(data.free_bytes)} {t('free')}</span>
        {/if}
        <span class="pb-tag tnum">{data.entries?.length ?? 0} {t('folders')}</span>
      {/if}
      <div class="pb-filter">
        <Search size={13} class="pb-filter-ic" />
        <input
          id="{idPrefix}-filter"
          name="{idPrefix}_filter"
          class="v-input"
          type="search"
          autocomplete="off"
          placeholder={t('Filter folders…')}
          aria-label={t('Filter folders')}
          bind:value={filter}
        />
      </div>
    </div>

    <div class="pb-list" aria-busy={loading}>
      {#if loadError}
        <p class="pb-msg err" role="alert">{loadError}</p>
      {:else if loading && !data}
        <p class="pb-msg">{t('Loading folders…')}</p>
      {:else if data?.error}
        <p class="pb-msg err" role="alert">{t(data.error)}</p>
      {:else if filtered.length === 0}
        <p class="pb-msg">{filter.trim() ? t('No folders match your filter.') : t('No subfolders here.')}</p>
      {:else}
        {#each filtered as en (en.path)}
          <button type="button" class="pb-row" onclick={() => load(en.path)} title={en.path}>
            <Folder size={15} class="pb-row-ic" />
            <span class="pb-row-name" data-no-i18n>{en.name}</span>
            {#if !en.writable}
              <span class="pb-row-ro" title={t('Read-only')}><Lock size={11} /></span>
            {/if}
            <ChevronRight size={13} class="pb-row-go" />
          </button>
        {/each}
      {/if}
    </div>

    {#if newOpen}
      <form class="pb-new" onsubmit={createFolder}>
        <FolderPlus size={15} class="pb-new-ic" />
        <input
          id="{idPrefix}-new-folder"
          name="{idPrefix}_new_folder"
          class="v-input"
          type="text"
          autocomplete="off"
          maxlength="255"
          placeholder={t('New folder name')}
          aria-label={t('New folder name')}
          bind:value={newName}
          bind:this={newInputEl}
        />
        <button type="submit" class="v-btn pb-sm" disabled={creating || !newName.trim()}>{creating ? t('Creating…') : t('Create')}</button>
        <button type="button" class="v-btn-ghost pb-sm" onclick={() => (newOpen = false)}>{t('Cancel')}</button>
      </form>
      {#if mkError}<p class="pb-msg err pb-mk-err" role="alert">{mkError}</p>{/if}
    {/if}

    <div class="pb-foot">
      <button type="button" class="v-btn-ghost pb-sm" disabled={!data || !data.writable || newOpen} onclick={openNewFolder}>
        <FolderPlus size={14} /> {t('New Folder')}
      </button>
      <div class="pb-foot-r">
        <code class="pb-sel" data-no-i18n title={data?.current_path ?? ''}>{data?.current_path ?? '…'}</code>
        <button type="button" class="v-btn-ghost pb-sm" onclick={() => onClose?.()}>{t('Cancel')}</button>
        <button type="button" class="v-btn pb-sm" disabled={!data?.current_path || loading} onclick={choose}>
          <Check size={14} /> {t('Select This Folder')}
        </button>
      </div>
    </div>
  </div>
</div>

<style>
  .pb-backdrop {
    position: fixed;
    inset: 0;
    z-index: 200;
    background: rgba(6, 10, 19, 0.78);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 20px;
    animation: vFadeRise 0.16s ease;
  }
  .pb-dialog {
    width: min(680px, 96vw);
    max-height: 86vh;
    display: flex;
    flex-direction: column;
    border-radius: 16px;
    background: linear-gradient(180deg, rgba(18, 28, 48, 0.98) 0%, rgba(12, 19, 34, 0.99) 100%);
    border: 1px solid rgba(99, 102, 241, 0.34);
    box-shadow: 0 28px 70px rgba(0, 0, 0, 0.65);
    overflow: hidden;
    outline: none;
    animation: vFadeRise 0.18s ease;
  }
  .pb-head {
    padding: 16px 18px 12px;
    border-bottom: 1px solid var(--stroke);
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
  }
  .pb-head-l { display: flex; gap: 11px; align-items: center; min-width: 0; }
  .pb-head-ic {
    width: 34px; height: 34px; border-radius: 10px; display: grid; place-items: center; flex-shrink: 0;
    color: var(--gold); background: rgba(251, 191, 36, 0.1); border: 1px solid var(--stroke-gold);
  }
  .pb-head h3 { margin: 2px 0 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .pb-close {
    width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.65);
    color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .pb-close:hover { color: #fff; border-color: rgba(129, 140, 248, 0.45); }

  .pb-roots { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 10px 18px 0; }
  :global(.pb-roots-ic) { color: var(--dim); margin-right: 2px; }
  .pb-root-pill {
    padding: 4px 11px; border-radius: 999px; border: 1px solid var(--stroke-strong);
    background: var(--surface); color: var(--text-secondary); font-size: 0.74rem; font-weight: 600; cursor: pointer;
  }
  .pb-root-pill:hover, .pb-root-pill.active { border-color: var(--gold); color: var(--gold-text); }

  .pb-crumbs {
    margin: 10px 18px 0; padding: 5px 6px; display: flex; align-items: center; gap: 6px;
    border-radius: 10px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .pb-crumb-list { flex: 1; min-width: 0; display: flex; align-items: center; gap: 2px; overflow-x: auto; scrollbar-width: thin; }
  .pb-crumb {
    flex-shrink: 0; padding: 3px 7px; border-radius: 6px; border: none; background: transparent;
    color: var(--muted); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.78rem; cursor: pointer;
  }
  .pb-crumb:hover { background: var(--surface); color: var(--text); }
  .pb-crumb.last { color: var(--gold-text); font-weight: 700; }
  :global(.pb-crumb-sep) { color: var(--dim); flex-shrink: 0; }
  .pb-up {
    width: 28px; height: 28px; flex-shrink: 0; display: grid; place-items: center; border-radius: 7px;
    border: 1px solid var(--stroke); background: var(--surface); color: var(--text-secondary); cursor: pointer;
  }
  .pb-up:disabled { opacity: 0.4; cursor: default; }
  .pb-up:not(:disabled):hover { border-color: var(--gold); color: var(--gold-text); }

  .pb-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 10px 18px; }
  .pb-tag {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 999px;
    font-size: 0.7rem; font-weight: 700; border: 1px solid var(--stroke); color: var(--muted);
  }
  .pb-tag.ok { color: var(--emerald-text); border-color: rgba(52, 211, 153, 0.35); }
  .pb-tag.warn { color: var(--gold-text); border-color: var(--stroke-gold); }
  .pb-filter { margin-left: auto; position: relative; flex: 0 1 220px; min-width: 150px; }
  .pb-filter input { width: 100%; height: 32px; padding-left: 29px; font-size: 0.8rem; }
  :global(.pb-filter-ic) { position: absolute; left: 10px; top: 50%; transform: translateY(-50%); color: var(--dim); pointer-events: none; }

  .pb-list {
    flex: 1; min-height: 160px; max-height: 44vh; overflow-y: auto; margin: 0 18px;
    padding: 4px; display: flex; flex-direction: column; gap: 2px;
    border-radius: 10px; border: 1px solid var(--stroke); background: var(--canvas);
  }
  .pb-row {
    display: flex; align-items: center; gap: 9px; width: 100%; text-align: left; padding: 7px 10px;
    border-radius: 8px; border: 1px solid transparent; background: transparent; color: var(--text);
    font-size: 0.84rem; cursor: pointer;
  }
  .pb-row:hover, .pb-row:focus-visible { background: var(--surface); border-color: var(--stroke-gold); }
  :global(.pb-row-ic) { color: var(--gold); flex-shrink: 0; }
  .pb-row-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .pb-row-ro { color: var(--dim); display: inline-flex; }
  :global(.pb-row-go) { color: var(--dim); flex-shrink: 0; }
  .pb-msg { margin: 0; padding: 14px 10px; font-size: 0.8rem; color: var(--muted); }
  .pb-msg.err { color: var(--coral); }
  .pb-mk-err { padding: 6px 18px 0; }

  .pb-new { display: flex; align-items: center; gap: 8px; padding: 10px 18px 0; }
  .pb-new input { flex: 1; min-width: 0; height: 34px; font-size: 0.82rem; }
  :global(.pb-new-ic) { color: var(--gold); flex-shrink: 0; }

  .pb-foot {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 12px 18px 16px; margin-top: 10px; border-top: 1px solid var(--stroke);
  }
  .pb-foot-r { display: flex; align-items: center; gap: 8px; min-width: 0; flex: 1; justify-content: flex-end; flex-wrap: wrap; }
  .pb-sel {
    min-width: 0; max-width: 260px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    font-size: 0.76rem; color: var(--gold-text);
  }
  .pb-sm { height: 34px; padding: 0 12px; font-size: 0.8rem; display: inline-flex; align-items: center; gap: 5px; }
  @media (max-width: 640px) {
    .pb-backdrop { padding: 0; }
    .pb-dialog { width: 100vw; max-height: 100vh; height: 100%; border-radius: 0; }
    .pb-foot-r { display: contents; }
    .pb-sel { order: -1; max-width: 100%; flex-basis: 100%; white-space: normal; overflow-wrap: anywhere; }
    .pb-foot-r .v-btn-ghost { margin-left: auto; }
    .pb-foot-r .v-btn { flex-basis: 100%; justify-content: center; height: 42px; }
  }
</style>
