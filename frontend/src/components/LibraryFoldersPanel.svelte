<script>
  import { HardDrive, Plus, Trash2, RefreshCw, Star, AlertTriangle } from '@lucide/svelte';
  import { t, fmtNum } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import FolderPicker from './FolderPicker.svelte';

  let { reloadKey = 0, onNotice } = $props();

  let roots = $state([]);
  let maxRoots = $state(16);
  let defaultMovie = $state('');
  let defaultTV = $state('');
  let loading = $state(true);
  let loadError = $state('');
  let busy = $state(false);

  let newPath = $state('');
  let newLabel = $state('');
  let newKind = $state('any');
  let pathCheck = $state(null);
  let checkSeq = 0;
  let removeNote = $state(null);

  const kindName = (k) => (k === 'movie' ? t('Movies only') : k === 'tv' ? t('TV only') : k === 'photos' ? t('Photos & GIFs') : t('Movies & TV'));
  const accepts = (r, kind) => r.media_kind === 'any' || r.media_kind === kind;
  const movieRoots = $derived(roots.filter((r) => accepts(r, 'movie')));
  const tvRoots = $derived(roots.filter((r) => accepts(r, 'tv')));
  const atLimit = $derived(roots.length >= maxRoots);

  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v >= 1024 ** 4) return `${fmtNum((v / 1024 ** 4), 1)} TB`;
    return `${fmtNum((v / 1024 ** 3), 1)} GB`;
  }
  function usedPct(r) {
    if (!r.total_bytes) return 0;
    return Math.max(0, Math.min(100, Math.round(((r.total_bytes - r.free_bytes) / r.total_bytes) * 100)));
  }
  function tone(r) {
    if (r.not_created) return 'warn';
    if (!r.online) return 'err';
    const p = usedPct(r);
    return p >= 95 ? 'err' : p >= 85 ? 'warn' : 'ok';
  }

  function applyList(d) {
    roots = Array.isArray(d?.roots) ? d.roots : [];
    maxRoots = d?.max_roots || 16;
    defaultMovie = d?.default_movie_id || '';
    defaultTV = d?.default_tv_id || '';
  }

  let loadSeq = 0;

  async function load() {
    const seq = ++loadSeq;
    loadError = '';
    removeNote = null;
    try {
      const res = await fetch('/api/v1/library/roots');
      if (seq !== loadSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== loadSeq) return;
        loadError = d.detail || `HTTP ${res.status}`;
        return;
      }
      const data = await res.json();
      if (seq !== loadSeq) return;
      applyList(data);
    } catch {
      if (seq === loadSeq) loadError = t('Network error loading library folders.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  $effect(() => {
    void reloadKey;
    load();
  });

  $effect(() => {
    const p = newPath.trim();
    const seq = ++checkSeq;
    pathCheck = null;
    if (!p) return;
    const timer = setTimeout(async () => {
      try {
        const res = await fetch('/api/v1/library/roots/validate', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ path: p }),
        });
        const d = await res.json().catch(() => ({}));
        if (seq === checkSeq) pathCheck = res.ok ? d : { ok: false, message: d.detail || `HTTP ${res.status}` };
      } catch {
        if (seq === checkSeq) pathCheck = { ok: false, message: t('Network error checking this folder.') };
      }
    }, 400);
    return () => clearTimeout(timer);
  });

  async function setDefault(kind, id, el = null) {
    const prev = kind === 'movie' ? defaultMovie : defaultTV;
    if (!id || busy) {
      if (el) el.value = prev;
      return;
    }
    busy = true;
    try {
      const res = await fetch('/api/v1/library/roots/default', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ media_kind: kind, root_id: id }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        applyList(d);
        onNotice?.(kind === 'movie' ? t('Default folder for new movies updated.') : t('Default folder for new TV series updated.'));
      } else {
        if (el) el.value = prev;
        onNotice?.(d.detail || t('Could not change the default folder.'));
        await load();
      }
    } catch {
      if (el) el.value = prev;
      onNotice?.(t('Network error changing the default folder.'));
    } finally {
      busy = false;
    }
  }

  async function addRoot(e) {
    e.preventDefault();
    if (!newPath.trim() || busy || atLimit) return;
    busy = true;
    try {
      const res = await fetch('/api/v1/library/roots', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: newPath.trim(), label: newLabel.trim(), media_kind: newKind }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        ++checkSeq;
        newPath = '';
        newLabel = '';
        newKind = 'any';
        pathCheck = null;
        onNotice?.(t('Library folder added.'));
        await load();
      } else {
        onNotice?.(d.detail || t('Could not add the library folder.'));
      }
    } catch {
      onNotice?.(t('Network error adding the library folder.'));
    } finally {
      busy = false;
    }
  }

  async function removeRoot(r) {
    if (busy || r.is_main) return;
    const ok = await confirmAction({
      title: t('Remove Library Folder'),
      message: `${t('Remove this library folder from Vibarr? Files on disk are not touched.')}\n\n${r.label} (${r.path})`,
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    busy = true;
    removeNote = null;
    try {
      const res = await fetch(`/api/v1/library/roots/${encodeURIComponent(r.id)}?revision=${encodeURIComponent(r.revision)}`, { method: 'DELETE' });
      if (res.status === 204) {
        onNotice?.(t('Library folder removed.'));
        await load();
        return;
      }
      const d = await res.json().catch(() => ({}));
      if (res.status === 409 && d.code === 'root_in_use') {
        removeNote = { id: r.id, usage: d.usage || {} };
      } else {
        onNotice?.(d.detail || t('Could not remove the library folder.'));
        await load();
      }
    } catch {
      onNotice?.(t('Network error removing the library folder.'));
    } finally {
      busy = false;
    }
  }
</script>

<section class="v-card lf-card" aria-labelledby="library-folders-title">
  <div class="lf-head">
    <div class="lf-title">
      <HardDrive size={16} class="c-ic" />
      <div>
        <h3 id="library-folders-title">{t('Library Folders')}</h3>
        <p class="sub">{t('Spread movies and TV across several drives or shares. Titles stay in the folder that already holds their files; new titles go to the default folder for their kind.')}</p>
      </div>
    </div>
    <button type="button" class="v-btn-ghost sm-b" onclick={load} disabled={busy}>
      <RefreshCw size={13} /> {t('Refresh')}
    </button>
  </div>

  {#if loading}
    <p class="sub">{t('Loading library folders…')}</p>
  {:else if loadError}
    <p class="lf-err" role="alert"><AlertTriangle size={14} /> {loadError}</p>
  {:else}
    <div class="lf-defaults">
      <div class="lf-field">
        <label class="v-field-label" for="library-default-movie">{t('Default for new movies')}</label>
        <select id="library-default-movie" name="library_default_movie" class="v-input" value={movieRoots.some((r) => r.id === defaultMovie) ? defaultMovie : ''} disabled={busy} onchange={(e) => setDefault('movie', e.currentTarget.value, e.currentTarget)}>
          {#if !movieRoots.some((r) => r.id === defaultMovie)}
            <option value="" disabled>— {t('Choose folder')} —</option>
          {/if}
          {#each movieRoots as r (r.id)}
            <option value={r.id}>{r.label}</option>
          {/each}
        </select>
      </div>
      <div class="lf-field">
        <label class="v-field-label" for="library-default-tv">{t('Default for new TV series')}</label>
        <select id="library-default-tv" name="library_default_tv" class="v-input" value={tvRoots.some((r) => r.id === defaultTV) ? defaultTV : ''} disabled={busy} onchange={(e) => setDefault('tv', e.currentTarget.value, e.currentTarget)}>
          {#if !tvRoots.some((r) => r.id === defaultTV)}
            <option value="" disabled>— {t('Choose folder')} —</option>
          {/if}
          {#each tvRoots as r (r.id)}
            <option value={r.id}>{r.label}</option>
          {/each}
        </select>
      </div>
    </div>
    <p class="map-note">{t('Downloads from connected Exchange servers are also saved into your default Movies or TV folder.')}</p>

    <ul class="lf-list">
      {#each roots as r (r.id)}
        <li class="lf-row" class:offline={!r.online && !r.not_created} class:not-created={r.not_created}>
          <div class="lf-row-top">
            <div class="lf-name">
              <strong data-no-i18n={r.label === 'Main library' ? undefined : ''}>{r.label}</strong>
              <span class="v-pill">{kindName(r.media_kind)}</span>
              {#if r.is_main}<span class="v-pill indigo">{t('Main')}</span>{/if}
              {#if (r.default_for || []).includes('movie')}<span class="v-pill emerald"><Star size={10} /> {t('Movies default')}</span>{/if}
              {#if (r.default_for || []).includes('tv')}<span class="v-pill emerald"><Star size={10} /> {t('TV default')}</span>{/if}
              {#if r.not_created}<span class="v-pill amber">{t('Not created yet')}</span>{:else if !r.online}<span class="v-pill coral">{t('Offline')}</span>{:else if !r.writable}<span class="v-pill amber">{t('Read-only')}</span>{/if}
            </div>
            {#if !r.is_main}
              <button type="button" class="v-btn-ghost sm-b danger-b" onclick={() => removeRoot(r)} disabled={busy} aria-label={`${t('Remove')} ${r.label}`}>
                <Trash2 size={13} /> {t('Remove')}
              </button>
            {/if}
          </div>
          <code class="lf-path">{r.path}</code>
          <div class="lf-meta tnum">
            <span>{r.title_count} {t('titles')}</span>
            <span>{r.file_count} {t('files')}</span>
            {#if r.total_bytes > 0}<span>{fmtBytes(r.free_bytes)} {t('free of')} {fmtBytes(r.total_bytes)}</span>{/if}
          </div>
          {#if r.total_bytes > 0}
            <div class="lf-gauge" role="meter" aria-label={`${r.label} ${t('disk usage')}`} aria-valuemin="0" aria-valuemax="100" aria-valuenow={usedPct(r)}>
              <div class="lf-fill {tone(r)}" style="width: {usedPct(r)}%;"></div>
            </div>
          {/if}
          {#if r.not_created}<p class="lf-note">{t('This folder does not exist yet. Create it, or choose another folder.')}</p>{:else if r.problem}<p class="lf-err">{r.problem}</p>{/if}
          {#if removeNote?.id === r.id}
            <p class="lf-err" role="alert">
              {t('This folder is still in use:')} {removeNote.usage.titles || 0} {t('titles')}, {removeNote.usage.files || 0} {t('files')}, {removeNote.usage.trash || 0} {t('in the recycle bin')}{(removeNote.usage.default_for || []).length ? `, ${t('default for new titles')}` : ''}.
              {t('Move or remove them first.')}
            </p>
          {/if}
        </li>
      {/each}
    </ul>

    <form class="lf-add" onsubmit={addRoot}>
      <h4>{t('Add a library folder')}</h4>
      <FolderPicker
        label={t('Folder path')}
        inputId="library-root-new-path"
        inputName="library_root_new_path"
        placeholder="/mnt/nas/media"
        bind:value={newPath}
      />
      {#if pathCheck && !pathCheck.ok}
        <p class="lf-err" role="status">{pathCheck.message}</p>
      {/if}
      <div class="lf-add-row">
        <div class="lf-field">
          <label class="v-field-label" for="library-root-new-label">{t('Name')}</label>
          <input id="library-root-new-label" name="library_root_new_label" class="v-input" maxlength="60" bind:value={newLabel} placeholder={t('e.g. NAS share')} autocomplete="off" />
        </div>
        <div class="lf-field">
          <label class="v-field-label" for="library-root-new-kind">{t('Holds')}</label>
          <select id="library-root-new-kind" name="library_root_new_kind" class="v-input" bind:value={newKind}>
            <option value="any">{t('Movies & TV')}</option>
            <option value="movie">{t('Movies only')}</option>
            <option value="tv">{t('TV only')}</option>
            <option value="photos">{t('Photos & GIFs')}</option>
          </select>
        </div>
        <button type="submit" class="v-btn lf-add-btn" disabled={busy || atLimit || !newPath.trim() || pathCheck?.ok === false}>
          <Plus size={14} /> {t('Add Folder')}
        </button>
      </div>
      <p class="map-note">
        {roots.length} / {maxRoots} {t('folders')} ·
        {#if newKind === 'movie'}
          {t('Vibarr creates a Movies subfolder inside a new folder.')}
        {:else if newKind === 'tv'}
          {t('Vibarr creates a TV subfolder inside a new folder.')}
        {:else if newKind === 'photos'}
          {t('Vibarr scans photos and GIFs directly in this folder without creating Movies or TV subfolders.')}
        {:else}
          {t('Vibarr creates Movies and TV subfolders inside a new folder.')}
        {/if}
      </p>
    </form>
  {/if}
</section>

<style>
  .lf-card { display: flex; flex-direction: column; gap: 14px; }
  .lf-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .lf-title { display: flex; align-items: flex-start; gap: 10px; }
  .lf-title h3 { margin: 0; font-size: 0.96rem; }
  .sub { margin: 3px 0 0; font-size: 0.79rem; color: var(--muted); }
  .sm-b { height: 32px; font-size: 0.78rem; padding: 0 11px; display: inline-flex; align-items: center; gap: 6px; }
  .danger-b { color: #f87171; }
  .lf-defaults { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .lf-field { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
  .lf-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 10px; }
  .lf-row { border: 1px solid rgba(71, 85, 105, 0.35); border-radius: 10px; padding: 12px 14px; display: flex; flex-direction: column; gap: 7px; }
  .lf-row.offline { border-color: rgba(239, 68, 68, 0.4); }
  .lf-row.offline.not-created { border-color: rgba(245, 158, 11, 0.4); }
  .lf-row-top { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .lf-name { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .lf-path { font-size: 0.76rem; color: var(--muted); word-break: break-all; }
  .lf-meta { display: flex; gap: 14px; flex-wrap: wrap; font-size: 0.76rem; color: var(--muted); }
  .lf-gauge { height: 6px; border-radius: 99px; background: rgba(148, 163, 184, 0.14); overflow: hidden; }
  .lf-fill { height: 100%; border-radius: 99px; }
  .lf-fill.ok { background: linear-gradient(90deg, #6366f1, #22c55e); }
  .lf-fill.warn { background: linear-gradient(90deg, #f59e0b, #fbbf24); }
  .lf-fill.err { background: linear-gradient(90deg, #ef4444, #f97316); }
  .lf-err { margin: 0; font-size: 0.77rem; color: #f87171; display: flex; align-items: flex-start; gap: 6px; flex-wrap: wrap; }
  .lf-note { margin: 0; font-size: 0.77rem; color: #fbbf24; }
  .lf-add { display: flex; flex-direction: column; gap: 10px; border-top: 1px solid rgba(71, 85, 105, 0.3); padding-top: 14px; }
  .lf-add h4 { margin: 0; font-size: 0.86rem; }
  .lf-add-row { display: grid; grid-template-columns: minmax(160px, 1fr) minmax(140px, 200px) auto; gap: 12px; align-items: end; }
  .lf-add-btn { height: 38px; display: inline-flex; align-items: center; gap: 6px; }
  .map-note { margin: 0; font-size: 0.75rem; color: var(--muted); }
  @media (max-width: 640px) {
    .lf-add-row { grid-template-columns: 1fr; }
    .sm-b { min-height: 44px; }
  }
</style>
