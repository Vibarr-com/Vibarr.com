<script>
  import { t, tf } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';
  import { onMount, tick } from 'svelte';
  import {
    ArrowLeft, Trophy, Plus, X, Search, Download, Trash2,
    Calendar, AlertTriangle, CheckCircle2, Sparkles, Save
  } from '@lucide/svelte';

  let { user = null, indexers = [], profiles = [], onBack, onOpenIndexers, onRefresh, onNotice } = $props();

  let events = $state([]);
  let loading = $state(true);
  let showAdd = $state(false);
  let saving = $state(false);
  let savingOverride = $state(false);
  let deletingId = $state(0);
  let selected = $state(null);
  let searching = $state(false);
  let grabbingId = $state(0);
  let editOverride = $state('');
  let filterText = $state('');
  let openSeq = 0;
  let loadSeq = 0;
  let closeDrawerBtn = $state(null);

  let sport = $state('football');
  let league = $state('NFL');
  let eventDate = $state(new Date().toISOString().slice(0, 10));
  let participants = $state('');
  let roundLabel = $state('');
  let searchQuery = $state('');
  let profileId = $state('any');

  let isOwner = $derived(user?.role === 'owner');
  let filteredEvents = $derived(
    events.filter((ev) => {
      const q = filterText.trim().toLowerCase();
      if (!q) return true;
      return (
        ev.title.toLowerCase().includes(q) ||
        ev.league.toLowerCase().includes(q) ||
        ev.sport.toLowerCase().includes(q) ||
        ev.round_label.toLowerCase().includes(q)
      );
    })
  );

  const sportOptions = [
    { value: 'football', label: 'Football (NFL / College)' },
    { value: 'f1', label: 'Formula 1' },
    { value: 'mma', label: 'MMA / UFC' },
    { value: 'soccer', label: 'Soccer / Football' },
    { value: 'basketball', label: 'Basketball (NBA)' },
    { value: 'boxing', label: 'Boxing' },
    { value: 'hockey', label: 'Hockey (NHL)' },
    { value: 'baseball', label: 'Baseball (MLB)' },
    { value: 'motorsport', label: 'Motorsport (MotoGP / NASCAR)' },
    { value: 'ppv', label: 'PPV / Special Event' },
    { value: 'other', label: 'Other Sport' },
  ];

  const leaguePresets = [
    { sport: 'football', league: 'NFL', round: 'Week 14' },
    { sport: 'f1', league: 'Formula 1', round: 'Round 21' },
    { sport: 'mma', league: 'UFC', round: 'UFC 310' },
    { sport: 'soccer', league: 'Premier League', round: 'Matchday 15' },
    { sport: 'basketball', league: 'NBA', round: 'Regular Season' },
  ];

  function applyPreset(p) {
    sport = p.sport;
    league = p.league;
    if (!roundLabel) roundLabel = p.round;
  }

  async function loadEvents(silent = false) {
    const seq = ++loadSeq;
    if (!silent) loading = true;
    try {
      const res = await fetch('/api/v1/sports-events');
      const data = await res.json().catch(() => null);
      if (seq !== loadSeq) return;
      if (res.ok && Array.isArray(data)) {
        events = data;
      } else if (!res.ok) {
        onNotice?.(data?.detail || t('Could not load sports events.'));
      }
    } catch {
      if (seq === loadSeq) onNotice?.(t('Network error loading sports events.'));
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  function closeEvent() {
    openSeq++;
    selected = null;
  }

  async function openEvent(id, focusClose = true, preserveOverride = false) {
    const seq = ++openSeq;
    try {
      const res = await fetch(`/api/v1/sports-events/${id}`);
      if (seq !== openSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (seq !== openSeq) return;
        selected = data;
        if (!preserveOverride) {
          editOverride = data.search_query || '';
        }
        if (focusClose) {
          await tick();
          closeDrawerBtn?.focus();
        }
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not load event details.'));
      }
    } catch {
      if (seq === openSeq) onNotice?.(t('Network error loading event details.'));
    }
  }

  async function createEvent(e) {
    e.preventDefault();
    if (saving) return;
    saving = true;
    try {
      const res = await fetch('/api/v1/sports-events', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          sport,
          league,
          event_date: eventDate,
          participants,
          round_label: roundLabel,
          search_query: searchQuery,
          profile_id: profileId,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        participants = '';
        roundLabel = '';
        searchQuery = '';
        showAdd = false;
        onNotice?.(tf('Added event “{title}”.', { title: data.title }));
        const createOpenSeq = ++openSeq;
        await loadEvents(true);
        await onRefresh?.();
        if (createOpenSeq === openSeq) {
          selected = data;
          editOverride = data.search_query || '';
        }
      } else {
        onNotice?.(data.detail || t('Could not add event.'));
      }
    } catch {
      onNotice?.(t('Network error adding event.'));
    } finally {
      saving = false;
    }
  }

  async function saveOverride() {
    const targetId = selected?.id;
    if (!targetId || savingOverride) return;
    savingOverride = true;
    try {
      const res = await fetch(`/api/v1/sports-events/${targetId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ search_query: editOverride }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        if (selected?.id === targetId) selected = data;
        onNotice?.(t('Updated search query override.'));
        await loadEvents(true);
      } else {
        onNotice?.(data.detail || t('Could not update search query override.'));
      }
    } catch {
      onNotice?.(t('Network error updating search query override.'));
    } finally {
      savingOverride = false;
    }
  }

  async function searchIndexers() {
    const targetId = selected?.id;
    if (!targetId || searching) return;
    searching = true;
    try {
      const res = await fetch(`/api/v1/sports-events/${targetId}/search`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode: 'preview' }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        if (selected?.id === targetId) {
          await openEvent(targetId, false, true);
        }
        await loadEvents(true);
        const accepted = (data.candidates || []).filter((c) => !c.rejected_reason).length;
        onNotice?.(tf('Searched {queries} query pattern(s): found {found} candidate(s) ({accepted} accepted).', {
          queries: (data.queries_tried || []).length,
          found: (data.candidates || []).length,
          accepted,
        }));
      } else {
        onNotice?.(data.detail || t('Indexer search failed.'));
      }
    } catch {
      onNotice?.(t('Network error searching indexers.'));
    } finally {
      searching = false;
    }
  }

  async function grabCandidate(candidateId) {
    const targetId = selected?.id;
    if (!targetId || grabbingId) return;
    grabbingId = candidateId;
    try {
      const res = await fetch(`/api/v1/sports-events/${targetId}/grab`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ candidate_id: candidateId }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        const d = data.dispatch || {};
        onNotice?.(
          d.dispatched
            ? tf('Sent “{title}” to {client}.', { title: data.release_title, client: d.client_name })
            : tf('Grabbed “{title}” locally into Download Queue.', { title: data.release_title })
        );
        if (selected?.id === targetId) {
          await openEvent(targetId, false, true);
        }
        await loadEvents(true);
        await onRefresh?.();
      } else {
        onNotice?.(data.detail || t('Grab failed.'));
      }
    } catch {
      onNotice?.(t('Network error grabbing candidate.'));
    } finally {
      grabbingId = 0;
    }
  }

  async function deleteEvent(ev) {
    if (!ev?.id || deletingId) return;
    if (!confirm(tf('Remove tracked event “{name}”?', { name: ev.title || ev.league }))) return;
    deletingId = ev.id;
    try {
      const res = await fetch(`/api/v1/sports-events/${ev.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (selected?.id === ev.id) closeEvent();
        onNotice?.(t('Event removed.'));
        await loadEvents(true);
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not remove event.'));
      }
    } catch {
      onNotice?.(t('Network error removing event.'));
    } finally {
      deletingId = 0;
    }
  }

  function statusClass(st) {
    switch (st) {
      case 'found':
      case 'downloaded': return 'st-green';
      case 'grabbed':
      case 'searching': return 'st-indigo';
      case 'failed': return 'st-red';
      default: return 'st-amber';
    }
  }

  onMount(loadEvents);
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && selected) closeEvent(); }} />

<div class="sp-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><Trophy size={14} class="c-ic" /> {t('Library')} <span class="c-sep">›</span> <strong>{t('Sports & Events')}</strong></span>
    </div>
    <div class="crumb-r">
      <div class="search-wrap">
        <Search size={14} class="s-ic" />
        <input id="sportseventsview-input-1" name="sportseventsview_input_1"  class="v-input s-in" type="search" aria-label={t('Filter events…')} placeholder="Filter events…" bind:value={filterText} />
      </div>
      {#if isOwner}
        <button type="button" class="v-btn sm-b" onclick={() => (showAdd = !showAdd)}>
          {#if showAdd}<X size={14} /> Close{:else}<Plus size={14} /> Add Event{/if}
        </button>
      {/if}
    </div>
  </div>

  <p class="view-intro">Add a game, race or fight. When a release is out, search your indexers, pick one, and Vibarr downloads and files it for you.</p>

  {#if indexers.length === 0}
    <div class="warn-banner">
      <AlertTriangle size={16} />
      <span>No Newznab/Torznab indexers are configured yet. Add an indexer in <strong>Index Master</strong> to run live Sports category (<code>5000,5060</code>) searches.</span>
      <button type="button" class="v-btn-ghost xs-b" onclick={onOpenIndexers}>Configure Indexers</button>
    </div>
  {/if}

  {#if showAdd && isOwner}
    <form class="v-card add-drawer" onsubmit={createEvent}>
      <div class="drawer-head">
        <div>
          <p class="v-kicker">NEW SPORTS / PPV EVENT</p>
          <h3>Track a Match, Race, or Fight Card</h3>
        </div>
        <div class="preset-chips">
          {#each leaguePresets as p}
            <button type="button" class="chip-btn" onclick={() => applyPreset(p)}>{p.league}</button>
          {/each}
        </div>
      </div>

      <div class="form-grid-3">
        <label class="v-field">
          <span class="v-field-label">Sport</span>
          <select id="sportseventsview-select-2" name="sportseventsview_select_2" class="v-input" bind:value={sport}>
            {#each sportOptions as opt}<option value={opt.value}>{opt.label}</option>{/each}
          </select>
        </label>
        <label class="v-field">
          <span class="v-field-label">League / Promotion</span>
          <input id="sportseventsview-input-3" name="sportseventsview_input_3"  class="v-input" type="text" placeholder="e.g. NFL, Formula 1, UFC" bind:value={league} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">Event Date (UTC)</span>
          <input id="sportseventsview-input-4" name="sportseventsview_input_4"  class="v-input tnum" type="date" bind:value={eventDate} required />
        </label>
      </div>

      <div class="form-grid-3" style="margin-top: 12px;">
        <label class="v-field">
          <span class="v-field-label">Matchup / Participants</span>
          <input id="sportseventsview-input-5" name="sportseventsview_input_5"  class="v-input" type="text" placeholder="e.g. Chiefs vs Bills" bind:value={participants} />
        </label>
        <label class="v-field">
          <span class="v-field-label">Round / Card Label</span>
          <input id="sportseventsview-input-6" name="sportseventsview_input_6"  class="v-input" type="text" placeholder="e.g. Week 14, Round 21, UFC 310" bind:value={roundLabel} />
        </label>
        <label class="v-field">
          <span class="v-field-label">Intent Quality Profile</span>
          <select id="sportseventsview-select-7" name="sportseventsview_select_7" class="v-input" bind:value={profileId}>
            {#if profiles.length > 0}
              {#each profiles as pr}<option value={pr.id}>{pr.name}</option>{/each}
            {:else}
              <option value="any">{t('No Profile (Best Available)')}</option>
              <option value="1080p-direct">{t('1080p Direct-Play (Balanced)')}</option>
              <option value="2160p-dv-remux">{t('4K Cinema (DV + Atmos)')}</option>
            {/if}
          </select>
        </label>
      </div>

      <label class="v-field" style="margin-top: 12px;">
        <span class="v-field-label">Optional Search Query Override (blank = smart auto-build)</span>
        <input id="sportseventsview-input-8" name="sportseventsview_input_8"  class="v-input" type="text" placeholder="e.g. Formula1 2026 Las Vegas Grand Prix" bind:value={searchQuery} />
      </label>

      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" onclick={() => (showAdd = false)}>Cancel</button>
        <button type="submit" class="v-btn" disabled={saving}><Plus size={14} /> {saving ? 'Adding…' : 'Track Event'}</button>
      </div>
    </form>
  {/if}

  {#if loading}
    <div class="v-card empty-dashed"><p>Loading sports &amp; events…</p></div>
  {:else if filteredEvents.length === 0 && filterText.trim()}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><Search size={26} /></div>
      <h3>No events match your filter</h3>
      <p>Try a different name, or clear the filter to see all your events.</p>
      <button type="button" class="v-btn-ghost" onclick={() => (filterText = '')}><X size={15} /> Clear Filter</button>
    </div>
  {:else if filteredEvents.length === 0}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><Trophy size={28} /></div>
      <h3>No events yet</h3>
      <p>Add a game, race, or fight card and Vibarr will automatically build scene-aware release search queries for you.</p>
      {#if isOwner}
        <button type="button" class="v-btn" onclick={() => (showAdd = true)}><Plus size={15} /> Add Event</button>
      {/if}
    </div>
  {:else}
    <div class="event-list">
      {#each filteredEvents as ev (ev.id)}
        <div class="ev-card" class:active={selected?.id === ev.id}>
          <button type="button" class="ev-main" onclick={() => openEvent(ev.id)}>
            <div class="ev-crest">
              <Trophy size={20} />
              <span>{ev.league.slice(0, 4).toUpperCase()}</span>
            </div>
            <div class="ev-info">
              <div class="ev-title-row">
                <strong>{ev.title}</strong>
                <span class="st-pill {statusClass(ev.status)}">{ev.status}</span>
              </div>
              <div class="ev-meta tnum">
                <span><Calendar size={12} /> {ev.event_date}</span>
                <span>·</span>
                <span>{ev.league}</span>
                {#if ev.round_label}<span>·</span><span>{ev.round_label}</span>{/if}
                <span>·</span>
                <span class="prof-chip">{ev.profile_id}</span>
              </div>
              {#if ev.generated_queries?.length}
                <div class="ev-q-preview">Query: <code>{ev.generated_queries[0]}</code></div>
              {/if}
            </div>
          </button>
          {#if isOwner}
            <div class="ev-acts">
              <button type="button" class="v-btn-ghost xs-b" onclick={() => openEvent(ev.id)} title="Inspect & Search"><Search size={13} /> Search</button>
              <button type="button" class="ic-del" onclick={() => deleteEvent(ev)} title="Delete event"><Trash2 size={14} /></button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</div>

{#if selected}
  <div class="drawer-backdrop" use:portal>
    <button type="button" class="backdrop-hit" aria-label="Close drawer" onclick={closeEvent}></button>
    <div class="side-drawer" role="dialog" aria-modal="true" aria-label={selected.title}>
      <div class="sd-head">
        <div>
          <span class="sd-kicker">{selected.sport.toUpperCase()} · {selected.league}</span>
          <h3>{selected.title}</h3>
        </div>
        <button type="button" class="sd-close" bind:this={closeDrawerBtn} onclick={closeEvent} aria-label="Close"><X size={16} /></button>
      </div>

      <div class="sd-body">
        <div class="sd-meta-grid">
          <div><span>Date</span><strong class="tnum">{selected.event_date}</strong></div>
          <div><span>Status</span><span class="st-pill {statusClass(selected.status)}">{selected.status}</span></div>
          <div><span>Round</span><strong>{selected.round_label || '—'}</strong></div>
          <div><span>Profile</span><strong>{selected.profile_id}</strong></div>
        </div>

        <div class="sd-sec">
          <h4><Sparkles size={13} /> Auto-Generated Release Queries</h4>
          <div class="q-chips">
            {#each selected.generated_queries || [] as q}
              <code class="q-chip">{q}</code>
            {/each}
          </div>
        </div>

        {#if isOwner}
          <div class="sd-sec">
            <label class="v-field">
              <span class="v-field-label">Search Query Override</span>
              <div class="inline-save">
                <input id="sportseventsview-input-9" name="sportseventsview_input_9"  class="v-input" type="text" placeholder="Leave blank for auto-build" bind:value={editOverride} />
                <button type="button" class="v-btn-ghost xs-b" disabled={savingOverride} onclick={saveOverride}><Save size={13} /> {savingOverride ? 'Saving…' : 'Save'}</button>
              </div>
            </label>
          </div>

          <div class="sd-actions">
            <button type="button" class="v-btn full-w" onclick={searchIndexers} disabled={searching}>
              <Search size={14} /> {searching ? 'Searching Indexers (cat=5000,5060)…' : 'Search Indexers Now'}
            </button>
          </div>
        {/if}

        <div class="sd-sec">
          <h4>Ranked Candidates ({(selected.candidates || []).length})</h4>
          {#if !selected.candidates || selected.candidates.length === 0}
            <p class="muted-note">Run an indexer search to preview and rank matching releases. Grabbed releases queue under Activity → Download Queue.</p>
          {:else}
            <div class="cand-list">
              {#each selected.candidates as c (c.id)}
                <div class="cand-row" class:rejected={!!c.rejected_reason}>
                  <div class="cand-info">
                    <div class="cand-name">{c.release_title}</div>
                    <div class="cand-meta tnum">
                      <span>{c.indexer_name || 'Indexer'}</span>
                      <span>·</span>
                      <span>{c.size_gb > 0 ? `${c.size_gb.toFixed(2)} GB` : '—'}</span>
                      <span>·</span>
                      <span class="score-tag">Score {c.score}</span>
                    </div>
                    {#if c.rejected_reason}
                      <div class="rej-tag">{c.rejected_reason}</div>
                    {/if}
                  </div>
                  {#if isOwner && !c.rejected_reason}
                    <button
                      type="button"
                      class="v-btn xs-b"
                      disabled={grabbingId === c.id}
                      onclick={() => grabCandidate(c.id)}
                    >
                      <Download size={12} /> {grabbingId === c.id ? '…' : 'Grab'}
                    </button>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </div>

        {#if selected.status === 'grabbed'}
          <div class="ok-banner">
            <CheckCircle2 size={15} />
            <span>Grabbed and sent to your downloader. Track progress in Activity → Download Queue.</span>
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .sp-wrap { display: flex; flex-direction: column; gap: 14px; }
  .crumb-r { display: flex; align-items: center; gap: 8px; }
  .search-wrap { position: relative; display: flex; align-items: center; }
  .search-wrap :global(.s-ic) { position: absolute; left: 10px; color: var(--dim); pointer-events: none; }
  .s-in { padding-left: 30px !important; width: min(200px, 100%); height: 34px; font-size: 0.82rem; }
  .xs-b { height: 30px; padding: 0 10px; font-size: 0.76rem; }

  .warn-banner {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 11px 14px; border-radius: 10px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a; font-size: 0.84rem;
  }
  .warn-banner span { flex: 1; min-width: 200px; }
  .ok-banner {
    display: flex; align-items: center; gap: 8px; padding: 10px 12px; border-radius: 8px;
    background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(16, 185, 129, 0.32);
    color: #a7f3d0; font-size: 0.8rem;
  }

  .add-drawer { padding: 18px; }
  .drawer-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 14px; }
  .drawer-head h3 { margin: 2px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .preset-chips { display: flex; gap: 6px; flex-wrap: wrap; }
  .chip-btn {
    padding: 4px 10px; border-radius: 999px; font-size: 0.75rem; font-weight: 600; cursor: pointer;
    background: rgba(99, 102, 241, 0.14); border: 1px solid rgba(129, 140, 248, 0.32); color: #c7d2fe;
  }
  .chip-btn:hover { background: rgba(99, 102, 241, 0.28); color: #fff; }
  .form-grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; }
  .drawer-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }

  .view-intro {
    margin: -4px 2px 0; font-size: 0.87rem; line-height: 1.5; color: var(--muted); max-width: 72ch;
  }
  .empty-dashed {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 10px;
    padding: 48px 24px; border: 1px dashed rgba(99, 102, 241, 0.35); background: rgba(15, 23, 42, 0.45);
  }
  .empty-ic {
    width: 56px; height: 56px; border-radius: 14px; display: grid; place-items: center;
    background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(245, 158, 11, 0.32); color: #fbbf24;
  }
  .empty-dashed h3 { margin: 4px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .empty-dashed p { margin: 0; max-width: 460px; color: #94a3b8; font-size: 0.86rem; }

  .event-list { display: flex; flex-direction: column; gap: 10px; }
  .ev-card {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    padding: 12px 14px; border-radius: 11px;
    background: rgba(17, 24, 39, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
    transition: border-color 0.15s, background 0.15s;
  }
  .ev-card:hover, .ev-card.active { border-color: rgba(129, 140, 248, 0.48); background: rgba(30, 41, 59, 0.72); }
  .ev-main {
    flex: 1; min-width: 0; display: flex; align-items: center; gap: 14px; text-align: left;
    background: none; border: none; padding: 0; color: inherit; cursor: pointer;
  }
  .ev-crest {
    width: 56px; height: 56px; border-radius: 10px; flex-shrink: 0;
    display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 2px;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.22), rgba(245, 158, 11, 0.18));
    border: 1px solid rgba(129, 140, 248, 0.3); color: #fbbf24;
  }
  .ev-crest span { font-size: 0.62rem; font-weight: 800; letter-spacing: 0.06em; color: #e2e8f0; }
  .ev-info { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
  .ev-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .ev-title-row strong { font-size: 0.95rem; color: #f8fafc; }
  .ev-meta { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; color: #94a3b8; font-size: 0.78rem; }
  .ev-meta span { display: inline-flex; align-items: center; gap: 4px; }
  .prof-chip {
    padding: 1px 7px; border-radius: 999px; font-size: 0.7rem;
    background: rgba(99, 102, 241, 0.14); color: #a5b4fc;
  }
  .ev-q-preview { font-size: 0.75rem; color: var(--dim); }
  .ev-q-preview code { color: #cbd5e1; background: rgba(15, 23, 42, 0.7); padding: 1px 6px; border-radius: 4px; }
  .ev-acts { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }
  .ic-del {
    width: 30px; height: 30px; border-radius: 7px; display: grid; place-items: center; cursor: pointer;
    background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.25); color: #fca5a5;
  }
  .ic-del:hover { background: rgba(239, 68, 68, 0.22); color: #fff; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.68rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.4); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }

  .drawer-backdrop {
    position: fixed; inset: 0; z-index: 200; display: flex; justify-content: flex-end;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
  }
  .backdrop-hit { flex: 1; background: transparent; border: none; cursor: pointer; }
  .side-drawer {
    width: min(460px, 95vw); height: 100%; overflow-y: auto;
    background: #0f172a; border-left: 1px solid rgba(99, 102, 241, 0.35);
    box-shadow: -12px 0 40px rgba(0, 0, 0, 0.55); display: flex; flex-direction: column;
  }
  .sd-head {
    display: flex; align-items: flex-start; justify-content: space-between; gap: 12px;
    padding: 18px 20px; border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .sd-kicker { font-size: 0.7rem; font-weight: 700; letter-spacing: 0.08em; color: #818cf8; }
  .sd-head h3 { margin: 4px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .sd-close {
    width: 30px; height: 30px; border-radius: 7px; display: grid; place-items: center; cursor: pointer;
    background: rgba(30, 41, 59, 0.8); border: 1px solid rgba(148, 163, 184, 0.2); color: #cbd5e1;
  }
  .sd-body { padding: 18px 20px; display: flex; flex-direction: column; gap: 16px; }
  .sd-meta-grid {
    display: grid; grid-template-columns: 1fr 1fr; gap: 10px; padding: 12px; border-radius: 10px;
    background: rgba(17, 24, 39, 0.72); border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .sd-meta-grid span { display: block; font-size: 0.72rem; color: #94a3b8; margin-bottom: 2px; }
  .sd-meta-grid strong { font-size: 0.84rem; color: #f1f5f9; }
  .sd-sec h4 {
    display: flex; align-items: center; gap: 6px; margin: 0 0 8px;
    font-size: 0.76rem; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8;
  }
  .q-chips { display: flex; flex-direction: column; gap: 5px; }
  .q-chip {
    display: block; padding: 6px 9px; border-radius: 6px; font-size: 0.76rem;
    background: rgba(15, 23, 42, 0.9); border: 1px solid rgba(99, 102, 241, 0.24); color: #c7d2fe;
  }
  .inline-save { display: flex; gap: 8px; }
  .inline-save .v-input { flex: 1; }
  .full-w { width: 100%; justify-content: center; }
  .muted-note { margin: 0; font-size: 0.8rem; color: var(--dim); }

  .cand-list { display: flex; flex-direction: column; gap: 8px; }
  .cand-row {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 10px; border-radius: 8px;
    background: rgba(17, 24, 39, 0.7); border: 1px solid rgba(129, 140, 248, 0.22);
  }
  .cand-row.rejected { opacity: 0.55; border-color: rgba(148, 163, 184, 0.12); }
  .cand-info { flex: 1; min-width: 0; }
  .cand-name { font-size: 0.79rem; font-weight: 600; color: #f1f5f9; word-break: break-word; }
  .cand-meta { display: flex; gap: 5px; font-size: 0.72rem; color: #94a3b8; margin-top: 3px; }
  .score-tag { color: #a5b4fc; font-weight: 700; }
  .rej-tag { margin-top: 4px; font-size: 0.71rem; color: #fca5a5; }
  .ev-q-preview code { overflow-wrap: anywhere; }
  @media (max-width: 640px) {
    .ev-card { flex-wrap: wrap; align-items: stretch; }
    .ev-main { flex-basis: 100%; align-items: flex-start; gap: 12px; }
    .ev-crest { width: 44px; height: 44px; }
    .ev-acts { width: 100%; justify-content: flex-end; }
    .ev-acts .xs-b, .ic-del { height: 40px; }
    .ic-del { width: 40px; }
    .crumb-left { flex-wrap: wrap; gap: 8px; }
  }
  @media (max-width: 480px) {
    .sd-meta-grid { grid-template-columns: 1fr; }
    .crumb-r { width: 100%; flex-wrap: wrap; }
    .search-wrap { flex: 1 1 160px; }
  }
</style>
