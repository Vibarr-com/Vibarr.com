<script>
  import EmptyState from './EmptyState.svelte';
  import { ArrowLeft, Ban, EyeOff, Search, RotateCcw } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';

  let { scope = 'global', items = [], onBack, onRefresh, onNotice } = $props();

  let searchText = $state('');
  let typeFilter = $state('all');
  let visibleLimit = $state(60);

  $effect(() => {
    void scope;
    void searchText;
    void typeFilter;
    visibleLimit = 60;
  });

  const scopeItems = $derived((items || []).filter((it) => it.scope === scope));
  const filtered = $derived(
    scopeItems.filter((it) => {
      if (typeFilter !== 'all' && it.media_type !== typeFilter) return false;
      const q = searchText.trim().toLowerCase();
      if (q && !(it.title || '').toLowerCase().includes(q)) return false;
      return true;
    })
  );
  const visible = $derived(filtered.slice(0, visibleLimit));

  let removingId = $state(0);

  async function removeEntry(entry) {
    if (removingId) return;
    removingId = entry.id;
    try {
      const res = await fetch(`/api/v1/blacklist/${entry.id}`, { method: 'DELETE' }).catch(() => null);
      if (!res?.ok) {
        const d = await res?.json().catch(() => ({}));
        onNotice?.(d?.detail || t('Could not remove the entry from the blacklist.'));
        return;
      }
      onNotice?.(`${t(scope === 'global' ? 'Restored from the global blacklist:' : 'Restored from your personal blacklist:')} “${entry.title}”`);
      await onRefresh?.();
    } finally {
      removingId = 0;
    }
  }
</script>

<div class="crumb-bar">
  <div class="crumb-left">
    <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> {t('Back')}</button>
    <span class="crumb-path">
      {#if scope === 'global'}<Ban size={14} class="c-ic" />{:else}<EyeOff size={14} class="c-ic" />{/if}
      {t('Requests')} <span class="c-sep">›</span> <strong>{scope === 'global' ? t('Hidden for Everyone') : t('My Hidden Titles')}</strong>
    </span>
  </div>
  <span class="v-pill tnum">{filtered.length} {t('Hidden')}</span>
</div>

<div class="bl-controls">
  <div class="bl-search-wrap">
    <Search size={15} class="bl-s-ic" />
    <input id="blacklistview-input-1" name="blacklistview_input_1"  class="v-input bl-s-in" type="search" aria-label={scope === 'global' ? t('Search global blacklist…') : t('Search personal blacklist…')} placeholder={scope === 'global' ? t('Search global blacklist…') : t('Search personal blacklist…')} bind:value={searchText} />
  </div>
  <select id="blacklistview-select-2" name="blacklistview_select_2" class="v-input bl-type" aria-label={t('Filter by type')} bind:value={typeFilter}>
    <option value="all">{t('All Types')}</option>
    <option value="movie">{t('Movies Only')}</option>
    <option value="tv">{t('TV Shows Only')}</option>
  </select>
</div>

{#if filtered.length === 0}
  {#if scopeItems.length > 0}
    <EmptyState icon={scope === 'global' ? Ban : EyeOff} title={t('No Matching Blacklisted Media')} text={t('No blacklisted titles match your current search or type filter.')}>
      <button type="button" class="v-btn-ghost" onclick={() => { searchText = ''; typeFilter = 'all'; }}>
        {t('Clear Filters')}
      </button>
    </EmptyState>
  {:else}
    <EmptyState
      icon={scope === 'global' ? Ban : EyeOff}
      title={t('No Blacklisted Media')}
      text={scope === 'global'
        ? t('The global title blacklist is empty. Globally blacklisted titles are hidden from Smart Hunt and cannot be requested. To manage blocked bad releases, open Activity → Blocklist.')
        : t('Your personal blacklist is empty. Click any poster in Smart Hunt or Discover to hide titles you are not interested in.')}
    />
  {/if}
{:else}
  <div class="bl-grid">
    {#each visible as entry (entry.id)}
      <article class="v-card bl-card">
        {#if entry.poster_url}
          <img class="bl-poster" src={entry.poster_url} alt={entry.title} loading="lazy" decoding="async" />
        {/if}
        <div class="bl-meta">
          <span class="v-pill" class:amber={entry.media_type === 'movie'} class:gold={entry.media_type === 'tv'}>{entry.media_type === 'tv' ? t('TV') : t('Movie')}</span>
          <h4>{entry.title}</h4>
          <span class="bl-yr tnum">{entry.year || '—'}</span>
          <button
            type="button"
            class="v-btn-ghost bl-restore"
            disabled={Boolean(removingId)}
            aria-label={`${t('Restore')} ${entry.title || ''}`.trim()}
            onclick={() => removeEntry(entry)}
          >
            <RotateCcw size={13} /> {t('Restore')}
          </button>
        </div>
      </article>
    {/each}
  </div>
  {#if filtered.length > visibleLimit}
    <div class="bl-more-row">
      <span class="tnum bl-more-meta">{t('Showing')} {visible.length} / {filtered.length}</span>
      <button type="button" class="v-btn-ghost" onclick={() => (visibleLimit += 60)}>{t('Load 60 more')}</button>
      {#if filtered.length - visibleLimit <= 300}
        <button type="button" class="v-btn-ghost" onclick={() => (visibleLimit = filtered.length)}>{t('Show all')}</button>
      {/if}
    </div>
  {/if}
{/if}

<style>
  .crumb-bar { margin-bottom: 18px; }

  .bl-controls { display: flex; gap: 12px; flex-wrap: wrap; margin-bottom: 22px; }
  .bl-search-wrap { position: relative; flex: 1; min-width: 240px; display: flex; align-items: center; }
  :global(.bl-s-ic) { position: absolute; left: 13px; color: var(--dim); pointer-events: none; }
  .bl-s-in { padding-left: 36px; }
  .bl-type { width: 175px; }


  .bl-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 16px; }
  .bl-card { display: flex; gap: 14px; padding: 14px; align-items: center; }
  .bl-poster { width: 68px; height: 102px; border-radius: 8px; object-fit: cover; flex-shrink: 0; }
  .bl-meta { display: flex; flex-direction: column; gap: 5px; min-width: 0; flex: 1; }
  .bl-meta h4 { margin: 2px 0 0; font-size: 0.94rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .bl-yr { font-size: 0.78rem; color: var(--muted); }
  .bl-restore { margin-top: 6px; height: 32px; font-size: 0.78rem; align-self: flex-start; }
  .bl-more-row { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; margin-top: 18px; }
  .bl-more-meta { font-size: 0.82rem; color: var(--muted); }
  @media (max-width: 720px) {
    .crumb-bar { flex-wrap: wrap; gap: 8px; }
    .bl-controls { flex-direction: column; }
    .bl-type { width: 100%; }
  }
</style>
