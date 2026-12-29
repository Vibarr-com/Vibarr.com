<script>
  import { onMount } from 'svelte';
  import {
    ListVideo, Sparkles, Plus, Play, Shuffle, Trash2, ArrowUp, ArrowDown,
    Film, Tv, Clock, Check, Search, RefreshCw, Pencil, X, EyeOff, Layers,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';

  let {
    currentFile = null,
    hideSpoilers = false,
    onPlayItem = null,
    onPlayPlaylist = null,
    onNotice = null,
    onClose = null,
  } = $props();

  const SMART_PRESETS = [
    {
      key: 'unwatched_under_100m',
      name: 'Unwatched Under 100m',
      desc: 'Unfinished movies and episodes that wrap up in under 100 minutes.',
      filter: { preset: 'unwatched_under_100m', unwatched: true, under_100_min: true },
    },
    {
      key: '90s_classics',
      name: '90s Classics',
      desc: 'Movies and series released from 1990 through 1999.',
      filter: { preset: '90s_classics', decade: 1990 },
    },
    {
      key: '4k_showcase',
      name: '4K Showcase',
      desc: 'Ultra HD 2160p and HDR titles across your library.',
      filter: { preset: '4k_showcase', '4k_hdr': true },
    },
    {
      key: 'recently_added_movies',
      name: 'Recently Added Movies',
      desc: 'Newest feature films added to your library.',
      filter: { preset: 'recently_added_movies', media_type: 'movie', recently_added: true },
    },
  ];

  const GENRE_OPTIONS = [
    { value: '', label: 'Any Genre' },
    { value: 'action', label: 'Action' },
    { value: 'comedy', label: 'Comedy' },
    { value: 'drama', label: 'Drama' },
    { value: 'scifi', label: 'Sci-Fi' },
    { value: 'thriller', label: 'Thriller' },
    { value: 'horror', label: 'Horror' },
    { value: 'crime', label: 'Crime' },
    { value: 'family', label: 'Family' },
    { value: 'animation', label: 'Animation' },
    { value: 'fantasy', label: 'Fantasy' },
    { value: 'mystery', label: 'Mystery' },
    { value: 'romance', label: 'Romance' },
    { value: 'documentary', label: 'Documentary' },
  ];

  const DECADE_OPTIONS = [
    { value: 0, label: 'Any Era' },
    { value: 2020, label: '2020s' },
    { value: 2010, label: '2010s' },
    { value: 2000, label: '2000s' },
    { value: 1990, label: '1990s' },
    { value: 1980, label: '1980s' },
    { value: 1970, label: '1970s' },
  ];

  let playlists = $state([]);
  let selectedId = $state(0);
  let activeDetail = $state(null);
  let loadingList = $state(true);
  let loadingDetail = $state(false);
  let busyAction = $state(false);
  let errorMsg = $state('');

  // Create form state
  let showCreateForm = $state(false);
  let createMode = $state('manual'); // 'manual' | 'smart'
  let newName = $state('');
  let newDesc = $state('');
  let sfMediaType = $state('any');
  let sfGenre = $state('');
  let sfDecade = $state(0);
  let sfUnwatched = $state(false);
  let sfUnder100 = $state(false);
  let sf4KHDR = $state(false);
  let sfRecent = $state(false);

  // Rename state
  let editingHeader = $state(false);
  let editName = $state('');
  let editDesc = $state('');

  // Manual item picker state
  let showItemPicker = $state(false);
  let libraryPool = $state([]);
  let loadingPool = $state(false);
  let itemQuery = $state('');
  const POOL_STEP = 40;
  let poolShown = $state(POOL_STEP);
  let poolSeq = 0;
  let poolTimer = 0;

  function pad2(n) {
    return String(Math.max(0, Math.floor(Number(n) || 0))).padStart(2, '0');
  }

  function formatDuration(sec) {
    const mins = Math.max(0, Math.round((Number(sec) || 0) / 60));
    if (mins <= 0) return '';
    if (mins < 60) return `${mins}m`;
    const h = Math.floor(mins / 60);
    const r = mins % 60;
    return r > 0 ? `${h}h ${r}m` : `${h}h`;
  }

  function notify(msg) {
    if (msg) onNotice?.(msg);
  }

  async function loadPlaylists(preferId = 0) {
    loadingList = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl('/api/v1/playlists'));
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not load playlists.');
        playlists = [];
        return;
      }
      const d = await res.json();
      const list = Array.isArray(d?.playlists) ? d.playlists : [];
      playlists = list;
      const targetId = preferId || selectedId || (list[0]?.id ?? 0);
      if (targetId && list.some((p) => p.id === targetId)) {
        await selectPlaylist(targetId);
      } else if (list.length > 0) {
        await selectPlaylist(list[0].id);
      } else {
        selectedId = 0;
        activeDetail = null;
      }
    } catch {
      errorMsg = t('Network error loading playlists.');
    } finally {
      loadingList = false;
    }
  }

  async function selectPlaylist(id) {
    if (!id) return;
    selectedId = id;
    editingHeader = false;
    loadingDetail = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/playlists/${id}`));
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not open playlist.');
        return;
      }
      const detail = await res.json();
      activeDetail = detail;
      playlists = playlists.map((p) =>
        p.id === detail.id ? { ...p, name: detail.name, description: detail.description, item_count: detail.item_count } : p
      );
    } catch {
      errorMsg = t('Network error opening playlist.');
    } finally {
      loadingDetail = false;
    }
  }

  async function activateSmartPreset(preset) {
    if (busyAction) return;
    const existing = playlists.find(
      (p) => p.is_smart && (p.smart_filter?.preset === preset.key || p.name.toLowerCase() === preset.name.toLowerCase())
    );
    if (existing) {
      await selectPlaylist(existing.id);
      return;
    }
    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl('/api/v1/playlists'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: t(preset.name),
          description: t(preset.desc),
          smart_filter: preset.filter,
        }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not create smart collection.');
        return;
      }
      const created = await res.json();
      playlists = [created, ...playlists.filter((p) => p.id !== created.id)];
      selectedId = created.id;
      activeDetail = created;
      notify(t('Smart collection ready.'));
    } catch {
      errorMsg = t('Network error creating smart collection.');
    } finally {
      busyAction = false;
    }
  }

  async function handleCreateSubmit(e) {
    e?.preventDefault();
    const cleanName = newName.trim();
    if (!cleanName || busyAction) return;

    const payload = {
      name: cleanName,
      description: newDesc.trim(),
    };
    if (createMode === 'smart') {
      const sf = {};
      if (sfMediaType === 'movie' || sfMediaType === 'tv') sf.media_type = sfMediaType;
      if (sfGenre) sf.genre = sfGenre;
      if (Number(sfDecade) > 0) sf.decade = Number(sfDecade);
      if (sfUnwatched) sf.unwatched = true;
      if (sfUnder100) sf.under_100_min = true;
      if (sf4KHDR) sf['4k_hdr'] = true;
      if (sfRecent) sf.recently_added = true;
      if (Object.keys(sf).length === 0) {
        errorMsg = t('Pick at least one smart filter rule or switch to Manual Watch Order.');
        return;
      }
      payload.smart_filter = sf;
    }

    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl('/api/v1/playlists'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not create playlist.');
        return;
      }
      const created = await res.json();
      newName = '';
      newDesc = '';
      showCreateForm = false;
      playlists = [created, ...playlists];
      selectedId = created.id;
      activeDetail = created;
      notify(t('Playlist created.'));
    } catch {
      errorMsg = t('Network error creating playlist.');
    } finally {
      busyAction = false;
    }
  }

  function startRename() {
    if (!activeDetail) return;
    editName = activeDetail.name || '';
    editDesc = activeDetail.description || '';
    editingHeader = true;
  }

  async function saveRename(e) {
    e?.preventDefault();
    if (!activeDetail || !editName.trim() || busyAction) return;
    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/playlists/${activeDetail.id}`), {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: editName.trim(), description: editDesc.trim() }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not update playlist.');
        return;
      }
      const updated = await res.json();
      activeDetail = updated;
      playlists = playlists.map((p) => (p.id === updated.id ? { ...p, name: updated.name, description: updated.description } : p));
      editingHeader = false;
    } catch {
      errorMsg = t('Network error updating playlist.');
    } finally {
      busyAction = false;
    }
  }

  async function deleteActivePlaylist() {
    if (!activeDetail || busyAction) return;
    const targetId = activeDetail.id;
    const ok = await confirmAction({
      title: t('Delete playlist'),
      message: tf('Permanently delete the playlist “{name}” ({count} items)? This cannot be undone.', {
        name: activeDetail.name || '',
        count: activeDetail.item_count || 0,
      }),
      confirmLabel: t('Delete'),
    });
    if (!ok || busyAction) return;
    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/playlists/${targetId}`), { method: 'DELETE' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not delete playlist.');
        return;
      }
      const remaining = playlists.filter((p) => p.id !== targetId);
      playlists = remaining;
      if (remaining.length > 0) {
        await selectPlaylist(remaining[0].id);
      } else {
        selectedId = 0;
        activeDetail = null;
      }
      notify(t('Playlist removed.'));
    } catch {
      errorMsg = t('Network error deleting playlist.');
    } finally {
      busyAction = false;
    }
  }

  async function searchLibrary() {
    clearTimeout(poolTimer);
    poolSeq += 1;
    const seq = poolSeq;
    loadingPool = true;
    poolShown = POOL_STEP;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/player/library?limit=40&q=${encodeURIComponent(itemQuery.trim())}`));
      const d = await res.json().catch(() => ({}));
      if (seq !== poolSeq) return;
      libraryPool = res.ok && Array.isArray(d?.files) ? d.files : [];
      if (!res.ok) errorMsg = d.detail || t('Network error. Please try again.');
    } catch {
      if (seq !== poolSeq) return;
      libraryPool = [];
      errorMsg = t('Network error. Please try again.');
    } finally {
      if (seq === poolSeq) loadingPool = false;
    }
  }

  // Waits for a pause in typing; any reply still on its way is dropped.
  function queueLibrarySearch() {
    clearTimeout(poolTimer);
    poolSeq += 1;
    loadingPool = true;
    poolTimer = setTimeout(searchLibrary, 300);
  }

  // A matching series arrives with all its episodes, so narrow the list when only some of them match.
  function matchPool(files, query) {
    const q = query.trim().toLowerCase();
    if (!q) return files;
    const hits = files.filter((f) =>
      `${f.title || f.name || ''} ${f.episode_name || ''} ${f.rel_path || ''}`.toLowerCase().includes(q)
    );
    return hits.length > 0 ? hits : files;
  }

  async function addFileToPlaylist(file) {
    if (!activeDetail || activeDetail.is_smart || !file || busyAction) return;
    busyAction = true;
    errorMsg = '';
    try {
      const mt = file.media_type === 'tv' || Number(file.season) > 0 || Number(file.episode) > 0 ? 'tv' : 'movie';
      const res = await fetch(apiUrl(`/api/v1/playlists/${activeDetail.id}/items`), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mt,
          title_id: Number(file.title_id) || 0,
          episode_id: Number(file.episode_id) || 0,
          rel_path: String(file.rel_path || ''),
          root_id: String(file.root_id || ''),
        }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not add item to playlist.');
        return;
      }
      const updated = await res.json();
      activeDetail = updated;
      playlists = playlists.map((p) => (p.id === updated.id ? { ...p, item_count: updated.item_count } : p));
      notify(t('Added to playlist.'));
    } catch {
      errorMsg = t('Network error adding item.');
    } finally {
      busyAction = false;
    }
  }

  async function moveItem(index, delta) {
    if (!activeDetail || activeDetail.is_smart || busyAction) return;
    const items = [...(activeDetail.items || [])];
    const target = index + delta;
    if (target < 0 || target >= items.length) return;
    const [moved] = items.splice(index, 1);
    items.splice(target, 0, moved);
    const ids = items.map((it) => it.id).filter((id) => id > 0);
    if (ids.length !== items.length) return;

    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/playlists/${activeDetail.id}`), {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ item_ids: ids }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not update playlist.');
        return;
      }
      activeDetail = await res.json();
    } catch {
      errorMsg = t('Network error updating playlist.');
    } finally {
      busyAction = false;
    }
  }

  async function removeItem(item) {
    if (!activeDetail || activeDetail.is_smart || !item?.id || busyAction) return;
    busyAction = true;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/playlists/${activeDetail.id}/items/${item.id}`), {
        method: 'DELETE',
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not update playlist.');
        return;
      }
      await selectPlaylist(activeDetail.id);
    } catch {
      errorMsg = t('Network error updating playlist.');
    } finally {
      busyAction = false;
    }
  }

  function playFromIndex(startIdx = 0, shuffle = false) {
    const rawItems = activeDetail?.items ? [...activeDetail.items] : [];
    if (rawItems.length === 0) return;
    let queue = rawItems;
    let idx = Math.max(0, Math.min(startIdx, queue.length - 1));
    if (shuffle && queue.length > 1) {
      queue = [...rawItems];
      for (let i = queue.length - 1; i > 0; i -= 1) {
        const j = Math.floor(Math.random() * (i + 1));
        [queue[i], queue[j]] = [queue[j], queue[i]];
      }
      idx = 0;
    }
    if (onPlayPlaylist) {
      onPlayPlaylist(queue, activeDetail, idx);
    } else if (onPlayItem) {
      onPlayItem(queue[idx], activeDetail, idx);
    }
  }

  const matchedPool = $derived(matchPool(libraryPool, itemQuery));

  onMount(() => {
    void loadPlaylists();
    return () => clearTimeout(poolTimer);
  });
</script>

<section class="plp-shell" aria-label={t('Playlists & Smart Collections')}>
  <header class="plp-top">
    <div class="plp-top-title">
      <span class="plp-badge-ic"><ListVideo size={18} /></span>
      <div>
        <p class="plp-kicker">{t('PERSONAL QUEUES & SMART COLLECTIONS')}</p>
        <h3>{t('Playlists')}</h3>
      </div>
    </div>

    <div class="plp-top-actions">
      <button
        type="button"
        class="plp-btn primary"
        class:active={showCreateForm}
        aria-pressed={showCreateForm}
        onclick={() => { showCreateForm = !showCreateForm; }}
      >
        <Plus size={15} />
        <span>{t('New Playlist')}</span>
      </button>
      <button
        type="button"
        class="plp-btn ghost"
        disabled={loadingList}
        aria-label={t('Refresh playlists')}
        onclick={() => loadPlaylists(selectedId)}
      >
        <RefreshCw size={14} class={loadingList ? 'plp-spin' : ''} />
      </button>
      {#if onClose}
        <button type="button" class="plp-btn ghost" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={15} />
        </button>
      {/if}
    </div>
  </header>

  <!-- 1-Click Smart Filter Presets -->
  <div class="plp-presets" role="group" aria-label={t('1-Click Smart Filter Presets')}>
    <span class="plp-presets-lbl"><Sparkles size={13} /> {t('1-Click Smart Presets')}</span>
    <div class="plp-preset-chips">
      {#each SMART_PRESETS as preset (preset.key)}
        {@const isCurrent = Boolean(
          activeDetail?.is_smart &&
          (activeDetail?.smart_filter?.preset === preset.key ||
            activeDetail?.name?.toLowerCase() === preset.name.toLowerCase())
        )}
        <button
          type="button"
          class="plp-preset-chip"
          class:active={isCurrent}
          aria-pressed={isCurrent}
          disabled={busyAction}
          title={t(preset.desc)}
          onclick={() => activateSmartPreset(preset)}
        >
          <Sparkles size={12} />
          <span>{t(preset.name)}</span>
        </button>
      {/each}
    </div>
  </div>

  {#if errorMsg}
    <div class="plp-alert" role="alert">
      <span>{errorMsg}</span>
      <button type="button" class="plp-link-btn" onclick={() => { errorMsg = ''; }}>{t('Dismiss')}</button>
    </div>
  {/if}

  {#if showCreateForm}
    <form class="plp-create-card" onsubmit={handleCreateSubmit}>
      <div class="plp-mode-tabs" role="group" aria-label={t('Playlist type')}>
        <button
          type="button"
          class="plp-mode-tab"
          class:active={createMode === 'manual'}
          aria-pressed={createMode === 'manual'}
          onclick={() => { createMode = 'manual'; }}
        >
          <ListVideo size={14} />
          <span>{t('Manual Watch Order')}</span>
        </button>
        <button
          type="button"
          class="plp-mode-tab"
          class:active={createMode === 'smart'}
          aria-pressed={createMode === 'smart'}
          onclick={() => { createMode = 'smart'; }}
        >
          <Sparkles size={14} />
          <span>{t('No-Code Smart Collection')}</span>
        </button>
      </div>

      <div class="plp-form-grid">
        <div class="plp-field">
          <label for="playlist-create-name">{t('Playlist Name')}</label>
          <input
            id="playlist-create-name"
            name="playlist_name"
            type="text"
            maxlength="120"
            required
            placeholder={createMode === 'smart' ? t('e.g. Friday Night Sci-Fi') : t('e.g. Holiday Episodes Watch Order')}
            bind:value={newName}
          />
        </div>
        <div class="plp-field">
          <label for="playlist-create-desc">{t('Description (Optional)')}</label>
          <input
            id="playlist-create-desc"
            name="playlist_description"
            type="text"
            maxlength="300"
            placeholder={t('Short note about this watch order or collection')}
            bind:value={newDesc}
          />
        </div>
      </div>

      {#if createMode === 'smart'}
        <div class="plp-smart-builder">
          <div class="plp-form-grid three">
            <div class="plp-field">
              <label for="playlist-smart-media-type">{t('Media Type')}</label>
              <select id="playlist-smart-media-type" name="smart_media_type" bind:value={sfMediaType}>
                <option value="any">{t('Movies & TV')}</option>
                <option value="movie">{t('Movies Only')}</option>
                <option value="tv">{t('TV Episodes Only')}</option>
              </select>
            </div>

            <div class="plp-field">
              <label for="playlist-smart-genre">{t('Genre')}</label>
              <select id="playlist-smart-genre" name="smart_genre" bind:value={sfGenre}>
                {#each GENRE_OPTIONS as g (g.value || 'all')}
                  <option value={g.value}>{t(g.label)}</option>
                {/each}
              </select>
            </div>

            <div class="plp-field">
              <label for="playlist-smart-decade">{t('Decade')}</label>
              <select id="playlist-smart-decade" name="smart_decade" bind:value={sfDecade}>
                {#each DECADE_OPTIONS as d (d.value)}
                  <option value={d.value}>{t(d.label)}</option>
                {/each}
              </select>
            </div>
          </div>

          <div class="plp-rule-toggles" role="group" aria-label={t('Smart collection rules')}>
            <button
              type="button"
              class="plp-rule-pill"
              class:active={sfUnwatched}
              aria-pressed={sfUnwatched}
              onclick={() => { sfUnwatched = !sfUnwatched; }}
            >
              {#if sfUnwatched}<Check size={12} />{/if}
              <span>{t('Unwatched Only')}</span>
            </button>
            <button
              type="button"
              class="plp-rule-pill"
              class:active={sfUnder100}
              aria-pressed={sfUnder100}
              onclick={() => { sfUnder100 = !sfUnder100; }}
            >
              {#if sfUnder100}<Check size={12} />{/if}
              <span>{t('Under 100 Minutes')}</span>
            </button>
            <button
              type="button"
              class="plp-rule-pill"
              class:active={sf4KHDR}
              aria-pressed={sf4KHDR}
              onclick={() => { sf4KHDR = !sf4KHDR; }}
            >
              {#if sf4KHDR}<Check size={12} />{/if}
              <span>{t('4K / HDR')}</span>
            </button>
            <button
              type="button"
              class="plp-rule-pill"
              class:active={sfRecent}
              aria-pressed={sfRecent}
              onclick={() => { sfRecent = !sfRecent; }}
            >
              {#if sfRecent}<Check size={12} />{/if}
              <span>{t('Recently Added')}</span>
            </button>
          </div>
        </div>
      {/if}

      <div class="plp-form-foot">
        <button type="button" class="plp-btn ghost" onclick={() => { showCreateForm = false; }}>
          {t('Cancel')}
        </button>
        <button type="submit" class="plp-btn primary" disabled={busyAction || !newName.trim()}>
          {t('Save Playlist')}
        </button>
      </div>
    </form>
  {/if}

  <div class="plp-layout">
    <!-- Left Rail: Saved Playlists -->
    <aside class="plp-sidebar" aria-label={t('Your playlists')}>
      {#if loadingList && playlists.length === 0}
        <div class="plp-empty-side">{t('Loading playlists…')}</div>
      {:else if playlists.length === 0}
        <div class="plp-empty-side">
          <strong>{t('No playlists yet')}</strong>
          <span>{t('Click any 1-Click Smart Preset above or create a custom cross-show watch order.')}</span>
        </div>
      {:else}
        {#each playlists as pl (pl.id)}
          <button
            type="button"
            class="plp-nav-item"
            class:active={selectedId === pl.id}
            aria-pressed={selectedId === pl.id}
            onclick={() => selectPlaylist(pl.id)}
          >
            <div class="plp-nav-main">
              <span class="plp-nav-name">{pl.name}</span>
              {#if pl.is_smart}
                <span class="plp-tag smart">{t('SMART')}</span>
              {/if}
            </div>
            <span class="plp-nav-count tnum">{pl.item_count || 0} {t('items')}</span>
          </button>
        {/each}
      {/if}
    </aside>

    <!-- Main Detail Pane -->
    <div class="plp-detail">
      {#if loadingDetail}
        <div class="plp-detail-empty">
          <RefreshCw size={22} class="plp-spin" />
          <span>{t('Loading playlist items…')}</span>
        </div>
      {:else if !activeDetail}
        <div class="plp-detail-empty">
          <Layers size={28} />
          <strong>{t('Select or create a playlist')}</strong>
          <span>{t('Combine episodes from different series with movies, or build live smart collections.')}</span>
        </div>
      {:else}
        <div class="plp-detail-head">
          {#if editingHeader}
            <form class="plp-rename-form" onsubmit={saveRename}>
              <input
                id="playlist-edit-name"
                name="edit_playlist_name"
                type="text"
                maxlength="120"
                required
                aria-label={t('Playlist Name')}
                bind:value={editName}
              />
              <input
                id="playlist-edit-desc"
                name="edit_playlist_description"
                type="text"
                maxlength="300"
                aria-label={t('Description')}
                placeholder={t('Description')}
                bind:value={editDesc}
              />
              <div class="plp-rename-btns">
                <button type="submit" class="plp-btn primary sm" disabled={busyAction}>{t('Save')}</button>
                <button type="button" class="plp-btn ghost sm" onclick={() => { editingHeader = false; }}>{t('Cancel')}</button>
              </div>
            </form>
          {:else}
            <div class="plp-title-block">
              <div class="plp-title-row">
                <h4>{activeDetail.name}</h4>
                {#if activeDetail.is_smart}
                  <span class="plp-tag smart"><Sparkles size={11} /> {t('Smart Collection')}</span>
                {:else}
                  <span class="plp-tag">{t('Manual Order')}</span>
                {/if}
              </div>
              {#if activeDetail.description}
                <p class="plp-desc">{activeDetail.description}</p>
              {/if}
            </div>
          {/if}

          <div class="plp-controls">
            <button
              type="button"
              class="plp-btn primary"
              disabled={!activeDetail.items?.length}
              onclick={() => playFromIndex(0, false)}
            >
              <Play size={14} fill="currentColor" />
              <span>{t('Play All')}</span>
            </button>
            <button
              type="button"
              class="plp-btn ghost"
              disabled={!activeDetail.items || activeDetail.items.length < 2}
              onclick={() => playFromIndex(0, true)}
            >
              <Shuffle size={14} />
              <span>{t('Shuffle')}</span>
            </button>
            {#if !activeDetail.is_smart && currentFile?.rel_path}
              <button
                type="button"
                class="plp-btn ghost"
                disabled={busyAction}
                onclick={() => addFileToPlaylist(currentFile)}
              >
                <Plus size={14} />
                <span>{t('Add Current')}</span>
              </button>
            {/if}
            {#if !activeDetail.is_smart}
              <button
                type="button"
                class="plp-btn ghost"
                class:active={showItemPicker}
                aria-pressed={showItemPicker}
                onclick={() => {
                  showItemPicker = !showItemPicker;
                  if (showItemPicker) void searchLibrary();
                }}
              >
                <Search size={14} />
                <span>{t('Add Titles')}</span>
              </button>
            {/if}
            <button type="button" class="plp-btn ghost" aria-label={t('Edit playlist')} onclick={startRename}>
              <Pencil size={14} />
            </button>
            <button type="button" class="plp-btn danger" aria-label={t('Delete playlist')} onclick={deleteActivePlaylist}>
              <Trash2 size={14} />
            </button>
          </div>
        </div>

        {#if showItemPicker && !activeDetail.is_smart}
          <div class="plp-picker">
            <div class="plp-picker-bar">
              <Search size={14} />
              <label class="sr-only" for="playlist-item-search">{t('Search playable library')}</label>
              <input
                id="playlist-item-search"
                name="playlist_item_search"
                type="search"
                placeholder={t('Search movies or episodes to append…')}
                bind:value={itemQuery}
                oninput={queueLibrarySearch}
              />
              <button type="button" class="plp-link-btn" onclick={() => { showItemPicker = false; }}>
                {t('Done')}
              </button>
            </div>

            {#if loadingPool}
              <div class="plp-picker-msg">{t('Scanning playable library…')}</div>
            {:else if matchedPool.length === 0}
              <div class="plp-picker-msg">{t('No matching playable files found.')}</div>
            {:else}
              <div class="plp-picker-list">
                {#each matchedPool.slice(0, poolShown) as f (`${f.root_id || ''}:${f.rel_path}`)}
                  <div class="plp-picker-row">
                    <div class="plp-picker-info">
                      <strong>{f.title || f.name}</strong>
                      {#if Number(f.season) > 0 || Number(f.episode) > 0}
                        <span class="tnum">S{pad2(f.season)}E{pad2(f.episode)}{#if f.episode_name} · {f.episode_name}{/if}</span>
                      {:else if f.year}
                        <span class="tnum">{f.year}</span>
                      {/if}
                    </div>
                    <button
                      type="button"
                      class="plp-btn ghost sm"
                      disabled={busyAction}
                      onclick={() => addFileToPlaylist(f)}
                    >
                      <Plus size={13} />
                      <span>{t('Add')}</span>
                    </button>
                  </div>
                {/each}
                {#if matchedPool.length > poolShown}
                  <button type="button" class="plp-btn ghost sm" onclick={() => { poolShown += POOL_STEP; }}>
                    {t('Load More')}
                  </button>
                {/if}
              </div>
            {/if}
          </div>
        {/if}

        {#if !activeDetail.items || activeDetail.items.length === 0}
          <div class="plp-detail-empty">
            <strong>{activeDetail.is_smart ? t('No titles match this smart filter yet') : t('This playlist is empty')}</strong>
            <span>
              {activeDetail.is_smart
                ? t('New matching movies and episodes appear automatically as your library grows.')
                : t('Use Add Titles or Add Current to build your custom cross-show watch order.')}
            </span>
          </div>
        {:else}
          <div class="plp-items">
            {#each activeDetail.items as item, idx (item.id || `${item.root_id}:${item.rel_path}:${idx}`)}
              {@const masked = hideSpoilers && item.media_type === 'tv' && !item.completed}
              <div class="plp-item-row">
                <span class="plp-pos tnum">{idx + 1}</span>

                <div class="plp-thumb">
                  {#if item.poster_url}
                    <img src={apiUrl(item.poster_url)} alt={item.title} class:blurred={masked} loading="lazy" />
                  {:else if item.media_type === 'tv'}
                    <Tv size={18} />
                  {:else}
                    <Film size={18} />
                  {/if}
                </div>

                <div class="plp-item-meta">
                  <div class="plp-item-title-line">
                    <strong>{item.title || t('Untitled')}</strong>
                    {#if item.quality}
                      <span class="plp-q-badge">{item.quality}</span>
                    {/if}
                    {#if item.completed}
                      <span class="plp-watched-badge"><Check size={11} /> {t('Watched')}</span>
                    {/if}
                  </div>

                  <div class="plp-item-sub tnum">
                    {#if item.media_type === 'tv' && (item.season_number > 0 || item.episode_number > 0)}
                      <span class="ep">
                        S{pad2(item.season_number)}E{pad2(item.episode_number)}
                        {#if item.episode_title && !masked} · {item.episode_title}{/if}
                        {#if masked} · <EyeOff size={11} /> {t('Spoiler hidden')}{/if}
                      </span>
                    {:else if item.year > 0}
                      <span>{item.year}</span>
                    {/if}
                    {#if item.duration_sec > 0}
                      <span><Clock size={11} /> {formatDuration(item.duration_sec)}</span>
                    {/if}
                  </div>
                </div>

                <div class="plp-item-actions">
                  <button
                    type="button"
                    class="plp-btn primary sm"
                    onclick={() => playFromIndex(idx, false)}
                  >
                    <Play size={13} fill="currentColor" />
                    <span>{t('Play')}</span>
                  </button>
                  {#if !activeDetail.is_smart}
                    <button
                      type="button"
                      class="plp-btn ghost sm"
                      disabled={idx === 0 || busyAction}
                      aria-label={t('Move up')}
                      onclick={() => moveItem(idx, -1)}
                    >
                      <ArrowUp size={13} />
                    </button>
                    <button
                      type="button"
                      class="plp-btn ghost sm"
                      disabled={idx === activeDetail.items.length - 1 || busyAction}
                      aria-label={t('Move down')}
                      onclick={() => moveItem(idx, 1)}
                    >
                      <ArrowDown size={13} />
                    </button>
                    <button
                      type="button"
                      class="plp-btn danger sm"
                      disabled={busyAction}
                      aria-label={t('Remove item')}
                      onclick={() => removeItem(item)}
                    >
                      <Trash2 size={13} />
                    </button>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      {/if}
    </div>
  </div>
</section>

<style>
  .sr-only {
    position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px;
    overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
  }
  .plp-shell {
    display: flex; flex-direction: column; gap: 14px; padding: 18px;
    border-radius: 16px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.96), rgba(9, 14, 28, 0.98));
    border: 1px solid rgba(129, 140, 248, 0.22);
    color: #f8fafc;
  }
  .plp-top { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .plp-top-title { display: flex; align-items: center; gap: 11px; }
  .plp-badge-ic {
    width: 38px; height: 38px; border-radius: 11px; display: grid; place-items: center;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.28), rgba(56, 189, 248, 0.22));
    border: 1px solid rgba(165, 180, 252, 0.35); color: #e0e7ff;
  }
  .plp-kicker { margin: 0; font-size: 0.68rem; font-weight: 800; letter-spacing: 0.08em; color: #94a3b8; }
  .plp-top-title h3 { margin: 2px 0 0; font-size: 1.15rem; color: #f8fafc; }
  .plp-top-actions { display: flex; align-items: center; gap: 8px; }

  :global(.plp-spin) { animation: plpSpin 0.8s linear infinite; }
  @keyframes plpSpin { to { transform: rotate(360deg); } }

  .plp-btn {
    height: 34px; padding: 0 12px; border-radius: 9px; font-size: 0.8rem; font-weight: 700;
    display: inline-flex; align-items: center; justify-content: center; gap: 6px;
    cursor: pointer; border: 1px solid transparent; transition: all 0.14s ease;
  }
  .plp-btn.sm { height: 29px; padding: 0 9px; font-size: 0.75rem; }
  .plp-btn:disabled { opacity: 0.45; cursor: not-allowed; }
  .plp-btn.primary {
    background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff;
  }
  .plp-btn.ghost {
    background: rgba(30, 41, 59, 0.7); border-color: rgba(148, 163, 184, 0.24); color: #e2e8f0;
  }
  .plp-btn.ghost.active {
    background: rgba(99, 102, 241, 0.28); border-color: rgba(165, 180, 252, 0.65); color: #fff;
  }
  .plp-btn.danger {
    background: rgba(239, 68, 68, 0.14); border-color: rgba(248, 113, 113, 0.32); color: #fca5a5;
  }

  .plp-presets {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 12px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.15);
  }
  .plp-presets-lbl {
    display: inline-flex; align-items: center; gap: 5px;
    font-size: 0.73rem; font-weight: 800; text-transform: uppercase; letter-spacing: 0.05em; color: #a5b4fc;
  }
  .plp-preset-chips { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .plp-preset-chip {
    height: 30px; padding: 0 12px; border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.3); background: rgba(30, 41, 59, 0.75);
    color: #e0e7ff; font-size: 0.78rem; font-weight: 650;
    display: inline-flex; align-items: center; gap: 6px; cursor: pointer;
  }
  .plp-preset-chip.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.48), rgba(14, 165, 233, 0.38));
    border-color: rgba(199, 210, 254, 0.85); color: #fff;
  }

  .plp-alert {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 10px 13px; border-radius: 10px;
    background: rgba(127, 29, 29, 0.35); border: 1px solid rgba(248, 113, 113, 0.4);
    color: #fecaca; font-size: 0.82rem;
  }
  .plp-link-btn {
    background: none; border: none; color: #a5b4fc; font-size: 0.78rem; font-weight: 700; cursor: pointer;
  }

  .plp-create-card {
    display: flex; flex-direction: column; gap: 12px; padding: 14px;
    border-radius: 13px; background: rgba(20, 29, 49, 0.86);
    border: 1px solid rgba(129, 140, 248, 0.3);
  }
  .plp-mode-tabs { display: flex; gap: 8px; flex-wrap: wrap; }
  .plp-mode-tab {
    height: 33px; padding: 0 13px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.24); background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1; font-size: 0.8rem; font-weight: 700;
    display: inline-flex; align-items: center; gap: 6px; cursor: pointer;
  }
  .plp-mode-tab.active {
    background: rgba(99, 102, 241, 0.32); border-color: rgba(165, 180, 252, 0.8); color: #fff;
  }
  .plp-form-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  .plp-form-grid.three { grid-template-columns: repeat(3, minmax(0, 1fr)); }
  .plp-field { display: flex; flex-direction: column; gap: 5px; }
  .plp-field label { font-size: 0.74rem; font-weight: 700; color: #cbd5e1; }
  .plp-field input, .plp-field select {
    height: 36px; padding: 0 11px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.26); background: rgba(15, 23, 42, 0.88);
    color: #f8fafc; font-size: 0.83rem;
  }
  .plp-smart-builder { display: flex; flex-direction: column; gap: 10px; }
  .plp-rule-toggles { display: flex; gap: 7px; flex-wrap: wrap; }
  .plp-rule-pill {
    height: 31px; padding: 0 12px; border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.25); background: rgba(15, 23, 42, 0.75);
    color: #cbd5e1; font-size: 0.78rem; font-weight: 650;
    display: inline-flex; align-items: center; gap: 5px; cursor: pointer;
  }
  .plp-rule-pill.active {
    background: rgba(16, 185, 129, 0.24); border-color: rgba(52, 211, 153, 0.7); color: #a7f3d0;
  }
  .plp-form-foot { display: flex; justify-content: flex-end; gap: 8px; }

  .plp-layout {
    display: grid; grid-template-columns: 240px minmax(0, 1fr); gap: 14px; min-height: 280px;
  }
  .plp-sidebar {
    display: flex; flex-direction: column; gap: 6px; padding: 10px;
    border-radius: 13px; background: rgba(15, 23, 42, 0.58); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .plp-empty-side {
    display: flex; flex-direction: column; gap: 6px; padding: 14px 10px;
    font-size: 0.8rem; color: #94a3b8; text-align: center;
  }
  .plp-empty-side strong { color: #e2e8f0; }
  .plp-nav-item {
    width: 100%; text-align: left; padding: 9px 11px; border-radius: 10px;
    border: 1px solid transparent; background: rgba(30, 41, 59, 0.45);
    color: #cbd5e1; cursor: pointer; display: flex; flex-direction: column; gap: 3px;
  }
  .plp-nav-item.active {
    background: rgba(99, 102, 241, 0.26); border-color: rgba(165, 180, 252, 0.6); color: #fff;
  }
  .plp-nav-main { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .plp-nav-name { font-size: 0.84rem; font-weight: 700; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .plp-nav-count { font-size: 0.72rem; color: #94a3b8; }

  .plp-tag {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 7px;
    border-radius: 999px; font-size: 0.65rem; font-weight: 800;
    background: rgba(148, 163, 184, 0.18); color: #cbd5e1;
  }
  .plp-tag.smart { background: rgba(99, 102, 241, 0.28); color: #c7d2fe; }

  .plp-detail {
    display: flex; flex-direction: column; gap: 12px; padding: 14px;
    border-radius: 13px; background: rgba(15, 23, 42, 0.52); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .plp-detail-empty {
    flex: 1; min-height: 200px; display: flex; flex-direction: column;
    align-items: center; justify-content: center; gap: 8px; text-align: center;
    color: #94a3b8; font-size: 0.84rem; padding: 20px;
  }
  .plp-detail-empty strong { color: #f1f5f9; font-size: 0.95rem; }

  .plp-detail-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .plp-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .plp-title-row h4 { margin: 0; font-size: 1.05rem; color: #f8fafc; }
  .plp-desc { margin: 4px 0 0; font-size: 0.8rem; color: #94a3b8; }
  .plp-controls { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

  .plp-rename-form { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; flex: 1; }
  .plp-rename-form input {
    height: 33px; padding: 0 10px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.3); background: rgba(15, 23, 42, 0.9); color: #fff; font-size: 0.82rem;
  }
  .plp-rename-btns { display: flex; gap: 6px; }

  .plp-picker {
    border-radius: 11px; padding: 10px; background: rgba(20, 29, 49, 0.9);
    border: 1px solid rgba(129, 140, 248, 0.28); display: flex; flex-direction: column; gap: 8px;
  }
  .plp-picker-bar { display: flex; align-items: center; gap: 8px; }
  .plp-picker-bar input {
    flex: 1; height: 32px; padding: 0 10px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.25); background: rgba(15, 23, 42, 0.85); color: #fff; font-size: 0.8rem;
  }
  .plp-picker-msg { font-size: 0.8rem; color: #94a3b8; padding: 8px; text-align: center; }
  .plp-picker-list { max-height: 190px; overflow-y: auto; display: flex; flex-direction: column; gap: 5px; }
  .plp-picker-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    padding: 6px 8px; border-radius: 8px; background: rgba(15, 23, 42, 0.6);
  }
  .plp-picker-info { display: flex; align-items: center; gap: 8px; font-size: 0.8rem; min-width: 0; }
  .plp-picker-info strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .plp-picker-info span { color: #a5b4fc; font-size: 0.74rem; flex-shrink: 0; }

  .plp-items { display: flex; flex-direction: column; gap: 7px; }
  .plp-item-row {
    display: flex; align-items: center; gap: 10px; padding: 8px 10px;
    border-radius: 11px; background: rgba(30, 41, 59, 0.55); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .plp-pos { width: 22px; text-align: center; font-size: 0.78rem; font-weight: 700; color: #64748b; }
  .plp-thumb {
    width: 40px; height: 54px; border-radius: 7px; overflow: hidden; flex-shrink: 0;
    background: #1e293b; display: grid; place-items: center; color: #64748b;
  }
  .plp-thumb img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .plp-thumb img.blurred { filter: blur(10px) brightness(0.75); }
  .plp-item-meta { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
  .plp-item-title-line { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .plp-item-title-line strong { font-size: 0.88rem; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .plp-q-badge {
    padding: 1px 6px; border-radius: 5px; font-size: 0.66rem; font-weight: 800;
    background: rgba(56, 189, 248, 0.18); color: #7dd3fc;
  }
  .plp-watched-badge {
    display: inline-flex; align-items: center; gap: 3px; padding: 1px 6px; border-radius: 5px;
    font-size: 0.66rem; font-weight: 700; background: rgba(16, 185, 129, 0.18); color: #6ee7b7;
  }
  .plp-item-sub { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; font-size: 0.75rem; color: #94a3b8; }
  .plp-item-sub span { display: inline-flex; align-items: center; gap: 4px; }
  .plp-item-sub .ep { color: #a5b4fc; font-weight: 650; }
  .plp-item-actions { display: flex; align-items: center; gap: 5px; flex-shrink: 0; }

  @media (max-width: 820px) {
    .plp-layout { grid-template-columns: 1fr; }
    .plp-form-grid, .plp-form-grid.three { grid-template-columns: 1fr; }
    .plp-btn, .plp-btn.sm, .plp-preset-chip, .plp-mode-tab, .plp-rule-pill, .plp-link-btn,
    .plp-field input, .plp-field select, .plp-rename-form input, .plp-picker-bar input { min-height: 40px; }
    .plp-btn, .plp-btn.sm, .plp-link-btn { min-width: 40px; }
  }
</style>
