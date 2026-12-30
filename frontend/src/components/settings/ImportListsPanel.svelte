<script>
  import { onMount } from 'svelte';
  import {
    Rss,
    Plus,
    RefreshCw,
    Trash2,
    Pencil,
    CheckCircle2,
    AlertTriangle,
    X,
  } from '@lucide/svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { apiGet, apiPost, apiPatch, apiDelete, apiErrorMessage } from '../../lib/api/client.js';

  let {
    isOwner = true,
    initialLists = null,
    onNotice,
    onRefresh,
  } = $props();

  const LIST_PRESETS = [
    {
      id: 'imdb_rss',
      label: 'IMDb Watchlist RSS',
      kind: 'imdb_rss',
      mediaType: 'movie',
      defaultName: 'IMDb Watchlist',
      urlPlaceholder: 'https://rss.imdb.com/user/ur12345678/watchlist',
      helpText: 'Make your IMDb watchlist public in IMDb settings, then paste its https://rss.imdb.com/user/ur.../watchlist feed address.',
    },
    {
      id: 'letterboxd_rss',
      label: 'Letterboxd RSS',
      kind: 'letterboxd_rss',
      mediaType: 'movie',
      defaultName: 'Letterboxd Feed',
      urlPlaceholder: 'https://letterboxd.com/username/rss/',
      helpText: 'Paste a public Letterboxd diary or list RSS feed such as https://letterboxd.com/username/rss/.',
    },
    {
      id: 'custom_feed',
      label: 'Custom JSON / RSS Feed',
      kind: 'rss',
      mediaType: 'movie',
      defaultName: 'Custom Watchlist',
      urlPlaceholder: 'https://example.com/watchlist.xml',
      helpText: 'Supports public HTTPS RSS 2.0, Atom, TMDB JSON list exports, or JSON arrays with tmdb_id, imdb_id, or title and year.',
    },
  ];

  let lists = $state([]);
  let loading = $state(false);
  let loadError = $state('');

  let showForm = $state(false);
  let editingId = $state(0);
  let selectedPreset = $state('imdb_rss');
  let formName = $state('IMDb Watchlist');
  let formKind = $state('imdb_rss');
  let formURL = $state('');
  let formMediaType = $state('movie');
  let formAutoApprove = $state(false);
  let formEnabled = $state(true);
  let formMaxPerSync = $state(20);
  let formIntervalMin = $state(360);
  let saving = $state(false);
  let formError = $state('');

  let syncingMap = $state({});
  let togglingMap = $state({});

  const activePreset = $derived(
    LIST_PRESETS.find((p) => p.id === selectedPreset) || LIST_PRESETS[2]
  );

  $effect(() => {
    if (Array.isArray(initialLists)) {
      lists = initialLists;
    }
  });

  async function loadLists() {
    if (!isOwner) return;
    loading = true;
    loadError = '';
    try {
      const data = await apiGet('/api/v1/import-lists');
      lists = Array.isArray(data) ? data : [];
    } catch (err) {
      loadError = apiErrorMessage(err, t('Could not load import lists.'));
    } finally {
      loading = false;
    }
  }

  function applyPreset(presetId) {
    selectedPreset = presetId;
    const p = LIST_PRESETS.find((x) => x.id === presetId);
    if (!p) return;
    formKind = p.kind;
    if (!editingId) {
      formName = p.defaultName;
      formMediaType = p.mediaType;
    }
  }

  function openCreateForm(presetId = 'imdb_rss') {
    editingId = 0;
    formError = '';
    formURL = '';
    formAutoApprove = false;
    formEnabled = true;
    formMaxPerSync = 20;
    formIntervalMin = 360;
    applyPreset(presetId);
    showForm = true;
  }

  function openEditForm(item) {
    editingId = item.id;
    formError = '';
    formName = item.name || '';
    formKind = item.kind || 'rss';
    selectedPreset = item.kind === 'imdb_rss'
      ? 'imdb_rss'
      : item.kind === 'letterboxd_rss'
        ? 'letterboxd_rss'
        : 'custom_feed';
    formURL = item.url || '';
    formMediaType = item.media_type === 'tv' ? 'tv' : 'movie';
    formAutoApprove = Boolean(item.auto_approve ?? item.auto_grab);
    formEnabled = item.enabled !== false;
    formMaxPerSync = Number(item.max_per_sync) || 20;
    formIntervalMin = Number(item.sync_interval_min) || 360;
    showForm = true;
  }

  function closeForm() {
    showForm = false;
    editingId = 0;
    formError = '';
  }

  async function saveList(e) {
    e.preventDefault();
    if (saving) return;
    const cleanName = formName.trim();
    const cleanURL = formURL.trim();
    if (!cleanName) {
      formError = t('Enter a name for this list.');
      return;
    }
    if (!editingId && !cleanURL.startsWith('https://')) {
      formError = t('Feed URL must start with https:// (public HTTPS feeds only).');
      return;
    }
    if (editingId && cleanURL && !cleanURL.includes('•••') && !cleanURL.startsWith('https://')) {
      formError = t('Feed URL must start with https:// (public HTTPS feeds only).');
      return;
    }

    const clampedMax = Math.min(50, Math.max(1, Math.trunc(Number(formMaxPerSync) || 20)));
    const clampedInterval = Math.max(15, Math.trunc(Number(formIntervalMin) || 360));

    saving = true;
    formError = '';
    try {
      const payload = {
        name: cleanName,
        kind: formKind,
        url: cleanURL,
        media_type: formMediaType,
        enabled: formEnabled,
        auto_approve: formAutoApprove,
        max_per_sync: clampedMax,
        sync_interval_min: clampedInterval,
      };
      if (editingId) {
        await apiPatch(`/api/v1/import-lists/${editingId}`, payload);
        onNotice?.(tf('Updated import list “{name}”.', { name: cleanName }));
      } else {
        await apiPost('/api/v1/import-lists', payload);
        onNotice?.(tf('Added import list “{name}”.', { name: cleanName }));
      }
      closeForm();
      await loadLists();
      await onRefresh?.();
    } catch (err) {
      formError = apiErrorMessage(err, t('Could not save import list.'));
    } finally {
      saving = false;
    }
  }

  async function toggleEnabled(item) {
    if (togglingMap[item.id]) return;
    togglingMap = { ...togglingMap, [item.id]: true };
    const nextVal = !item.enabled;
    try {
      await apiPatch(`/api/v1/import-lists/${item.id}`, { enabled: nextVal });
      onNotice?.(nextVal
        ? tf('Enabled automatic sync for “{name}”.', { name: item.name })
        : tf('Paused automatic sync for “{name}”.', { name: item.name }));
      await loadLists();
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Could not update import list.')));
    } finally {
      const next = { ...togglingMap };
      delete next[item.id];
      togglingMap = next;
    }
  }

  async function syncNow(item) {
    if (syncingMap[item.id]) return;
    syncingMap = { ...syncingMap, [item.id]: true };
    try {
      const res = await apiPost(`/api/v1/import-lists/${item.id}/sync`, {});
      const added = Number(res?.added_count) || 0;
      onNotice?.(added > 0
        ? tf('Synced “{name}” — requested {n} new items.', { name: item.name, n: added })
        : tf('Synced “{name}” — everything is already requested or in your library.', { name: item.name }));
      await loadLists();
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Sync failed for this list.')));
      await loadLists();
    } finally {
      const next = { ...syncingMap };
      delete next[item.id];
      syncingMap = next;
    }
  }

  async function removeList(item) {
    const ok = await confirmAction({
      title: t('Remove Import List'),
      message: tf('Stop syncing “{name}” and remove it? Existing requests stay untouched.', { name: item.name }),
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    try {
      await apiDelete(`/api/v1/import-lists/${item.id}`);
      if (editingId === item.id) closeForm();
      onNotice?.(tf('Removed import list “{name}”.', { name: item.name }));
      await loadLists();
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Could not remove import list.')));
    }
  }

  function kindBadgeLabel(kind) {
    switch (kind) {
      case 'imdb_rss':
        return t('IMDb RSS');
      case 'letterboxd_rss':
        return t('Letterboxd RSS');
      case 'tmdb_json':
        return t('TMDB JSON');
      case 'json':
        return t('JSON Feed');
      default:
        return t('RSS / Atom');
    }
  }

  onMount(() => {
    if (isOwner && !Array.isArray(initialLists)) {
      loadLists();
    }
  });
</script>

<section class="il-wrap">
  <div class="v-page-head">
    <div>
      <h2>{t('External Watchlists & Feeds')}</h2>
      <p>{t('Automatically sync public IMDb watchlists, Letterboxd feeds, or custom HTTPS RSS and JSON lists into verified TMDB requests.')}</p>
    </div>
    {#if isOwner}
      <div class="v-head-actions">
        <button
          type="button"
          class="v-btn"
          onclick={() => (showForm ? closeForm() : openCreateForm('imdb_rss'))}
        >
          {#if showForm}
            <X size={15} /> {t('Cancel')}
          {:else}
            <Plus size={15} /> {t('Add Watchlist')}
          {/if}
        </button>
      </div>
    {/if}
  </div>

  {#if !showForm && isOwner}
    <div class="il-preset-strip" aria-label={t('Quick presets')}>
      {#each LIST_PRESETS as p (p.id)}
        <button
          type="button"
          class="v-btn-ghost il-preset-chip"
          onclick={() => openCreateForm(p.id)}
        >
          <Rss size={14} />
          {t(p.label)}
        </button>
      {/each}
    </div>
  {/if}

  {#if showForm && isOwner}
    <form class="v-card il-form" onsubmit={saveList}>
      <div class="il-form-head">
        <h3>{editingId ? t('Edit Watchlist Feed') : t('Add Watchlist Feed')}</h3>
        <div class="il-preset-tabs" role="radiogroup" aria-label={t('Feed preset')}>
          {#each LIST_PRESETS as p (p.id)}
            <button
              type="button"
              role="radio"
              aria-checked={selectedPreset === p.id}
              class="il-tab"
              class:active={selectedPreset === p.id}
              onclick={() => applyPreset(p.id)}
            >
              {t(p.label)}
            </button>
          {/each}
        </div>
      </div>

      <p class="il-hint">{t(activePreset.helpText)}</p>

      <div class="il-grid">
        <div class="il-field">
          <label for="import-list-name">{t('List Name')}</label>
          <input
            id="import-list-name"
            name="import_list_name"
            type="text"
            maxlength="120"
            required
            placeholder={t('My Watchlist')}
            bind:value={formName}
          />
        </div>

        <div class="il-field">
          <label for="import-list-kind">{t('Feed Format')}</label>
          <select id="import-list-kind" name="import_list_kind" bind:value={formKind}>
            <option value="imdb_rss">{t('IMDb Watchlist RSS')}</option>
            <option value="letterboxd_rss">{t('Letterboxd RSS')}</option>
            <option value="rss">{t('RSS / Atom XML Feed')}</option>
            <option value="json">{t('Custom JSON List')}</option>
            <option value="tmdb_json">{t('TMDB JSON List')}</option>
          </select>
        </div>

        <div class="il-field il-span-2">
          <label for="import-list-url">{t('Public HTTPS Feed URL')}</label>
          <input
            id="import-list-url"
            name="import_list_url"
            type="url"
            maxlength="1024"
            required={!editingId}
            placeholder={activePreset.urlPlaceholder}
            bind:value={formURL}
          />
          <span class="il-subhint">{t('Only public https:// addresses are allowed. Secret tokens in query strings are hidden after saving.')}</span>
        </div>

        <div class="il-field">
          <label for="import-list-media-type">{t('Content Type')}</label>
          <select id="import-list-media-type" name="import_list_media_type" bind:value={formMediaType}>
            <option value="movie">{t('Movies')}</option>
            <option value="tv">{t('TV Series')}</option>
          </select>
        </div>

        <div class="il-field">
          <label for="import-list-max-per-sync">{t('Max New Requests per Sync (1–50)')}</label>
          <input
            id="import-list-max-per-sync"
            name="import_list_max_per_sync"
            type="number"
            min="1"
            max="50"
            bind:value={formMaxPerSync}
          />
        </div>

        <div class="il-field">
          <label for="import-list-interval">{t('Sync Every (Minutes, min 15)')}</label>
          <input
            id="import-list-interval"
            name="import_list_sync_interval_min"
            type="number"
            min="15"
            max="10080"
            bind:value={formIntervalMin}
          />
        </div>

        <div class="il-field il-checks">
          <label class="il-check-row" for="import-list-auto-approve">
            <input
              id="import-list-auto-approve"
              name="import_list_auto_approve"
              type="checkbox"
              bind:checked={formAutoApprove}
            />
            <span>{t('Auto-approve & add straight to library')}</span>
          </label>

          <label class="il-check-row" for="import-list-enabled">
            <input
              id="import-list-enabled"
              name="import_list_enabled"
              type="checkbox"
              bind:checked={formEnabled}
            />
            <span>{t('Enable scheduled background sync')}</span>
          </label>
        </div>
      </div>

      {#if formError}
        <p class="il-err" role="alert">{t(formError)}</p>
      {/if}

      <div class="il-form-actions">
        <button type="button" class="v-btn-ghost" onclick={closeForm}>{t('Cancel')}</button>
        <button type="submit" class="v-btn" disabled={saving}>
          {saving ? t('Saving…') : editingId ? t('Save Changes') : t('Save Watchlist')}
        </button>
      </div>
    </form>
  {/if}

  {#if loadError}
    <div class="v-card il-empty err">
      <p>{t(loadError)}</p>
      <button type="button" class="v-btn-ghost" onclick={loadLists}>{t('Retry')}</button>
    </div>
  {:else if loading && lists.length === 0}
    <div class="v-card il-empty">
      <p>{t('Loading import lists…')}</p>
    </div>
  {:else if lists.length === 0}
    <div class="v-card il-empty">
      <Rss size={24} />
      <p>{t('No external watchlists connected yet. Pick IMDb, Letterboxd, or a custom HTTPS feed above to keep your requests synced automatically.')}</p>
    </div>
  {:else}
    <div class="il-list">
      {#each lists as item (item.id)}
        <article class="v-card il-row" class:disabled={!item.enabled}>
          <div class="il-row-main">
            <div class="il-title-line">
              <strong>{item.name}</strong>
              <span class="il-badge">{kindBadgeLabel(item.kind)}</span>
              <span class="il-badge">{item.media_type === 'tv' ? t('TV Series') : t('Movies')}</span>
              {#if item.auto_approve || item.auto_grab}
                <span class="il-badge accent">{t('Auto-Approve')}</span>
              {:else}
                <span class="il-badge">{t('Pending Review')}</span>
              {/if}
              {#if !item.enabled}
                <span class="il-badge muted">{t('Paused')}</span>
              {/if}
            </div>

            <div class="il-url">{item.url}</div>

            <div class="il-meta">
              <span>{tf('Up to {max} per sync · every {min} min', { max: item.max_per_sync, min: item.sync_interval_min })}</span>
              {#if item.last_synced_at}
                <span class="il-ok">
                  <CheckCircle2 size={13} />
                  {tf('Last synced {when} (+{added})', {
                    when: item.last_synced_at.replace('T', ' ').replace('Z', ' UTC'),
                    added: item.last_added_count || 0,
                  })}
                </span>
              {/if}
            </div>

            {#if item.last_error}
              <div class="il-row-err">
                <AlertTriangle size={13} />
                <span>{item.last_error}</span>
              </div>
            {/if}
          </div>

          {#if isOwner}
            <div class="il-row-actions">
              <button
                type="button"
                class="v-btn-ghost il-act"
                disabled={Boolean(syncingMap[item.id])}
                onclick={() => syncNow(item)}
              >
                <RefreshCw size={14} class={syncingMap[item.id] ? 'spin' : ''} />
                {syncingMap[item.id] ? t('Syncing…') : t('Sync Now')}
              </button>
              <button
                type="button"
                class="v-btn-ghost il-act"
                disabled={Boolean(togglingMap[item.id])}
                onclick={() => toggleEnabled(item)}
              >
                {item.enabled ? t('Pause') : t('Resume')}
              </button>
              <button
                type="button"
                class="v-btn-ghost il-act"
                aria-label={t('Edit')}
                onclick={() => openEditForm(item)}
              >
                <Pencil size={14} />
              </button>
              <button
                type="button"
                class="v-btn-ghost il-act danger"
                aria-label={t('Remove')}
                onclick={() => removeList(item)}
              >
                <Trash2 size={14} />
              </button>
            </div>
          {/if}
        </article>
      {/each}
    </div>
  {/if}
</section>

<style>
  .il-wrap {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .il-preset-strip {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .il-preset-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.81rem;
    height: 34px;
    padding: 0 12px;
  }
  .il-form {
    padding: 18px 20px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .il-form-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .il-form-head h3 {
    margin: 0;
    font-size: 1rem;
    color: #f8fafc;
  }
  .il-preset-tabs {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }
  .il-tab {
    padding: 5px 11px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    font-size: 0.77rem;
    cursor: pointer;
  }
  .il-tab.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.55);
    color: #ffffff;
  }
  .il-hint {
    margin: 0;
    font-size: 0.83rem;
    color: #94a3b8;
    line-height: 1.48;
  }
  .il-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
  }
  .il-span-2 {
    grid-column: span 2;
  }
  .il-field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .il-field label {
    font-size: 0.8rem;
    font-weight: 600;
    color: #cbd5e1;
  }
  .il-field input[type='text'],
  .il-field input[type='url'],
  .il-field input[type='number'],
  .il-field select {
    height: 38px;
    padding: 0 11px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.75);
    color: #f8fafc;
    font-size: 0.86rem;
  }
  .il-subhint {
    font-size: 0.75rem;
    color: #64748b;
  }
  .il-checks {
    justify-content: center;
    gap: 8px;
  }
  .il-check-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 0.83rem;
    color: #e2e8f0;
    cursor: pointer;
  }
  .il-err {
    margin: 0;
    padding: 9px 12px;
    border-radius: 9px;
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(248, 113, 113, 0.36);
    color: #fecaca;
    font-size: 0.82rem;
  }
  .il-form-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
  }
  .il-empty {
    padding: 24px;
    text-align: center;
    color: #94a3b8;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 10px;
    font-size: 0.88rem;
  }
  .il-list {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .il-row {
    padding: 14px 16px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
  }
  .il-row.disabled {
    opacity: 0.72;
  }
  .il-row-main {
    display: flex;
    flex-direction: column;
    gap: 5px;
    min-width: 240px;
    flex: 1;
  }
  .il-title-line {
    display: flex;
    align-items: center;
    gap: 7px;
    flex-wrap: wrap;
    color: #f8fafc;
  }
  .il-badge {
    padding: 2px 8px;
    border-radius: 999px;
    font-size: 0.71rem;
    font-weight: 600;
    background: rgba(30, 41, 59, 0.85);
    border: 1px solid rgba(148, 163, 184, 0.22);
    color: #cbd5e1;
  }
  .il-badge.accent {
    background: rgba(16, 185, 129, 0.16);
    border-color: rgba(52, 211, 153, 0.4);
    color: #6ee7b7;
  }
  .il-badge.muted {
    color: #94a3b8;
  }
  .il-url {
    font-size: 0.79rem;
    color: #94a3b8;
    word-break: break-all;
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  }
  .il-meta {
    display: flex;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
    font-size: 0.77rem;
    color: #64748b;
  }
  .il-ok {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    color: #6ee7b7;
  }
  .il-row-err {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin-top: 2px;
    font-size: 0.78rem;
    color: #fca5a5;
  }
  .il-row-actions {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .il-act {
    height: 33px;
    padding: 0 10px;
    font-size: 0.79rem;
    display: inline-flex;
    align-items: center;
    gap: 5px;
  }
  .il-act.danger:hover {
    border-color: rgba(248, 113, 113, 0.5);
    color: #fca5a5;
  }
  @media (max-width: 640px) {
    .il-grid {
      grid-template-columns: 1fr;
    }
    .il-span-2 {
      grid-column: span 1;
    }
  }
  @media (pointer: coarse) {
    .il-tab { min-height: 40px; }
    .il-act { min-width: 40px; min-height: 40px; justify-content: center; }
  }
</style>
