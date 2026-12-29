<script>
  import { onDestroy } from 'svelte';
  import { portal } from '../lib/portal.js';
  import { t, tf, getLang, fmtNum } from '../lib/i18n.svelte.js';
  import {
    X, Star, Play, Plus, Inbox, Check, Film, Tv, Search, RefreshCw, Wrench
  } from '@lucide/svelte';
  import { discovery } from '../lib/stores/discovery.svelte.js';
  import { library } from '../lib/stores/library.svelte.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    person = null,
    canAdd = true,
    requestedKeys = {},
    setupAction = null,
    onSetup,
    onClose,
    onCloseAll,
    onSelectItem,
    onAdd,
    onRequest,
  } = $props();

  let details = $state(null);
  let loading = $state(false);
  let loadError = $state('');
  let filterTab = $state('all'); // 'all' | 'owned'
  let searchQuery = $state('');
  let bioExpanded = $state(false);
  let actionBusyKey = $state('');
  let fetchAbort = null;
  let fetchSeq = 0;

  const playerEnabled = $derived(session.profile.module_web_player !== false);

  function personInitials(name) {
    const parts = String(name || '').trim().split(/\s+/).filter(Boolean);
    if (parts.length === 0) return '?';
    if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
    return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
  }

  function creditKey(cr) {
    if (!cr) return '';
    return `${cr.media_type === 'tv' ? 'tv' : 'movie'}:${cr.tmdb_id}`;
  }

  function localLibraryHit(cr) {
    if (!cr || !(cr.tmdb_id > 0)) return null;
    const list = cr.media_type === 'tv' ? library.tv.items : library.movies.items;
    return list.find((x) => x?.tmdb_id > 0 && x.tmdb_id === cr.tmdb_id) || null;
  }

  function localHitHasFiles(cr, hit) {
    if (!hit) return false;
    if (cr?.media_type === 'tv') {
      return (hit.available_count || 0) > 0 || (hit.episodes || []).some((ep) => ep.status === 'available' || Boolean(ep.file_path));
    }
    return (hit.slots || []).some((sl) => sl.status === 'available' || Boolean(sl.file_path));
  }

  function isOwnedOnServer(cr) {
    if (!cr) return false;
    const k = creditKey(cr);
    if (cr.playable || cr.title_id > 0 || cr.request_status === 'in_library') return true;
    if (details?.owned_keys?.[k]) return true;
    if (requestedKeys?.[k] === 'in_library' || discovery.inLibrary(cr)) return true;
    return Boolean(localLibraryHit(cr));
  }

  function resolvedTitleId(cr) {
    if (cr?.title_id > 0) return cr.title_id;
    const hit = localLibraryHit(cr);
    return hit?.id > 0 ? hit.id : 0;
  }

  function canWatchCredit(cr) {
    if (!playerEnabled || !cr) return false;
    if (cr.playable && resolvedTitleId(cr) > 0) return true;
    const hit = localLibraryHit(cr);
    return Boolean(hit?.id > 0 && localHitHasFiles(cr, hit));
  }

  function isRequestedCredit(cr) {
    if (!cr) return false;
    if (isOwnedOnServer(cr)) return true;
    if (cr.request_status === 'pending' || cr.request_status === 'approved') return true;
    const k = creditKey(cr);
    return Boolean(k && (requestedKeys?.[k] || discovery.isRequested(cr)));
  }

  async function fetchPerson(personId) {
    if (fetchAbort) fetchAbort.abort();
    const ctrl = new AbortController();
    fetchAbort = ctrl;
    const seq = ++fetchSeq;
    loading = true;
    loadError = '';
    try {
      const res = await fetch(`/api/v1/discover/person/${personId}?lang=${encodeURIComponent(getLang())}`, {
        signal: ctrl.signal,
      });
      if (seq !== fetchSeq) return;
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        loadError = body.detail || `${t('Unable to load filmography')} (HTTP ${res.status}).`;
        return;
      }
      const data = await res.json();
      if (seq === fetchSeq) {
        details = data;
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && seq === fetchSeq) {
        loadError = t('Network error loading filmography.');
      }
    } finally {
      if (seq === fetchSeq) loading = false;
    }
  }

  $effect(() => {
    const pid = person?.id;
    filterTab = 'all';
    searchQuery = '';
    bioExpanded = false;
    details = null;
    loadError = '';
    if (!pid) {
      if (fetchAbort) fetchAbort.abort();
      loading = false;
      return;
    }
    fetchPerson(pid);
  });

  onDestroy(() => {
    if (fetchAbort) fetchAbort.abort();
  });

  const allCredits = $derived(Array.isArray(details?.credits) ? details.credits : []);
  const ownedCredits = $derived(allCredits.filter((cr) => isOwnedOnServer(cr)));

  const visibleCredits = $derived.by(() => {
    const base = filterTab === 'owned' ? ownedCredits : allCredits;
    const q = searchQuery.trim().toLowerCase();
    if (!q) return base;
    return base.filter((cr) => {
      const titleHit = String(cr.title || '').toLowerCase().includes(q);
      const roleHit = String(cr.reason || cr.role || '').toLowerCase().includes(q);
      const yearHit = cr.year ? String(cr.year).includes(q) : false;
      return titleHit || roleHit || yearHit;
    });
  });

  function watchCredit(cr) {
    const tid = resolvedTitleId(cr);
    if (!tid) return;
    const mt = cr.media_type === 'tv' ? 'tv' : 'movie';
    if (onCloseAll) onCloseAll();
    else onClose?.();
    router.navigate('media-player', { title_id: String(tid), media_type: mt });
  }

  async function quickAction(cr, kind) {
    const key = creditKey(cr);
    if (!key || actionBusyKey) return;
    actionBusyKey = key;
    try {
      if (kind === 'add') {
        await onAdd?.(cr);
      } else {
        await onRequest?.(cr);
      }
    } finally {
      actionBusyKey = '';
    }
  }

  function inspectCredit(cr) {
    onSelectItem?.(cr);
  }

  function onKeydown(e) {
    if (e.key === 'Escape' && person) {
      e.stopPropagation();
      onClose?.();
    }
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if person}
  {@const displayName = details?.name || person.name || t('Cast & Crew')}
  {@const displayPhoto = details?.profile_url || person.profile_url || ''}
  {@const bio = String(details?.biography || '').trim()}
  <div
    class="pfm-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
  >
    <div class="pfm-modal" role="dialog" aria-modal="true" aria-label={displayName}>
      <div class="pfm-head">
        <div class="pfm-avatar">
          {#if displayPhoto}
            <img src={displayPhoto} alt={displayName} />
          {:else}
            <span>{personInitials(displayName)}</span>
          {/if}
        </div>
        <div class="pfm-bio-col">
          <div class="pfm-pills">
            {#if details?.department || person.role}
              <span class="v-pill gold">{details?.department || person.role}</span>
            {/if}
            {#if details?.birthday}
              <span class="v-pill tnum">{details.birthday}</span>
            {/if}
            {#if details?.place_of_birth}
              <span class="v-pill">{details.place_of_birth}</span>
            {/if}
          </div>
          <h2>{displayName}</h2>
          {#if bio}
            <p class="pfm-bio" class:clamped={!bioExpanded && bio.length > 320}>{bio}</p>
            {#if bio.length > 320}
              <button
                type="button"
                class="pfm-bio-more"
                aria-expanded={bioExpanded}
                onclick={() => (bioExpanded = !bioExpanded)}
              >
                {bioExpanded ? t('Show less') : t('Read full biography')}
              </button>
            {/if}
          {:else if !loading && !loadError}
            <p class="pfm-bio muted">{t('Explore movies and TV series featuring this creator.')}</p>
          {/if}
        </div>
        <button type="button" class="pfm-close" onclick={() => onClose?.()} aria-label={t('Close')}>
          <X size={18} />
        </button>
      </div>

      <div class="pfm-toolbar">
        <div class="pfm-tabs" role="group" aria-label={t('Filter filmography')}>
          <button
            type="button"
            class="pfm-tab"
            class:active={filterTab === 'owned'}
            aria-pressed={filterTab === 'owned'}
            onclick={() => (filterTab = 'owned')}
          >
            <Play size={12} fill="currentColor" />
            {t('On This Server — Watch Now')}
            <span class="tnum">({ownedCredits.length})</span>
          </button>
          <button
            type="button"
            class="pfm-tab"
            class:active={filterTab === 'all'}
            aria-pressed={filterTab === 'all'}
            onclick={() => (filterTab = 'all')}
          >
            {t('All Credits — Request / Details')}
            <span class="tnum">({allCredits.length})</span>
          </button>
        </div>

        <div class="pfm-search">
          <Search size={14} class="pfm-s-ic" />
          <input
            id="person-film-search"
            name="person_film_search"
            type="search"
            class="pfm-s-in"
            placeholder={t('Filter credits…')}
            aria-label={t('Filter credits')}
            bind:value={searchQuery}
          />
          {#if searchQuery}
            <button type="button" class="pfm-s-clr" aria-label={t('Clear search')} onclick={() => (searchQuery = '')}>
              <X size={13} />
            </button>
          {/if}
        </div>
      </div>

      <div class="pfm-body">
        {#if loadError}
          <div class="pfm-err" role="alert">
            <span>{loadError}</span>
            <button type="button" class="v-btn-ghost xs-b" onclick={() => fetchPerson(person.id)}>
              <RefreshCw size={13} /> {t('Retry')}
            </button>
          </div>
        {:else if loading && allCredits.length === 0}
          <p class="pfm-empty" role="status">{t('Loading filmography…')}</p>
        {:else if visibleCredits.length === 0}
          <div class="pfm-empty-box">
            <p class="pfm-empty">
              {filterTab === 'owned' && allCredits.length > 0
                ? t('None of these credits are on this server yet. Switch to All Credits to request or add one.')
                : searchQuery.trim()
                  ? t('No credits match your filter.')
                  : t('No filmography titles found.')}
            </p>
            {#if filterTab === 'owned' && allCredits.length > 0}
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (filterTab = 'all')}>
                {tf('Show All Credits ({n})', { n: allCredits.length })}
              </button>
            {/if}
          </div>
        {:else}
          <div class="pfm-grid">
            {#each visibleCredits as cr (`${cr.media_type}:${cr.tmdb_id}`)}
              {@const playableNow = canWatchCredit(cr)}
              {@const owned = isOwnedOnServer(cr)}
              {@const reqd = isRequestedCredit(cr)}
              {@const busy = actionBusyKey === creditKey(cr)}
              <div class="pfm-card" class:is-owned={owned}>
                <button
                  type="button"
                  class="pfm-poster-btn"
                  aria-label={`${t('Details')}: ${cr.title}`}
                  onclick={() => inspectCredit(cr)}
                >
                  {#if cr.poster_url}
                    <img src={cr.poster_url} alt={cr.title} loading="lazy" decoding="async" />
                  {:else}
                    <div class="pfm-poster-ph">
                      {#if cr.media_type === 'tv'}<Tv size={22} />{:else}<Film size={22} />{/if}
                      <span>{cr.title}</span>
                    </div>
                  {/if}
                  <span class="pfm-type" class:tv={cr.media_type === 'tv'}>
                    {cr.media_type === 'tv' ? t('TV') : t('MOVIE')}
                  </span>
                  {#if playableNow}
                    <span class="pfm-badge ready">{t('Ready')}</span>
                  {:else if owned}
                    <span class="pfm-badge owned">{t('In Library')}</span>
                  {:else if reqd}
                    <span class="pfm-badge req">{t('Requested')}</span>
                  {/if}
                </button>

                <div class="pfm-meta">
                  <strong title={cr.title}>{cr.title}</strong>
                  <span class="pfm-sub tnum">
                    {cr.year || '—'}
                    {#if cr.rating > 0}
                      <span class="pfm-star"><Star size={10} fill="currentColor" /> {fmtNum(cr.rating, 1)}</span>
                    {/if}
                  </span>
                  {#if cr.reason}
                    <span class="pfm-role" title={cr.reason}>{cr.reason}</span>
                  {/if}

                  <div class="pfm-acts">
                    {#if setupAction && !playableNow}
                      <button
                        type="button"
                        class="pfm-act indigo"
                        onclick={() => { onCloseAll?.(); onSetup?.(setupAction.route); }}
                      >
                        <Wrench size={12} /> {t(setupAction.label)}
                      </button>
                    {:else if playableNow}
                      <button type="button" class="pfm-act watch" onclick={() => watchCredit(cr)}>
                        <Play size={12} fill="currentColor" /> {t('Watch Now')}
                      </button>
                    {:else if canAdd && !owned}
                      <button
                        type="button"
                        class="pfm-act indigo"
                        disabled={busy}
                        onclick={() => quickAction(cr, 'add')}
                      >
                        <Plus size={12} /> {t('Add')}
                      </button>
                      <button type="button" class="pfm-act ghost" onclick={() => inspectCredit(cr)}>
                        {t('Details')}
                      </button>
                    {:else if !owned && !reqd}
                      <button
                        type="button"
                        class="pfm-act amber"
                        disabled={busy}
                        onclick={() => quickAction(cr, 'request')}
                      >
                        <Inbox size={12} /> {t('Request')}
                      </button>
                      <button type="button" class="pfm-act ghost" onclick={() => inspectCredit(cr)}>
                        {t('Details')}
                      </button>
                    {:else}
                      <button type="button" class="pfm-act ghost" onclick={() => inspectCredit(cr)}>
                        {#if owned}<Check size={12} /> {t('In Library')}{:else}{t('Details')}{/if}
                      </button>
                    {/if}
                  </div>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .pfm-backdrop {
    position: fixed; inset: 0; z-index: 230;
    background: rgba(6, 10, 19, 0.84);
    backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    display: grid; place-items: center; padding: 20px;
    animation: vFadeRise 0.16s ease;
  }
  .pfm-modal {
    width: 100%; max-width: 840px; max-height: calc(100dvh - 40px);
    display: flex; flex-direction: column;
    border-radius: 18px;
    background: #111827; border: 1px solid rgba(99, 102, 241, 0.3);
    box-shadow: 0 26px 70px rgba(0, 0, 0, 0.72);
    overflow: hidden;
  }
  .pfm-head {
    display: flex; align-items: flex-start; gap: 16px;
    padding: 20px 22px 16px;
    background: linear-gradient(180deg, rgba(30, 41, 59, 0.75) 0%, rgba(17, 24, 39, 0.95) 100%);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .pfm-avatar {
    width: 82px; height: 102px; border-radius: 12px; overflow: hidden; flex-shrink: 0;
    background: linear-gradient(155deg, #1e293b, #0f172a);
    border: 1px solid rgba(129, 140, 248, 0.35);
    display: grid; place-items: center;
    color: #c7d2fe; font-size: 1.15rem; font-weight: 800;
  }
  .pfm-avatar img { width: 100%; height: 100%; object-fit: cover; object-position: center 18%; display: block; }
  .pfm-bio-col { flex: 1; min-width: 0; }
  .pfm-pills { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 6px; }
  .pfm-bio-col h2 { margin: 0; font-size: 1.32rem; font-weight: 800; color: #f8fafc; }
  .pfm-bio { margin: 7px 0 0; font-size: 0.82rem; line-height: 1.5; color: #cbd5e1; }
  .pfm-bio.muted { color: #94a3b8; }
  .pfm-bio.clamped {
    display: -webkit-box;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .pfm-bio-more {
    margin-top: 4px; padding: 0; border: none; background: transparent;
    color: #a5b4fc; font-size: 0.76rem; font-weight: 700; cursor: pointer;
  }
  .pfm-bio-more:hover { color: #e0e7ff; text-decoration: underline; }
  .pfm-close {
    width: 34px; height: 34px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid rgba(255, 255, 255, 0.14);
    background: rgba(15, 23, 42, 0.78); color: #e2e8f0;
    display: grid; place-items: center; cursor: pointer;
  }
  .pfm-close:hover { border-color: #818cf8; color: #fff; }

  .pfm-toolbar {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 11px 22px;
    background: rgba(15, 23, 42, 0.72);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .pfm-tabs { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .pfm-tab {
    display: inline-flex; align-items: center; gap: 6px;
    height: 32px; padding: 0 12px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.85); color: #cbd5e1;
    font-size: 0.78rem; font-weight: 700; cursor: pointer;
  }
  .pfm-tab:hover { border-color: rgba(129, 140, 248, 0.48); color: #fff; }
  .pfm-tab.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }

  .pfm-search { position: relative; width: 210px; }
  :global(.pfm-s-ic) {
    position: absolute; left: 10px; top: 50%; transform: translateY(-50%);
    color: #64748b; pointer-events: none;
  }
  .pfm-s-in {
    width: 100%; height: 32px; padding: 0 28px 0 30px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.85); color: #f8fafc; font-size: 0.79rem;
  }
  .pfm-s-in:focus { outline: none; border-color: #6366f1; }
  .pfm-s-in::-webkit-search-cancel-button { -webkit-appearance: none; appearance: none; display: none; }
  .pfm-s-clr {
    position: absolute; right: 4px; top: 50%; transform: translateY(-50%);
    width: 24px; height: 24px; border: none; background: transparent;
    color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }

  .pfm-body { padding: 18px 22px 22px; overflow-y: auto; flex: 1; min-height: 180px; }
  .pfm-err {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.83rem;
  }
  .pfm-empty-box { display: flex; flex-direction: column; align-items: flex-start; gap: 10px; }
  .pfm-empty { margin: 4px 0; font-size: 0.85rem; color: #94a3b8; }

  .pfm-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(148px, 1fr));
    gap: 14px;
  }
  .pfm-card {
    display: flex; flex-direction: column;
    border-radius: 11px; overflow: hidden;
    background: rgba(15, 23, 42, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.14);
    transition: border-color 0.16s ease, transform 0.16s ease;
  }
  .pfm-card.is-owned { border-color: rgba(16, 185, 129, 0.38); }
  .pfm-card:hover { border-color: rgba(129, 140, 248, 0.5); transform: translateY(-2px); }

  .pfm-poster-btn {
    position: relative; width: 100%; aspect-ratio: 2 / 3;
    padding: 0; border: none; background: #1e293b; cursor: pointer; overflow: hidden;
    display: block;
  }
  .pfm-poster-btn img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .pfm-poster-ph {
    width: 100%; height: 100%; display: flex; flex-direction: column;
    align-items: center; justify-content: center; gap: 6px; padding: 10px;
    color: #94a3b8; font-size: 0.75rem; font-weight: 600; text-align: center;
  }
  .pfm-type {
    position: absolute; top: 7px; left: 7px;
    padding: 2px 6px; border-radius: 5px;
    background: rgba(15, 23, 42, 0.84); color: #fbbf24;
    font-size: 0.6rem; font-weight: 800;
  }
  .pfm-type.tv { color: #a5b4fc; }
  .pfm-badge {
    position: absolute; top: 7px; right: 7px;
    padding: 2px 7px; border-radius: 5px;
    font-size: 0.6rem; font-weight: 800; text-transform: uppercase;
  }
  .pfm-badge.ready { background: rgba(16, 185, 129, 0.92); color: #052e16; }
  .pfm-badge.owned { background: rgba(16, 185, 129, 0.25); border: 1px solid rgba(52, 211, 153, 0.5); color: #6ee7b7; }
  .pfm-badge.req { background: rgba(245, 158, 11, 0.25); border: 1px solid rgba(251, 191, 36, 0.5); color: #fde68a; }

  .pfm-meta {
    padding: 9px 10px 10px;
    display: flex; flex-direction: column; gap: 3px; flex: 1;
  }
  .pfm-meta strong {
    font-size: 0.8rem; color: #f8fafc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .pfm-sub {
    display: flex; align-items: center; justify-content: space-between;
    font-size: 0.72rem; color: #94a3b8;
  }
  .pfm-star { display: inline-flex; align-items: center; gap: 3px; color: #fbbf24; font-weight: 700; }
  .pfm-role {
    font-size: 0.69rem; color: #a5b4fc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .pfm-acts {
    display: flex; gap: 5px; margin-top: auto; padding-top: 7px;
  }
  .pfm-act {
    flex: 1; height: 27px; padding: 0 7px; border-radius: 7px;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    font-size: 0.71rem; font-weight: 700; cursor: pointer; border: 1px solid transparent;
  }
  .pfm-act:disabled { opacity: 0.55; cursor: not-allowed; }
  .pfm-act.watch {
    background: linear-gradient(135deg, #10b981, #34d399);
    color: #052e16;
  }
  .pfm-act.amber {
    background: var(--amber-gradient);
    color: #0f172a;
  }
  .pfm-act.indigo {
    background: rgba(99, 102, 241, 0.25);
    border-color: rgba(129, 140, 248, 0.45);
    color: #e0e7ff;
  }
  .pfm-act.ghost {
    background: rgba(30, 41, 59, 0.75);
    border-color: rgba(148, 163, 184, 0.22);
    color: #cbd5e1;
  }
  .pfm-act.ghost:hover { border-color: rgba(129, 140, 248, 0.5); color: #fff; }

  @media (max-width: 640px) {
    .pfm-backdrop { padding: 8px; }
    .pfm-modal { max-height: calc(100dvh - 16px); }
    .pfm-head { padding: 14px 15px; gap: 12px; }
    .pfm-avatar { width: 64px; height: 80px; }
    .pfm-toolbar { padding: 10px 15px; }
    .pfm-search { width: 100%; }
    .pfm-body { padding: 14px 15px 18px; }
    .pfm-grid { grid-template-columns: repeat(auto-fill, minmax(132px, 1fr)); gap: 10px; }
  }
</style>
