<script>
  import { onMount } from 'svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';
  import {
    Folder, FolderOpen, Film, ChevronUp, ChevronRight, X, Check, Search, RefreshCw
  } from '@lucide/svelte';

  let {
    initialPath = '',
    title = 'Choose Library Folder',
    idPrefix = 'libfolder',
    onSelect,
    onClose,
  } = $props();

  let data = $state(null);
  let loading = $state(false);
  let loadError = $state('');
  let filter = $state('');
  let dialogEl = $state(null);
  let seq = 0;

  const filteredFolders = $derived.by(() => {
    const list = data?.folders ?? [];
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter((f) => f.name.toLowerCase().includes(q));
  });

  async function load(relPath) {
    const mySeq = ++seq;
    loading = true;
    loadError = '';
    try {
      const qs = relPath ? `?path=${encodeURIComponent(relPath)}` : '';
      const res = await fetch(`/api/v1/media/library-browse${qs}`);
      if (mySeq !== seq) return;
      if (res.ok) {
        const payload = await res.json();
        if (mySeq !== seq) return;
        data = payload;
        filter = '';
      } else {
        const d = await res.json().catch(() => ({}));
        if (mySeq !== seq) return;
        loadError = d.detail || d.error || `Could not open folder (HTTP ${res.status}).`;
      }
    } catch (err) {
      if (mySeq === seq) loadError = err?.message || 'Network error browsing library folders.';
    } finally {
      if (mySeq === seq) loading = false;
    }
  }

  function pick(relPath) {
    onSelect?.(relPath || '');
    onClose?.();
  }

  function onKey(e) {
    if (e.key === 'Escape') {
      e.stopPropagation();
      onClose?.();
    }
  }

  onMount(() => {
    load(initialPath || '');
    dialogEl?.focus();
  });
</script>

<svelte:window onkeydown={onKey} />

<div class="lf-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}>
  <div class="lf-dialog" role="dialog" aria-modal="true" aria-labelledby="{idPrefix}-title" tabindex="-1" bind:this={dialogEl}>
    <div class="lf-head">
      <div class="lf-head-l">
        <span class="lf-head-ic"><FolderOpen size={17} /></span>
        <div>
          <p class="v-kicker">{t('LIBRARY FOLDER BROWSER')}</p>
          <h3 id="{idPrefix}-title">{t(title)}</h3>
        </div>
      </div>
      <button type="button" class="lf-close" aria-label={t('Close')} onclick={() => onClose?.()}><X size={16} /></button>
    </div>

    <div class="lf-crumbs">
      <button
        type="button"
        class="lf-up"
        aria-label={t('Up one folder')}
        title={t('Up one folder')}
        disabled={!data?.path || loading}
        onclick={() => load(data?.parent || '')}
      >
        <ChevronUp size={15} />
      </button>
      <div class="lf-crumb-list">
        {#each (data?.breadcrumbs ?? [{ label: 'Library Root', path: '' }]) as bc, i (bc.path)}
          {#if i > 0}<ChevronRight size={12} class="lf-crumb-sep" />{/if}
          <button
            type="button"
            class="lf-crumb"
            class:last={i === (data?.breadcrumbs?.length ?? 1) - 1}
            onclick={() => load(bc.path)}
            data-no-i18n
          >
            {bc.path === '' ? t('Library Root') : bc.label}
          </button>
        {/each}
      </div>
      <button
        type="button"
        class="lf-up"
        aria-label={t('Refresh')}
        title={t('Refresh')}
        disabled={loading}
        onclick={() => load(data?.path ?? initialPath ?? '')}
      >
        <RefreshCw size={13} class={loading ? 'spin' : ''} />
      </button>
    </div>

    <div class="lf-meta">
      {#if data}
        <span class="lf-tag tnum">{data.folders?.length ?? 0} {t('folders')}</span>
        {#if (data.files?.length ?? 0) > 0}
          <span class="lf-tag ok tnum">{data.files.length} {t('video file(s) here')}</span>
        {/if}
      {/if}
      <div class="lf-filter">
        <Search size={13} class="lf-filter-ic" />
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

    <div class="lf-list" aria-busy={loading}>
      {#if loadError}
        <p class="lf-msg err" role="alert">{loadError}</p>
      {:else if loading && !data}
        <p class="lf-msg">{t('Loading folders…')}</p>
      {:else if filteredFolders.length === 0 && (data?.files?.length ?? 0) === 0}
        <p class="lf-msg">{filter.trim() ? t('No folders match your filter.') : t('No subfolders here.')}</p>
      {:else}
        {#each filteredFolders as dir (dir.path)}
          <div class="lf-row-wrap">
            <button type="button" class="lf-row" onclick={() => load(dir.path)} title={dir.path} data-no-i18n>
              <Folder size={15} class="lf-row-ic" />
              <span class="lf-row-name">{dir.name}</span>
              <ChevronRight size={13} class="lf-row-go" />
            </button>
            <button type="button" class="v-btn-ghost lf-pick-btn" onclick={() => pick(dir.path)}>
              {t('Select')}
            </button>
          </div>
        {/each}
        {#if filteredFolders.length === 0 && filter.trim()}
          <p class="lf-msg">{t('No folders match your filter.')}</p>
        {/if}
        {#if (data?.files?.length ?? 0) > 0}
          <div class="lf-preview-files">
            <span class="lf-preview-hdr">{t('Videos in this folder')} ({data.files.length})</span>
            {#each data.files.slice(0, 6) as f (f.rel_path)}
              <div class="lf-file-item">
                <Film size={13} class="lf-file-ic" />
                <span title={f.rel_path} data-no-i18n>{f.name}</span>
              </div>
            {/each}
            {#if data.files.length > 6}
              <span class="lf-more">+{data.files.length - 6} {t('more')}</span>
            {/if}
          </div>
        {/if}
      {/if}
    </div>

    <div class="lf-foot">
      <button type="button" class="v-btn-ghost lf-sm" onclick={() => pick('')}>
        {t('All Library')}
      </button>
      <div class="lf-foot-r">
        <code class="lf-sel" data-no-i18n title={data?.path || t('All Library')}>{data?.path || t('All Library')}</code>
        <button type="button" class="v-btn-ghost lf-sm" onclick={() => onClose?.()}>{t('Cancel')}</button>
        <button type="button" class="v-btn lf-sm" disabled={loading || !data} onclick={() => pick(data?.path || '')}>
          <Check size={14} /> {data?.path ? t('Select This Folder') : t('Use All Library')}
        </button>
      </div>
    </div>
  </div>
</div>

<style>
  .lf-backdrop {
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
  .lf-dialog {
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
  .lf-head {
    padding: 16px 18px 12px;
    border-bottom: 1px solid var(--stroke);
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
  }
  .lf-head-l { display: flex; gap: 11px; align-items: center; min-width: 0; }
  .lf-head-ic {
    width: 34px; height: 34px; border-radius: 10px; display: grid; place-items: center; flex-shrink: 0;
    color: var(--gold); background: rgba(251, 191, 36, 0.1); border: 1px solid var(--stroke-gold);
  }
  .lf-head h3 { margin: 2px 0 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .lf-close {
    width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.65);
    color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .lf-close:hover { color: #fff; border-color: rgba(129, 140, 248, 0.45); }

  .lf-crumbs {
    margin: 10px 18px 0; padding: 5px 6px; display: flex; align-items: center; gap: 6px;
    border-radius: 10px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .lf-crumb-list { flex: 1; min-width: 0; display: flex; align-items: center; gap: 2px; overflow-x: auto; scrollbar-width: thin; }
  .lf-crumb {
    flex-shrink: 0; padding: 3px 7px; border-radius: 6px; border: none; background: transparent;
    color: var(--muted); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.78rem; cursor: pointer;
  }
  .lf-crumb:hover { background: var(--surface); color: var(--text); }
  .lf-crumb.last { color: var(--gold-text); font-weight: 700; }
  :global(.lf-crumb-sep) { color: var(--dim); flex-shrink: 0; }
  .lf-up {
    width: 28px; height: 28px; flex-shrink: 0; display: grid; place-items: center; border-radius: 7px;
    border: 1px solid var(--stroke); background: var(--surface); color: var(--text-secondary); cursor: pointer;
  }
  .lf-up:disabled { opacity: 0.4; cursor: default; }
  .lf-up:not(:disabled):hover { border-color: var(--gold); color: var(--gold-text); }

  .lf-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 10px 18px; }
  .lf-tag {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 999px;
    font-size: 0.7rem; font-weight: 700; border: 1px solid var(--stroke); color: var(--muted);
  }
  .lf-tag.ok { color: var(--emerald-text); border-color: rgba(52, 211, 153, 0.35); }
  .lf-filter { margin-left: auto; position: relative; flex: 0 1 240px; min-width: 160px; }
  .lf-filter input { width: 100%; height: 32px; padding-left: 29px; font-size: 0.8rem; }
  :global(.lf-filter-ic) { position: absolute; left: 10px; top: 50%; transform: translateY(-50%); color: var(--dim); pointer-events: none; }

  .lf-list {
    flex: 1; min-height: 180px; max-height: 46vh; overflow-y: auto; margin: 0 18px;
    padding: 6px; display: flex; flex-direction: column; gap: 4px;
    border-radius: 10px; border: 1px solid var(--stroke); background: var(--canvas);
  }
  .lf-row-wrap { display: flex; align-items: center; gap: 6px; }
  .lf-row {
    display: flex; align-items: center; gap: 9px; flex: 1; min-width: 0; text-align: left; padding: 8px 10px;
    border-radius: 8px; border: 1px solid transparent; background: transparent; color: var(--text);
    font-size: 0.84rem; cursor: pointer;
  }
  .lf-row:hover, .lf-row:focus-visible { background: var(--surface); border-color: var(--stroke-gold); }
  :global(.lf-row-ic) { color: var(--gold); flex-shrink: 0; }
  .lf-row-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  :global(.lf-row-go) { color: var(--dim); flex-shrink: 0; }
  .lf-pick-btn { height: 30px; padding: 0 10px; font-size: 0.74rem; flex-shrink: 0; }

  .lf-preview-files {
    margin-top: 8px; padding: 8px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex; flex-direction: column; gap: 5px;
  }
  .lf-preview-hdr {
    font-size: 0.69rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8;
  }
  .lf-file-item {
    display: flex; align-items: center; gap: 7px; font-size: 0.77rem; color: #cbd5e1;
  }
  .lf-file-item span { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  :global(.lf-file-ic) { color: #818cf8; flex-shrink: 0; }
  .lf-more { font-size: 0.72rem; color: #94a3b8; }

  .lf-msg { margin: 0; padding: 14px 10px; font-size: 0.8rem; color: var(--muted); }
  .lf-msg.err { color: var(--coral); }

  .lf-foot {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 12px 18px 16px; margin-top: 10px; border-top: 1px solid var(--stroke);
  }
  .lf-foot-r { display: flex; align-items: center; gap: 8px; min-width: 0; flex: 1; justify-content: flex-end; flex-wrap: wrap; }
  .lf-sel {
    min-width: 0; max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    font-size: 0.76rem; color: var(--gold-text);
  }
  .lf-sm { height: 34px; padding: 0 12px; font-size: 0.8rem; display: inline-flex; align-items: center; gap: 5px; }
  @media (max-width: 640px) {
    .lf-backdrop { padding: 0; }
    .lf-dialog { width: 100vw; max-height: 100vh; height: 100%; border-radius: 0; }
    .lf-sel { max-width: 100%; flex-basis: 100%; }
  }
</style>
