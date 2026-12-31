<script module>
  /**
   * Builds the episode edit fields for a newly loaded range. Unsaved typing is kept
   * even when its episode is outside that range.
   *
   * @param {Record<string, any>} prevEdits
   * @param {any[]} items
   */
  export function mergeEpisodeEdits(prevEdits, items) {
    const next = {};
    for (const [id, prev] of Object.entries(prevEdits)) {
      if (prev.name !== prev.origName || prev.air_date !== prev.origAirDate || prev.saving) next[id] = prev;
    }
    for (const it of items || []) {
      if (it.kind === 'episode') {
        const unsaved = next[it.episode_id];
        next[it.episode_id] = unsaved
          ? { ...unsaved, origName: it.episode_name || '', origAirDate: it.air_date || '' }
          : {
              name: it.episode_name || '',
              air_date: it.air_date || '',
              origName: it.episode_name || '',
              origAirDate: it.air_date || '',
              saving: false,
            };
      }
    }
    return next;
  }
</script>

<script>
  import { onDestroy, tick } from 'svelte';
  import { t, uiLocale, tf } from '../lib/i18n.svelte.js';
  import {
    ArrowLeft, Calendar, CalendarClock, ChevronLeft, ChevronRight,
    Download, Search, Tv, Trophy, ShieldCheck, ShieldAlert, Save, ExternalLink, List, LayoutGrid, RefreshCw
  } from '@lucide/svelte';
  import ReleaseSearchModal from './ReleaseSearchModal.svelte';
  import { apiUrl } from '../lib/base.js';
  import { downloadTextFile } from '../lib/format.js';
  import { connection } from '../lib/connection.svelte.js';

  let {
    user = null,
    onBack,
    onOpenSeries,
    onOpenEvents,
    onOpenVPN,
    onOpenIndexers,
    onOpenClients,
    onSyncUnsynced,
    onNotice,
  } = $props();

  let syncingBulk = $state(false);
  async function handleBulkSync() {
    if (!onSyncUnsynced || syncingBulk) return;
    syncingBulk = true;
    try {
      await onSyncUnsynced();
      await loadRange(activeRange.start, activeRange.end);
    } finally {
      syncingBulk = false;
    }
  }

  const isOwner = $derived(user?.role === 'owner');
  const WEEKDAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
  // 2023-01-01 was a Sunday.
  const weekdayName = (wd) =>
    new Intl.DateTimeFormat(uiLocale(), { weekday: 'short', timeZone: 'UTC' }).format(Date.UTC(2023, 0, 1 + WEEKDAYS.indexOf(wd)));
  const FILTERS = [
    { id: 'all', label: 'All' },
    { id: 'episode', label: 'TV Episodes' },
    { id: 'event', label: 'Sports' },
    { id: 'missing', label: 'Missing / Aired' },
  ];

  function firstOfMonthUTC(d) {
    return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1));
  }
  function addDaysUTC(d, n) {
    return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() + n));
  }
  function parseYMD(s) {
    const [y, m, day] = s.split('-').map(Number);
    return new Date(Date.UTC(y, m - 1, day));
  }
  function ymd(d) {
    return d.toISOString().slice(0, 10);
  }
  function pad2(n) {
    return String(Number(n ?? 0)).padStart(2, '0');
  }

  function localYMD(d) {
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  }
  function firstOfLocalMonth(d) {
    return new Date(Date.UTC(d.getFullYear(), d.getMonth(), 1));
  }

  let mode = $state('month'); // 'month' | 'agenda'
  let filter = $state('all'); // 'all' | 'episode' | 'event' | 'missing'
  let cursor = $state(firstOfLocalMonth(new Date()));
  let data = $state(null);
  let loading = $state(false);
  let errMsg = $state('');
  const browserToday = localYMD(new Date());
  let selectedDay = $state(browserToday);
  let edits = $state({}); // epId -> { name, air_date, saving }
  let searchModalTarget = $state(null);

  let detailEl = $state(null);

  // When the day panel sits below the calendar (narrow screens), bring it into view after a tap.
  async function pickDay(day) {
    selectedDay = day;
    if (typeof window === 'undefined' || !window.matchMedia?.('(max-width: 1100px)').matches) return;
    await tick();
    detailEl?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  }

  const activeFilterLabel = $derived(FILTERS.find((f) => f.id === filter)?.label || 'All');

  function itemKey(it, idx) {
    return `${it.kind}-${it.episode_id || it.title_id || idx}-${it.date}-${idx}`;
  }

  const todayStr = $derived(data?.today || localYMD(new Date()));
  const gridStart = $derived(addDaysUTC(cursor, -cursor.getUTCDay()));
  const gridDays = $derived(Array.from({ length: 42 }, (_, i) => ymd(addDaysUTC(gridStart, i))));
  const gridWeeks = $derived(Array.from({ length: 6 }, (_, w) => gridDays.slice(w * 7, w * 7 + 7)));
  const cursorMonthPrefix = $derived(`${cursor.getUTCFullYear()}-${pad2(cursor.getUTCMonth() + 1)}`);
  const focusDay = $derived(
    gridDays.includes(selectedDay)
      ? selectedDay
      : (gridDays.find((d) => d.startsWith(cursorMonthPrefix)) || gridDays[0])
  );
  let gridEl = $state(null);
  const dayLabel = new Intl.DateTimeFormat(undefined, { weekday: 'long', month: 'long', day: 'numeric', year: 'numeric', timeZone: 'UTC' });
  const monthLabel = $derived(
    new Intl.DateTimeFormat(uiLocale(), { month: 'long', year: 'numeric', timeZone: 'UTC' }).format(cursor)
  );

  const activeRange = $derived.by(() => {
    if (mode === 'month') {
      return { start: gridDays[0], end: gridDays[41] };
    }
    const base = parseYMD(todayStr);
    return { start: ymd(addDaysUTC(base, -7)), end: ymd(addDaysUTC(base, 60)) };
  });

  const icsHref = $derived.by(() => {
    const k = filter === 'episode' || filter === 'event' ? filter : 'all';
    const params = new URLSearchParams({
      start: activeRange.start,
      end: activeRange.end,
      kind: k,
    });
    return apiUrl(`/api/v1/calendar.ics?${params.toString()}`);
  });

  let exportingIcs = $state(false);
  async function exportICS() {
    if (exportingIcs) return;
    exportingIcs = true;
    try {
      const res = await fetch(icsHref);
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        onNotice?.(body.detail || t('Export failed.'));
        return;
      }
      const blob = await res.blob();
      downloadTextFile('vibarr-calendar.ics', blob, 'text/calendar;charset=utf-8');
    } catch {
      onNotice?.(t('Export failed.'));
    } finally {
      exportingIcs = false;
    }
  }

  function itemTone(it, today) {
    if (it.status === 'available') return 'emerald';
    if (it.status === 'grabbed') return 'indigo';
    if (it.date > today) return 'violet';
    return 'amber';
  }

  function statusText(it, today) {
    if (it.status === 'available') return t('Downloaded');
    if (it.status === 'grabbed') return t('Grabbed');
    if (it.date > today) return t('Upcoming');
    return t('Missing');
  }

  function pillText(it) {
    if (it.kind === 'episode') {
      return `${it.title} S${pad2(it.season_number)}E${pad2(it.episode_number)}`;
    }
    return it.league ? `${it.league}: ${it.participants || it.title}` : it.title;
  }

  const visibleItems = $derived.by(() => {
    const items = data?.items || [];
    const today = todayStr;
    return items.filter((it) => {
      if (filter === 'all') return true;
      if (filter === 'missing') {
        return it.date <= today && it.status !== 'available' && it.status !== 'grabbed';
      }
      return it.kind === filter;
    });
  });

  const byDay = $derived.by(() => {
    const map = {};
    for (const it of visibleItems) {
      if (!map[it.date]) map[it.date] = [];
      map[it.date].push(it);
    }
    return map;
  });

  const agendaDays = $derived(Object.keys(byDay).sort());
  const selectedItems = $derived(byDay[selectedDay] || []);

  function syncEdits(items) {
    edits = mergeEpisodeEdits(edits, items);
  }

  let abortCtrl = null;
  let loadSeq = 0;
  async function loadRange(start, end) {
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    const mySeq = ++loadSeq;
    loading = true;
    errMsg = '';
    try {
      const params = new URLSearchParams({ start, end });
      const res = await fetch(`/api/v1/calendar?${params.toString()}`, { signal: abortCtrl.signal });
      if (mySeq !== loadSeq) return;
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        if (mySeq === loadSeq) errMsg = body.detail || `Failed to load calendar (HTTP ${res.status})`;
        return;
      }
      const body = await res.json();
      if (mySeq !== loadSeq) return;
      // "Today" follows the server's time zone, so open on that day and keep the highlighted and selected day in step.
      if (data === null && body.today && selectedDay === browserToday) selectedDay = body.today;
      data = body;
      syncEdits(body.items);
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === loadSeq) {
        errMsg = err?.message || 'Network error loading calendar.';
      }
    } finally {
      if (mySeq === loadSeq) loading = false;
    }
  }

  onDestroy(() => {
    if (abortCtrl) abortCtrl.abort();
  });

  $effect(() => {
    loadRange(activeRange.start, activeRange.end);
  });

  $effect(() => connection.onReconnect(() => {
    if (errMsg) loadRange(activeRange.start, activeRange.end);
  }));

  function shiftMonth(delta) {
    cursor = new Date(Date.UTC(cursor.getUTCFullYear(), cursor.getUTCMonth() + delta, 1));
  }

  function jumpToday() {
    const today = parseYMD(todayStr);
    cursor = firstOfMonthUTC(today);
    selectedDay = todayStr;
  }

  function handleDayKeydown(e, day) {
    const offsets = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7 };
    const delta = offsets[e.key];
    if (!delta) return;
    e.preventDefault();
    const next = addDaysUTC(parseYMD(day), delta);
    const nextDay = ymd(next);
    selectedDay = nextDay;
    if (!nextDay.startsWith(cursorMonthPrefix)) {
      cursor = firstOfMonthUTC(next);
    }
    tick().then(() => {
      const btn = gridEl?.querySelector(`[data-cal-day="${nextDay}"]`);
      if (btn && typeof btn.focus === 'function') btn.focus();
    });
  }

  function formatDayHeading(day) {
    if (!day) return '';
    return new Intl.DateTimeFormat(uiLocale(), {
      weekday: 'long', month: 'long', day: 'numeric', year: 'numeric', timeZone: 'UTC',
    }).format(parseYMD(day));
  }

  function openEpisodeSearch(it) {
    const code = `S${pad2(it.season_number)}E${pad2(it.episode_number)}`;
    searchModalTarget = {
      kind: 'episode',
      titleId: it.series_id,
      episodeId: it.episode_id,
      title: it.title,
      subtitle: it.episode_name ? `${code} · ${it.episode_name}` : code,
      profileId: '',
    };
  }

  async function saveEpisode(it) {
    const ed = edits[it.episode_id];
    if (!ed || ed.saving) return;
    const payload = {};
    if (ed.name.trim() !== ed.origName) payload.name = ed.name.trim();
    if (ed.air_date.trim() !== ed.origAirDate) payload.air_date = ed.air_date.trim();
    if (Object.keys(payload).length === 0) return;

    edits = { ...edits, [it.episode_id]: { ...ed, saving: true } };
    try {
      const res = await fetch(`/api/v1/tv/${it.series_id}/episodes/${it.episode_id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(body.detail || 'Failed to save episode.');
        edits = { ...edits, [it.episode_id]: { ...(edits[it.episode_id] || ed), saving: false } };
        return;
      }
      onNotice?.(`Saved ${it.title} S${pad2(it.season_number)}E${pad2(it.episode_number)}.`);
      const current = edits[it.episode_id] || ed;
      edits = {
        ...edits,
        [it.episode_id]: {
          ...current,
          origName: payload.name ?? current.origName,
          origAirDate: payload.air_date ?? current.origAirDate,
        },
      };
      let movedMonth = false;
      if (body.air_date) {
        selectedDay = body.air_date;
        if (mode === 'month' && !body.air_date.startsWith(cursorMonthPrefix)) {
          cursor = firstOfMonthUTC(parseYMD(body.air_date));
          movedMonth = true;
        }
      }
      if (!movedMonth) {
        await loadRange(activeRange.start, activeRange.end);
      }
    } catch (err) {
      onNotice?.(err?.message || 'Network error saving episode.');
    } finally {
      if (edits[it.episode_id]) {
        edits = { ...edits, [it.episode_id]: { ...edits[it.episode_id], saving: false } };
      }
    }
  }
</script>

<div class="cal-wrap">
  <!-- Status & Export Bar -->
  <div class="crumb-bar">
    <div class="crumb-left">
      <span class="crumb-path"><Calendar size={14} class="c-ic" /> <strong>Release Calendar</strong></span>
    </div>
    <div class="crumb-right">
      {#if data}
        {#if data.air_date_guard}
          <span class="v-pill violet"><ShieldCheck size={12} /> Air-Date Guard On</span>
        {:else}
          <span class="v-pill amber"><ShieldAlert size={12} /> Air-Date Guard Off</span>
        {/if}
      {/if}
      <button type="button" class="v-btn-ghost sm-b" disabled={exportingIcs} onclick={exportICS}>
        <Download size={13} /> {exportingIcs ? t('Exporting…') : t('Export .ics')}
      </button>
    </div>
  </div>

  <!-- Controls Toolbar -->
  <section class="cal-toolbar">
    <div class="cal-tb-left">
      <div class="seg-group" role="group" aria-label={t('Calendar view mode')}>
        <button type="button" class="seg-btn" class:active={mode === 'month'} aria-pressed={mode === 'month'} onclick={() => (mode = 'month')}>
          <LayoutGrid size={13} /> Month
        </button>
        <button type="button" class="seg-btn" class:active={mode === 'agenda'} aria-pressed={mode === 'agenda'} onclick={() => (mode = 'agenda')}>
          <List size={13} /> Agenda
        </button>
      </div>

      {#if mode === 'month'}
        <div class="nav-group">
          <button type="button" class="v-btn-ghost sm-b" aria-label={t('Previous month')} onclick={() => shiftMonth(-1)}>
            <ChevronLeft size={14} />
          </button>
          <button type="button" class="v-btn-ghost sm-b" onclick={jumpToday}>Today</button>
          <button type="button" class="v-btn-ghost sm-b" aria-label={t('Next month')} onclick={() => shiftMonth(1)}>
            <ChevronRight size={14} />
          </button>
        </div>
        <h2 class="month-title">{monthLabel}</h2>
      {:else}
        <h2 class="month-title">Upcoming Schedule (UTC)</h2>
      {/if}
    </div>

    <div class="filter-chips" role="group" aria-label={t('Filter calendar items')}>
      {#each FILTERS as f (f.id)}
        <button
          type="button"
          class="chip-btn"
          class:active={filter === f.id}
          aria-pressed={filter === f.id}
          onclick={() => (filter = f.id)}
        >
          {f.label}
        </button>
      {/each}
    </div>
  </section>

  {#if errMsg}
    <div class="cal-err" role="alert">
      <span>{errMsg}</span>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => loadRange(activeRange.start, activeRange.end)}>
        <RefreshCw size={12} /> Retry
      </button>
    </div>
  {/if}

  <div class="cal-layout">
    <!-- Primary Calendar Grid or Agenda -->
    <section class="v-card cal-main">
      {#if mode === 'month'}
        <div class="cal-grid" role="grid" aria-label={monthLabel} bind:this={gridEl}>
          <div class="cal-weekdays" role="row">
            {#each WEEKDAYS as wd (wd)}
              <div class="cal-wd" role="columnheader">{weekdayName(wd)}</div>
            {/each}
          </div>
          <div class="cal-cells">
            {#each gridWeeks as week, wIdx (week[0] || wIdx)}
              <div class="cal-week" role="row">
                {#each week as day (day)}
                  {@const items = byDay[day] || []}
                  {@const inMonth = day.startsWith(cursorMonthPrefix)}
                  {@const isToday = day === todayStr}
                  {@const isSel = day === selectedDay}
                  <div class="cal-cell" role="gridcell" aria-selected={isSel}>
                    <button
                      type="button"
                      class="cal-day"
                      class:out={!inMonth}
                      class:today={isToday}
                      class:sel={isSel}
                      data-cal-day={day}
                      tabindex={day === focusDay ? 0 : -1}
                      aria-label="{formatDayHeading(day)}, {tf(items.length === 1 ? '1 item' : '{n} items', { n: items.length })}"
                      onclick={() => pickDay(day)}
                      onkeydown={(e) => handleDayKeydown(e, day)}
                    >
                      <div class="day-top">
                        <span class="day-num tnum">{Number(day.slice(8, 10))}</span>
                        {#if isToday}<span class="today-dot">{t('Today')}</span>{/if}
                      </div>
                      <div class="day-pills">
                        {#each items.slice(0, 3) as it, idx (itemKey(it, idx))}
                          <span class="mini-pill {itemTone(it, todayStr)}">{pillText(it)}</span>
                        {/each}
                        {#if items.length > 3}
                          <span class="more-lbl tnum">{tf('+{n} more', { n: items.length - 3 })}</span>
                        {/if}
                      </div>
                      {#if items.length > 0}
                        <div class="mobile-dots" aria-hidden="true">
                          {#each items.slice(0, 3) as it, idx (itemKey(it, idx))}
                            <i class="m-dot {itemTone(it, todayStr)}"></i>
                          {/each}
                          {#if items.length > 3}<span class="m-more tnum">+{items.length - 3}</span>{/if}
                        </div>
                      {/if}
                    </button>
                  </div>
                {/each}
              </div>
            {/each}
          </div>
        </div>
      {:else}
        {#if loading && !data}
          <div class="cal-empty">
            <Calendar size={30} />
            <p>Loading schedule…</p>
          </div>
        {:else if errMsg && !data}
          <div class="cal-empty">
            <Calendar size={30} />
            <h4>Could Not Load Calendar</h4>
            <p>{errMsg}</p>
            <button type="button" class="v-btn-ghost sm-b" onclick={() => loadRange(activeRange.start, activeRange.end)}>
              <RefreshCw size={13} /> Retry
            </button>
          </div>
        {:else if agendaDays.length === 0}
          <div class="cal-empty">
            <Calendar size={34} />
            {#if filter !== 'all' && (data?.items?.length || 0) > 0}
              <h4>{t('No {label} Items in This Range').replace('{label}', t(activeFilterLabel))}</h4>
              <p>{tf(data.items.length === 1 ? '1 scheduled item is hidden by the {filter} filter.' : '{n} scheduled items are hidden by the {filter} filter.', { n: data.items.length, filter: t(activeFilterLabel) })}</p>
              <button type="button" class="v-btn-ghost sm-b" onclick={() => (filter = 'all')}>Show All</button>
            {:else}
              <h4>No Scheduled TV Episodes or Sports Events</h4>
              <p>
                This calendar tracks TV episodes with air dates and scheduled Sports events. Movies do not carry broadcast air dates.
                {#if (data?.undated_count || 0) > 0}
                  {tf(data.undated_count === 1 ? 'You have 1 TV episode without an air date.' : 'You have {n} TV episodes without an air date.', { n: data.undated_count })}
                {/if}
              </p>
              {#if isOwner && (data?.undated_count || 0) > 0 && onSyncUnsynced}
                <button type="button" class="v-btn sm-b" disabled={syncingBulk} onclick={handleBulkSync}>
                  <RefreshCw size={13} /> {syncingBulk ? 'Syncing TMDB…' : 'Sync Episodes from TMDB'}
                </button>
              {/if}
            {/if}
          </div>
        {:else}
          <div class="agenda-list">
            {#each agendaDays as day (day)}
              <div class="agenda-group">
                <div class="agenda-day-hdr" class:today={day === todayStr}>
                  <span>{formatDayHeading(day)}</span>
                  {#if day === todayStr}<span class="v-pill indigo">Today (UTC)</span>{/if}
                </div>
                <div class="agenda-rows">
                  {#each byDay[day] as it, idx (itemKey(it, idx))}
                    <button
                      type="button"
                      class="agenda-row"
                      class:sel={selectedDay === day}
                      onclick={() => pickDay(day)}
                    >
                      <span class="ag-ic {itemTone(it, todayStr)}">
                        {#if it.kind === 'episode'}<Tv size={14} />{:else}<Trophy size={14} />{/if}
                      </span>
                      <div class="ag-copy">
                        <strong>{pillText(it)}</strong>
                        <span>
                          {#if it.kind === 'episode'}
                            {it.episode_name || 'Untitled Episode'}
                          {:else}
                            {[it.sport, it.round_label].filter(Boolean).join(' · ') || 'Sports Event'}
                          {/if}
                        </span>
                      </div>
                      <div class="ag-badges">
                        {#if it.air_date_guarded}
                          <span class="v-pill violet"><CalendarClock size={11} /> Guarded</span>
                        {/if}
                        <span class="v-pill {itemTone(it, todayStr)}">{statusText(it, todayStr)}</span>
                      </div>
                    </button>
                  {/each}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      {/if}
    </section>

    <!-- Inline Day Detail Panel -->
    <section class="v-card cal-detail" aria-live="polite" bind:this={detailEl}>
      <div class="detail-head">
        <div>
          <p class="v-kicker">SELECTED DATE (UTC)</p>
          <h3>{formatDayHeading(selectedDay)}</h3>
        </div>
        <span class="v-pill indigo tnum">{tf(selectedItems.length === 1 ? '1 item' : '{n} items', { n: selectedItems.length })}</span>
      </div>

      {#if loading && !data}
        <p class="sub">Loading schedule…</p>
      {:else if errMsg && !data}
        <div class="detail-empty">
          <Calendar size={26} />
          <p>{errMsg}</p>
          <button type="button" class="v-btn-ghost sm-b" onclick={() => loadRange(activeRange.start, activeRange.end)}>
            <RefreshCw size={13} /> Retry
          </button>
        </div>
      {:else if selectedItems.length === 0}
        <div class="detail-empty">
          <Calendar size={26} />
          {#if filter !== 'all' && (data?.items || []).some((it) => it.date === selectedDay)}
            <p>No <strong>{activeFilterLabel}</strong> items on <strong>{selectedDay}</strong>.</p>
            <button type="button" class="v-btn-ghost sm-b" onclick={() => (filter = 'all')}>Show All</button>
          {:else}
            <p>No TV episodes or Sports events scheduled for <strong>{selectedDay}</strong>.</p>
            <p class="sub-sm">Click any highlighted day on the calendar, or switch to Agenda view to browse upcoming dates.</p>
          {/if}
        </div>
      {:else}
        <div class="detail-list">
          {#each selectedItems as it, idx (itemKey(it, idx))}
            {@const tone = itemTone(it, todayStr)}
            <article class="detail-item">
              <div class="di-top">
                <div class="di-title">
                  <span class="ag-ic {tone}">
                    {#if it.kind === 'episode'}<Tv size={14} />{:else}<Trophy size={14} />{/if}
                  </span>
                  <div>
                    <strong>
                      {#if it.kind === 'episode'}
                        {it.title} · S{pad2(it.season_number)}E{pad2(it.episode_number)}
                      {:else}
                        {it.league || it.title}
                      {/if}
                    </strong>
                    <span class="di-sub">
                      {#if it.kind === 'episode'}
                        {it.episode_name || 'No episode title'}
                      {:else}
                        {[it.participants, it.round_label, it.sport].filter(Boolean).join(' · ') || it.title}
                      {/if}
                    </span>
                  </div>
                </div>
                <div class="di-pills">
                  <span class="v-pill {tone}">{statusText(it, todayStr)}</span>
                  {#if it.air_date_guarded}
                    <span class="v-pill violet"><CalendarClock size={11} /> Guarded</span>
                  {/if}
                  {#if !it.monitored}
                    <span class="v-pill">Unmonitored</span>
                  {/if}
                </div>
              </div>

              {#if isOwner}
                <div class="di-actions">
                  {#if it.kind === 'episode'}
                    <button type="button" class="v-btn sm-b" onclick={() => openEpisodeSearch(it)}>
                      <Search size={13} /> Search Releases
                    </button>
                    {#if onOpenSeries}
                      <button type="button" class="v-btn-ghost sm-b" onclick={() => onOpenSeries(it.series_id)}>
                        <ExternalLink size={13} /> Jump to Library
                      </button>
                    {/if}
                  {:else if onOpenEvents}
                    <button type="button" class="v-btn-ghost sm-b" onclick={() => onOpenEvents()}>
                      <ExternalLink size={13} /> Jump to Sports
                    </button>
                  {/if}
                </div>

                {#if it.kind === 'episode' && edits[it.episode_id]}
                  <div class="ep-edit">
                    <div class="ep-edit-grid">
                      <label class="ep-field">
                        <span>Episode Name</span>
                        <input
                          id="cal-ep-name-{it.episode_id}"
                          name="cal_ep_name_{it.episode_id}"
                          class="v-input sm-in"
                          type="text"
                          maxlength="200"
                          placeholder="Episode title"
                          bind:value={edits[it.episode_id].name}
                        />
                      </label>
                      <label class="ep-field">
                        <span>Air Date (UTC)</span>
                        <input
                          id="cal-ep-air-{it.episode_id}"
                          name="cal_ep_air_{it.episode_id}"
                          class="v-input sm-in tnum"
                          type="date"
                          bind:value={edits[it.episode_id].air_date}
                        />
                      </label>
                    </div>
                    <button
                      type="button"
                      class="v-btn-ghost sm-b"
                      disabled={edits[it.episode_id].saving || (edits[it.episode_id].name.trim() === edits[it.episode_id].origName && edits[it.episode_id].air_date.trim() === edits[it.episode_id].origAirDate)}
                      onclick={() => saveEpisode(it)}
                    >
                      <Save size={13} /> {edits[it.episode_id].saving ? 'Saving…' : 'Save Episode'}
                    </button>
                  </div>
                {/if}
              {/if}
            </article>
          {/each}
        </div>
      {/if}
    </section>
  </div>

  <!-- Legend & Undated Footer -->
  <footer class="cal-footer">
    <div class="cal-legend">
      <span class="leg-item"><i class="dot emerald"></i> Available</span>
      <span class="leg-item"><i class="dot indigo"></i> Grabbed</span>
      <span class="leg-item"><i class="dot amber"></i> Aired &amp; Missing</span>
      <span class="leg-item"><i class="dot violet"></i> Upcoming / Guarded</span>
    </div>
    <div class="cal-undated">
      <span class="tnum">{tf((data?.undated_count || 0) === 1 ? '1 TV episode has no air date' : '{n} TV episodes have no air date', { n: data?.undated_count || 0 })}</span>
      {#if isOwner && (data?.undated_count || 0) > 0 && onSyncUnsynced}
        <button type="button" class="v-btn sm-b" disabled={syncingBulk} onclick={handleBulkSync}>
          <RefreshCw size={13} /> {syncingBulk ? 'Syncing…' : 'Sync Episodes from TMDB'}
        </button>
      {/if}
      {#if isOwner && onOpenSeries}
        <button type="button" class="v-btn-ghost sm-b" onclick={() => onOpenSeries()}>Open TV Library</button>
      {/if}
    </div>
  </footer>
</div>

<ReleaseSearchModal
  target={searchModalTarget}
  onClose={() => (searchModalTarget = null)}
  onGrabbed={() => loadRange(activeRange.start, activeRange.end)}
  {onOpenVPN}
  {onOpenIndexers}
  {onOpenClients}
  {onNotice}
/>

<style>
  .cal-wrap { width: 100%; display: flex; flex-direction: column; gap: 14px; }
  .crumb-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }

  .v-pill.violet {
    background: rgba(139, 92, 246, 0.16);
    border: 1px solid rgba(139, 92, 246, 0.38);
    color: #c4b5fd;
  }

  .cal-toolbar {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(99, 102, 241, 0.14);
  }
  .cal-tb-left { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
  .seg-group {
    display: inline-flex; padding: 3px; border-radius: 9px;
    background: rgba(10, 15, 28, 0.75); border: 1px solid var(--stroke);
  }
  .seg-btn {
    display: inline-flex; align-items: center; gap: 6px; height: 28px; padding: 0 11px;
    border-radius: 7px; border: none; background: transparent; color: var(--muted);
    font-size: 0.78rem; font-weight: 600; cursor: pointer;
  }
  .seg-btn.active {
    background: rgba(99, 102, 241, 0.24); color: #e0e7ff; box-shadow: inset 0 0 0 1px rgba(129, 140, 248, 0.4);
  }
  .nav-group { display: inline-flex; align-items: center; gap: 5px; }
  .month-title { margin: 0; font-size: 1.05rem; font-weight: 700; color: #f8fafc; }

  .filter-chips { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .chip-btn {
    height: 30px; padding: 0 11px; border-radius: 99px;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.7);
    color: var(--muted); font-size: 0.77rem; font-weight: 600; cursor: pointer;
  }
  .chip-btn.active {
    background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.5); color: #e0e7ff;
  }

  .cal-err {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.82rem;
  }

  .cal-layout {
    display: grid; grid-template-columns: minmax(0, 1.55fr) minmax(300px, 0.95fr); gap: 16px; align-items: start;
  }
  @media (max-width: 1100px) {
    .cal-layout { grid-template-columns: 1fr; }
  }
  .cal-main { padding: 14px; }

  .cal-weekdays {
    display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); gap: 6px; margin-bottom: 6px;
  }
  .cal-wd {
    text-align: center; font-size: 0.72rem; font-weight: 700; text-transform: uppercase;
    letter-spacing: 0.06em; color: var(--muted); padding: 4px 0;
  }
  .cal-cells {
    display: flex; flex-direction: column; gap: 6px;
  }
  .cal-week {
    display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); gap: 6px;
  }
  .cal-cell {
    display: flex; min-width: 0;
  }
  .cal-day {
    width: 100%; min-height: 92px; padding: 7px; border-radius: 10px; text-align: left;
    display: flex; flex-direction: column; gap: 5px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.12);
    color: var(--text); cursor: pointer; transition: border-color 0.15s, background 0.15s;
    overflow: hidden;
  }
  .cal-day:hover { border-color: rgba(129, 140, 248, 0.45); background: rgba(20, 30, 54, 0.85); }
  .cal-day.out { opacity: 0.62; }
  .cal-day.today { border-color: #6366f1; box-shadow: inset 0 0 0 1px rgba(99, 102, 241, 0.45); }
  .cal-day.sel { background: rgba(99, 102, 241, 0.18); border-color: #818cf8; }

  .day-top { display: flex; justify-content: space-between; align-items: center; gap: 4px; }
  .day-num { font-size: 0.8rem; font-weight: 700; color: #e2e8f0; }
  .today-dot {
    font-size: 0.63rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;
    padding: 1px 5px; border-radius: 5px; background: rgba(99, 102, 241, 0.28); color: #c7d2fe;
  }
  .day-pills { display: flex; flex-direction: column; gap: 3px; width: 100%; }
  .mini-pill {
    display: block; width: 100%; padding: 2px 5px; border-radius: 5px;
    font-size: 0.68rem; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
    border-left: 2px solid transparent;
  }
  .mini-pill.emerald { background: rgba(34, 197, 94, 0.15); border-left-color: #22c55e; color: #86efac; }
  .mini-pill.indigo  { background: rgba(129, 140, 248, 0.18); border-left-color: #818cf8; color: #c7d2fe; }
  .mini-pill.amber   { background: rgba(245, 158, 11, 0.16); border-left-color: #f59e0b; color: #fcd34d; }
  .mini-pill.violet  { background: rgba(139, 92, 246, 0.17); border-left-color: #8b5cf6; color: #c4b5fd; }
  .more-lbl { font-size: 0.67rem; color: var(--muted); padding-left: 3px; }
  .mobile-dots { display: none; align-items: center; gap: 3px; flex-wrap: wrap; margin-top: auto; }
  .m-dot { width: 6px; height: 6px; border-radius: 99px; display: inline-block; }
  .m-dot.emerald { background: #22c55e; }
  .m-dot.indigo  { background: #818cf8; }
  .m-dot.amber   { background: #f59e0b; }
  .m-dot.violet  { background: #8b5cf6; }
  .m-more { font-size: 0.62rem; color: var(--muted); }

  @media (max-width: 640px) {
    .cal-main { padding: 10px; }
    .cal-weekdays, .cal-cells, .cal-week { gap: 4px; }
    .cal-day { min-height: 52px; padding: 5px; gap: 4px; }
    .day-num { font-size: 0.74rem; }
    .today-dot, .day-pills { display: none; }
    .mobile-dots { display: flex; }
  }

  .cal-empty, .detail-empty {
    padding: 36px 16px; text-align: center; color: var(--muted);
    display: flex; flex-direction: column; align-items: center; gap: 8px;
  }
  .cal-empty h4 { margin: 4px 0 0; color: var(--text); }
  .cal-empty p, .detail-empty p { margin: 0; font-size: 0.83rem; max-width: 440px; }
  .sub-sm { font-size: 0.76rem; color: var(--dim); }

  .agenda-list { display: flex; flex-direction: column; gap: 14px; }
  .agenda-day-hdr {
    display: flex; justify-content: space-between; align-items: center;
    font-size: 0.82rem; font-weight: 700; color: #cbd5e1; margin-bottom: 6px;
  }
  .agenda-day-hdr.today { color: #a5b4fc; }
  .agenda-rows { display: flex; flex-direction: column; gap: 6px; }
  .agenda-row {
    width: 100%; display: flex; align-items: center; gap: 10px; padding: 10px 12px;
    border-radius: 10px; border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.62); color: var(--text); text-align: left; cursor: pointer;
  }
  .agenda-row:hover, .agenda-row.sel { border-color: rgba(129, 140, 248, 0.48); background: rgba(99, 102, 241, 0.14); }
  .ag-ic {
    width: 30px; height: 30px; border-radius: 8px; display: grid; place-items: center; flex-shrink: 0;
  }
  .ag-ic.emerald { background: rgba(34, 197, 94, 0.16); color: #4ade80; }
  .ag-ic.indigo  { background: rgba(129, 140, 248, 0.18); color: #a5b4fc; }
  .ag-ic.amber   { background: rgba(245, 158, 11, 0.16); color: #fbbf24; }
  .ag-ic.violet  { background: rgba(139, 92, 246, 0.18); color: #c4b5fd; }
  .ag-copy { flex: 1; min-width: 0; }
  .ag-copy strong { display: block; font-size: 0.85rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .ag-copy span { display: block; font-size: 0.76rem; color: var(--muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .ag-badges { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }
  @media (max-width: 640px) {
    .agenda-row { flex-wrap: wrap; }
    .ag-copy { flex-basis: calc(100% - 40px); }
    .ag-copy strong, .ag-copy span { white-space: normal; overflow-wrap: anywhere; }
    .ag-badges { flex-wrap: wrap; margin-left: 40px; }
  }

  .cal-detail { display: flex; flex-direction: column; gap: 14px; scroll-margin: 72px 0 84px; }
  .detail-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; }
  .detail-head h3 { margin: 2px 0 0; font-size: 0.98rem; color: #f8fafc; }
  .detail-list { display: flex; flex-direction: column; gap: 12px; }
  .detail-item {
    padding: 12px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(99, 102, 241, 0.16);
    display: flex; flex-direction: column; gap: 10px;
  }
  .di-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; flex-wrap: wrap; }
  .di-title { display: flex; align-items: flex-start; gap: 9px; min-width: 0; }
  .di-title strong { display: block; font-size: 0.87rem; color: #f8fafc; }
  .di-sub { display: block; font-size: 0.77rem; color: var(--muted); margin-top: 2px; }
  .di-pills { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
  .di-actions { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

  .ep-edit {
    padding-top: 10px; border-top: 1px solid var(--stroke);
    display: flex; flex-direction: column; gap: 8px; align-items: flex-start;
  }
  .ep-edit-grid { display: grid; grid-template-columns: 1fr 148px; gap: 8px; width: 100%; }
  @media (max-width: 560px) {
    .ep-edit-grid { grid-template-columns: 1fr; }
  }
  .ep-field { display: flex; flex-direction: column; gap: 4px; }
  .ep-field span { font-size: 0.7rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em; color: var(--muted); }
  .sm-in { height: 34px; font-size: 0.8rem; }

  .cal-footer {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.12);
    font-size: 0.78rem; color: var(--muted);
  }
  .cal-legend { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; }
  .leg-item { display: inline-flex; align-items: center; gap: 6px; }
  .dot { width: 8px; height: 8px; border-radius: 99px; display: inline-block; }
  .dot.emerald { background: #22c55e; }
  .dot.indigo  { background: #818cf8; }
  .dot.amber   { background: #f59e0b; }
  .dot.violet  { background: #8b5cf6; }
  .cal-undated { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
</style>
