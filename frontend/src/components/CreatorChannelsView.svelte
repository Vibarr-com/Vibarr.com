<script>
  import { t, tf, timeAgo } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';
  import { onMount, onDestroy } from 'svelte';
  import {
    ArrowLeft, MonitorPlay, Plus, X, RefreshCw, Download, Trash2,
    CheckCircle2, AlertTriangle, FolderLock, Subtitles, Save, Search, Film
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';

  let { user = null, onBack, onRefresh, onNotice } = $props();

  const maxVideoOptions = $derived([
    { value: 10, label: tf('{n} videos', { n: 10 }) },
    { value: 25, label: tf('{n} videos (Recommended)', { n: 25 }) },
    { value: 50, label: tf('{n} videos', { n: 50 }) },
    { value: 100, label: tf('{n} videos', { n: 100 }) },
    { value: 250, label: tf('{n} videos', { n: 250 }) },
    { value: 500, label: tf('{n} videos', { n: 500 }) },
  ]);

  let channels = $state([]);
  let ytdlp = $state(null);
  let loading = $state(true);
  let showAdd = $state(false);
  let saving = $state(false);
  let savingPolicy = $state(false);
  let deletingChannel = $state(false);
  let selected = $state(null);
  let filterText = $state('');
  let deleteWithFiles = $state(false);
  let confirmingDelete = $state(false);
  let busyChannelId = $state(0);
  let openSeq = 0;

  let newUrl = $state('');
  let newTitle = $state('');
  let newMaxVideos = $state(25);
  let newQuality = $state('1080p');
  let newKeepSubs = $state(true);

  let editMaxVideos = $state(25);
  let editQuality = $state('1080p');
  let editKeepSubs = $state(false);

  let pollTimer = null;
  let pollSeq = 0;
  let loadSeq = 0;

  let isOwner = $derived(user?.role === 'owner');
  let filteredChannels = $derived(
    channels.filter((c) => {
      const q = filterText.trim().toLowerCase();
      if (!q) return true;
      return c.title.toLowerCase().includes(q) || c.channel_key.toLowerCase().includes(q);
    })
  );

  function stopPolling() {
    pollSeq++;
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  function closeChannel() {
    openSeq++;
    selected = null;
    confirmingDelete = false;
    deleteWithFiles = false;
  }

  function startPolling(watchId = 0, prevStamp = '', watchKind = 'sync', prevError = '', wasError = false) {
    stopPolling();
    if (destroyed) return;
    const myPollSeq = ++pollSeq;
    let ticks = 0;
    let inFlight = false;
    let sawActive = false;
    pollTimer = setInterval(async () => {
      if (destroyed || myPollSeq !== pollSeq || inFlight) return;
      inFlight = true;
      try {
        ticks++;
        await loadAll(true);
        if (destroyed || myPollSeq !== pollSeq) return;
        const polledId = selected?.id || 0;
        const polledSeq = openSeq;
        if (polledId) {
          try {
            const res = await fetch(`/api/v1/channels/${polledId}`);
            if (destroyed || myPollSeq !== pollSeq) return;
            if (res.ok && polledSeq === openSeq && selected?.id === polledId) {
              const detail = await res.json();
              if (!destroyed && myPollSeq === pollSeq && polledSeq === openSeq && selected?.id === polledId) {
                selected = detail;
              }
            }
          } catch {}
        }
        if (destroyed || myPollSeq !== pollSeq) return;
        const watched = watchId ? channels.find((c) => c.id === watchId) : null;
        if (watched && (watched.sync_state === 'syncing' || watched.sync_state === 'archiving')) {
          sawActive = true;
        }
        const anyActive = channels.some((c) => c.sync_state === 'syncing' || c.sync_state === 'archiving');
        const curStamp = watched ? (watchKind === 'archive' ? watched.last_archived_at : watched.last_synced_at) : '';
        if (watched && watched.sync_state === 'idle' && curStamp && curStamp !== prevStamp) {
          busyChannelId = 0;
          onNotice?.(
            watchKind === 'archive'
              ? tf('Archive finished for {title} ({done}/{max} archived).', { title: watched.title, done: watched.archived_count, max: watched.max_videos })
              : tf('Synced {n} videos for {title} ({done}/{max} archived). Click the channel to inspect or archive.', { n: watched.tracked_count, title: watched.title, done: watched.archived_count, max: watched.max_videos })
          );
          stopPolling();
          return;
        }
        if (watched && watched.sync_state === 'error' && (!wasError || sawActive || (watched.last_error || '') !== prevError)) {
          busyChannelId = 0;
          onNotice?.(tf('Sync/archive error for {title}: {error}', { title: watched.title, error: watched.last_error || t('check channel log') }));
          stopPolling();
          return;
        }
        if ((!anyActive && ticks >= 10) || ticks >= 60) {
          if (watched && watched.sync_state === 'error') {
            onNotice?.(tf('Sync/archive error for {title}: {error}', { title: watched.title, error: watched.last_error || t('check channel log') }));
          }
          busyChannelId = 0;
          stopPolling();
        }
      } finally {
        inFlight = false;
      }
    }, 2000);
  }

  async function loadAll(silent = false) {
    const seq = ++loadSeq;
    if (!silent) loading = true;
    try {
      const reqs = [fetch('/api/v1/channels')];
      if (user?.role === 'owner') reqs.push(fetch('/api/v1/channels/ytdlp'));
      const [cRes, yRes] = await Promise.all(reqs);
      const nextChannels = cRes?.ok ? await cRes.json().catch(() => null) : null;
      const nextYtdlp = yRes?.ok ? await yRes.json().catch(() => null) : null;
      if (seq !== loadSeq || destroyed) return;
      if (nextChannels !== null) channels = nextChannels;
      if (nextYtdlp !== null) ytdlp = nextYtdlp;
    } catch {
      if (!silent && seq === loadSeq && !destroyed) onNotice?.(t('Could not reach server to load creator channels.'));
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function openChannel(id) {
    const seq = ++openSeq;
    confirmingDelete = false;
    deleteWithFiles = false;
    try {
      const res = await fetch(`/api/v1/channels/${id}`);
      if (seq !== openSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (seq !== openSeq) return;
        selected = data;
        editMaxVideos = data.max_videos;
        editQuality = data.quality;
        editKeepSubs = !!data.keep_subtitles;
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not load creator channel details.'));
      }
    } catch {
      if (seq === openSeq) onNotice?.(t('Network error loading creator channel details.'));
    }
  }

  async function createChannel(e) {
    e.preventDefault();
    saving = true;
    try {
      const res = await fetch('/api/v1/channels', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: newTitle,
          channel_url: newUrl,
          max_videos: Math.max(1, Math.min(500, Number(newMaxVideos) || 25)),
          quality: newQuality,
          keep_subtitles: newKeepSubs,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        newUrl = '';
        newTitle = '';
        showAdd = false;
        onNotice?.(tf('Added creator channel “{title}” (jailed to Creators/{folder}).', { title: data.title, folder: data.folder_slug }));
        await loadAll();
        await onRefresh?.();
        await openChannel(data.id);
      } else {
        onNotice?.(t(data.detail || 'Invalid YouTube channel URL.'));
      }
    } catch {
      onNotice?.(t('Network error adding creator channel.'));
    } finally {
      saving = false;
    }
  }

  async function saveChannelSettings() {
    const targetId = selected?.id;
    if (!targetId || savingPolicy) return;
    savingPolicy = true;
    try {
      const res = await fetch(`/api/v1/channels/${targetId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          max_videos: Math.max(1, Math.min(500, Number(editMaxVideos) || 25)),
          quality: editQuality,
          keep_subtitles: editKeepSubs,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        if (selected?.id === targetId) {
          selected = data;
          editMaxVideos = data.max_videos;
        }
        onNotice?.(tf('Channel archival policy saved (max {n} videos, {quality}).', { n: data.max_videos, quality: data.quality }));
        await loadAll(true);
      } else {
        onNotice?.(t(data.detail || 'Could not save channel archival policy.'));
      }
    } catch {
      onNotice?.(t('Network error saving channel archival policy.'));
    } finally {
      savingPolicy = false;
    }
  }

  async function triggerSyncFor(ch) {
    if (!ch) return;
    busyChannelId = ch.id;
    const prevSync = ch.last_synced_at || '';
    const prevErr = ch.last_error || '';
    const wasErr = ch.sync_state === 'error';
    try {
      const res = await fetch(`/api/v1/channels/${ch.id}/sync`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Syncing metadata for {title}… checking live progress.', { title: ch.title }));
        startPolling(ch.id, prevSync, 'sync', prevErr, wasErr);
      } else {
        busyChannelId = 0;
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Sync failed to queue.'));
      }
    } catch {
      busyChannelId = 0;
      onNotice?.(t('Network error queuing channel sync.'));
    }
  }

  async function triggerArchiveFor(ch) {
    if (!ch) return;
    busyChannelId = ch.id;
    const prevArch = ch.last_archived_at || '';
    const prevErr = ch.last_error || '';
    const wasErr = ch.sync_state === 'error';
    try {
      const res = await fetch(`/api/v1/channels/${ch.id}/archive`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Queued yt-dlp archival job for {title} (jailed to Creators/{folder}).', { title: ch.title, folder: ch.folder_slug }));
        await loadAll(true);
        await onRefresh?.();
        startPolling(ch.id, prevArch, 'archive', prevErr, wasErr);
      } else {
        busyChannelId = 0;
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Archive job failed to queue.'));
      }
    } catch {
      busyChannelId = 0;
      onNotice?.(t('Network error queuing archive job.'));
    }
  }

  async function deleteChannel() {
    const targetId = selected?.id;
    if (!targetId || deletingChannel) return;
    deletingChannel = true;
    try {
      const q = deleteWithFiles ? '?delete_files=1' : '';
      const res = await fetch(`/api/v1/channels/${targetId}${q}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(t(deleteWithFiles ? 'Channel and jailed folder deleted.' : 'Channel removed (archived files kept on disk).'));
        closeChannel();
        await loadAll();
        await onRefresh?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not remove channel.'));
      }
    } catch {
      onNotice?.(t('Network error removing channel.'));
    } finally {
      deletingChannel = false;
    }
  }

  function stateClass(st, id) {
    if (busyChannelId === id || st === 'syncing' || st === 'archiving') return 'st-indigo pulse';
    if (st === 'error') return 'st-red';
    return 'st-slate';
  }

  function stateLabel(st, id) {
    if (busyChannelId === id && st === 'idle') return 'queued';
    return st || 'idle';
  }

  function fmtDur(sec) {
    if (!sec || sec <= 0) return '—';
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return `${m}:${String(s).padStart(2, '0')}`;
  }

  function fmtRelTime(iso) {
    if (!iso) return t('Not synced yet');
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    const diffSec = Math.max(0, Math.floor((Date.now() - d.getTime()) / 1000));
    if (diffSec < 60) return t('Synced just now');
    return tf('Synced {ago}', { ago: timeAgo(diffSec) });
  }

  let destroyed = false;

  onMount(async () => {
    await loadAll();
    if (!destroyed && channels.some((c) => c.sync_state === 'syncing' || c.sync_state === 'archiving')) {
      startPolling();
    }
  });
  onDestroy(() => {
    destroyed = true;
    stopPolling();
  });
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && selected) closeChannel(); }} />

<div class="ch-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><MonitorPlay size={14} class="c-ic" /> {t('Library')} <span class="c-sep">›</span> <strong>Creator Channels</strong></span>
      {#if isOwner && ytdlp}
        {#if ytdlp.available}
          <span class="yt-pill ok tnum"><CheckCircle2 size={12} /> yt-dlp {ytdlp.version}</span>
        {:else}
          <span class="yt-pill warn"><AlertTriangle size={12} /> yt-dlp missing</span>
        {/if}
      {/if}
    </div>
    <div class="crumb-r">
      <div class="search-wrap">
        <Search size={14} class="s-ic" />
        <input id="creatorchannelsview-input-1" name="creatorchannelsview_input_1" class="v-input s-in" type="search" aria-label={t('Filter channels…')} placeholder="Filter channels…" bind:value={filterText} />
      </div>
      {#if isOwner}
        <button
          type="button"
          class="v-btn sm-b"
          disabled={ytdlp && !ytdlp.available}
          onclick={() => (showAdd = !showAdd)}
        >
          {#if showAdd}<X size={14} /> Close{:else}<Plus size={14} /> Add Channel{/if}
        </button>
      {/if}
    </div>
  </div>

  <p class="view-intro">Follow YouTube creators and save their videos into your library. Nothing downloads by itself: press Archive on a channel to save its newest videos.</p>

  {#if isOwner && ytdlp && !ytdlp.available}
    <div class="warn-banner">
      <AlertTriangle size={16} />
      <span><strong>{t('yt-dlp not found on this server.')}</strong> {t('Install yt-dlp on the system PATH, or set its full path in Settings → General → Advanced, before archiving creator channels.')}</span>
    </div>
  {/if}

  {#if showAdd && isOwner}
    <form class="v-card add-drawer" onsubmit={createChannel}>
      <div class="drawer-head">
        <div>
          <p class="v-kicker">NEW CREATOR CHANNEL ARCHIVE</p>
          <h3>Follow a YouTube Channel into Jailed Local Storage</h3>
        </div>
      </div>

      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">YouTube Channel URL or @handle</span>
          <input id="creatorchannelsview-input-2" name="creatorchannelsview_input_2" class="v-input" type="text" inputmode="url" autocapitalize="off" spellcheck="false" placeholder="@handle or https://www.youtube.com/@handle" bind:value={newUrl} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">Display Name (optional)</span>
          <input id="creatorchannelsview-input-3" name="creatorchannelsview_input_3" class="v-input" type="text" placeholder="Auto-filled from @handle or sync" bind:value={newTitle} />
        </label>
      </div>

      <div class="form-grid-3" style="margin-top: 12px;">
        <div class="v-field">
          <label class="v-field-label" for="creatorchannelsview-select-4">Max Archived Videos</label>
          <NumericSelect
            id="creatorchannelsview-select-4"
            name="creatorchannelsview_select_4"
            bind:value={newMaxVideos}
            options={maxVideoOptions}
            min={1}
            max={500}
            unit="videos"
          />
        </div>
        <label class="v-field">
          <span class="v-field-label">Quality Target</span>
          <select id="creatorchannelsview-select-5" name="creatorchannelsview_select_5" class="v-input" bind:value={newQuality}>
            <option value="1080p">{t('1080p (Recommended)')}</option>
            <option value="best">{t('Best Available (up to 4K)')}</option>
            <option value="720p">{t('720p Compact')}</option>
            <option value="480p">{t('480p Mobile')}</option>
            <option value="audio">{t('Audio Only')}</option>
          </select>
        </label>
        <div class="sub-toggle-box">
          <div>
            <strong>Embed English Subtitles</strong>
            <span>Writes &amp; embeds <code>en.*</code> captions</span>
          </div>
          <label class="v-switch"><input id="creatorchannelsview-input-6" aria-label={t('Embed English Subtitles')} name="creatorchannelsview_input_6" type="checkbox" bind:checked={newKeepSubs} /><span class="v-switch-track"></span></label>
        </div>
      </div>

      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" onclick={() => (showAdd = false)}>Cancel</button>
        <button type="submit" class="v-btn" disabled={saving}><Plus size={14} /> {saving ? 'Adding…' : 'Add Channel'}</button>
      </div>
    </form>
  {/if}

  {#if loading}
    <div class="v-card empty-dashed"><p>Loading creator channels…</p></div>
  {:else if filteredChannels.length === 0 && filterText.trim()}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><Search size={26} /></div>
      <h3>No channels match your filter</h3>
      <p>Try a different name, or clear the filter to see every channel you follow.</p>
      <button type="button" class="v-btn-ghost" onclick={() => (filterText = '')}><X size={15} /> Clear Filter</button>
    </div>
  {:else if filteredChannels.length === 0}
    <div class="v-card empty-dashed">
      <div class="empty-ic"><MonitorPlay size={28} /></div>
      <h3>No creator channels followed yet</h3>
      <p>Archive your favorite YouTube creators locally into jailed <code>Creators/&lt;slug&gt;</code> folders with deduplicated history, embedded captions, and direct playback in the Web Player.</p>
      {#if isOwner}
        <button type="button" class="v-btn" disabled={ytdlp && !ytdlp.available} onclick={() => (showAdd = true)}>
          <Plus size={15} /> Add First Channel
        </button>
      {/if}
    </div>
  {:else}
    <div class="ch-list">
      {#each filteredChannels as ch (ch.id)}
        <div class="ch-card" class:active={selected?.id === ch.id}>
          <button type="button" class="ch-main-hit" onclick={() => openChannel(ch.id)}>
            <div class="ch-avatar">
              {#if ch.poster_url}
                <img src={ch.poster_url} alt={ch.title} loading="lazy" decoding="async" />
              {:else}
                <span>{ch.title.slice(0, 1).toUpperCase()}</span>
              {/if}
            </div>
            <div class="ch-info">
              <div class="ch-top">
                <strong>{ch.title}</strong>
                <span class="st-pill {stateClass(ch.sync_state, ch.id)}">{t(stateLabel(ch.sync_state, ch.id))}</span>
                {#if ch.tracked_count > 0}
                  <span class="found-pill tnum"><Film size={11} /> {tf('{n} videos indexed', { n: ch.tracked_count })}</span>
                {/if}
              </div>
              <div class="ch-meta tnum">
                <span>{ch.channel_key}</span>
                <span>·</span>
                <span>{tf('{done}/{max} archived', { done: ch.archived_count, max: ch.max_videos })}</span>
                <span>·</span>
                <span class="q-badge">{ch.quality}</span>
                {#if ch.keep_subtitles}<span class="cc-badge"><Subtitles size={11} /> CC</span>{/if}
                <span>·</span>
                <span>{fmtRelTime(ch.last_synced_at)}</span>
                <span>·</span>
                <span class="jail-tag"><FolderLock size={11} /> Creators/{ch.folder_slug}</span>
              </div>
              {#if ch.last_error}
                <div class="ch-err-line"><AlertTriangle size={12} /> {ch.last_error}</div>
              {/if}
            </div>
          </button>

          <div class="ch-actions">
            <button type="button" class="v-btn-ghost xs-b" onclick={() => openChannel(ch.id)}>
              {ch.tracked_count > 0 ? tf('Videos ({n})', { n: ch.tracked_count }) : t('Manage')}
            </button>
            {#if isOwner}
              <button
                type="button"
                class="v-btn-ghost xs-b"
                disabled={busyChannelId === ch.id || ch.sync_state === 'syncing'}
                onclick={() => triggerSyncFor(ch)}
                title="Refresh channel uploads list"
              >
                <RefreshCw size={12} /> Sync
              </button>
              <button
                type="button"
                class="v-btn xs-b"
                disabled={busyChannelId === ch.id || ch.sync_state === 'archiving'}
                onclick={() => triggerArchiveFor(ch)}
                title="Download up to Max Videos via yt-dlp"
              >
                <Download size={12} /> Archive
              </button>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

{#if selected}
  <div class="drawer-backdrop" use:portal>
    <button type="button" class="backdrop-hit" aria-label="Close drawer" onclick={closeChannel}></button>
    <div class="side-drawer" role="dialog" aria-modal="true" aria-label={selected.title}>
      <div class="sd-head">
        <div>
          <span class="sd-kicker">YOUTUBE CREATOR ARCHIVE</span>
          <h3>{selected.title}</h3>
        </div>
        <button type="button" class="sd-close" onclick={closeChannel} aria-label="Close"><X size={16} /></button>
      </div>

      <div class="sd-body">
        <div class="sd-box">
          <div class="kv"><span>Canonical URL</span><code>{selected.channel_url}</code></div>
          <div class="kv"><span>Jailed Folder</span><code>Creators/{selected.folder_slug}</code></div>
          <div class="kv"><span>Status</span><strong class="tnum">{tf('{n} videos indexed', { n: selected.tracked_count || (selected.items || []).length })} · {tf('{done}/{max} archived', { done: selected.archived_count, max: selected.max_videos })} · {fmtRelTime(selected.last_synced_at)}</strong></div>
        </div>

        {#if isOwner}
          <div class="sd-actions-2">
            <button type="button" class="v-btn-ghost" disabled={busyChannelId === selected.id} onclick={() => triggerSyncFor(selected)}>
              <RefreshCw size={14} /> {busyChannelId === selected.id ? 'Syncing…' : 'Sync Metadata'}
            </button>
            <button type="button" class="v-btn" disabled={busyChannelId === selected.id} onclick={() => triggerArchiveFor(selected)}>
              <Download size={14} /> Archive Now
            </button>
          </div>

          <div class="sd-sec">
            <h4>Archival Policy</h4>
            <div class="form-grid-2">
              <div class="v-field">
                <label class="v-field-label" for="creatorchannelsview-select-7">Max Videos</label>
                <NumericSelect
                  id="creatorchannelsview-select-7"
                  name="creatorchannelsview_select_7"
                  bind:value={editMaxVideos}
                  options={maxVideoOptions}
                  min={1}
                  max={500}
                  unit="videos"
                />
              </div>
              <label class="v-field">
                <span class="v-field-label">Quality</span>
                <select id="creatorchannelsview-select-8" name="creatorchannelsview_select_8" class="v-input" bind:value={editQuality}>
                  <option value="1080p">1080p</option>
                  <option value="best">{t('Best')}</option>
                  <option value="720p">720p</option>
                  <option value="480p">480p</option>
                  <option value="audio">{t('Audio')}</option>
                </select>
              </label>
            </div>
            <div class="sub-toggle-box" style="margin-top: 10px;">
              <div><strong>Embed Subtitles</strong><span>English captions (<code>en.*</code>)</span></div>
              <label class="v-switch"><input id="creatorchannelsview-input-9" aria-label={t('Embed Subtitles')} name="creatorchannelsview_input_9" type="checkbox" bind:checked={editKeepSubs} /><span class="v-switch-track"></span></label>
            </div>
            <button type="button" class="v-btn-ghost full-w" style="margin-top: 10px;" disabled={savingPolicy} onclick={saveChannelSettings}>
              <Save size={13} /> {savingPolicy ? 'Saving…' : 'Save Policy'}
            </button>
          </div>
        {/if}

        {#if selected.last_error}
          <details class="err-fold">
            <summary><AlertTriangle size={13} /> Last yt-dlp Error Log</summary>
            <pre>{selected.last_error}</pre>
          </details>
        {/if}

        <div class="sd-sec">
          <h4>{tf('Tracked Videos ({n})', { n: (selected.items || []).length })}</h4>
          {#if !selected.items || selected.items.length === 0}
            <p class="muted-note">No videos synced yet. Click <strong>Sync Metadata</strong> to index uploads or <strong>Archive Now</strong> to begin downloading.</p>
          {:else}
            <div class="vid-list">
              {#each selected.items as it (it.id)}
                <div class="vid-row">
                  <div class="vid-info">
                    <div class="vid-title">{it.name || it.video_id}</div>
                    <div class="vid-meta tnum">
                      <span>{it.upload_date || '—'}</span>
                      <span>·</span>
                      <span>{fmtDur(it.duration_s)}</span>
                      <span>·</span>
                      <code>{it.video_id}</code>
                    </div>
                  </div>
                  <span class="st-pill {it.status === 'archived' ? 'st-green' : it.status === 'failed' ? 'st-red' : 'st-slate'}">{t(it.status)}</span>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        {#if isOwner}
          <div class="danger-zone">
            {#if !confirmingDelete}
              <button type="button" class="del-btn" onclick={() => (confirmingDelete = true)}><Trash2 size={14} /> Remove Channel</button>
            {:else}
              <label class="chk-row">
                <input id="creatorchannelsview-input-10" name="creatorchannelsview_input_10" type="checkbox" bind:checked={deleteWithFiles} />
                <span>Also delete jailed folder <code>Creators/{selected.folder_slug}</code></span>
              </label>
              <div class="del-confirm-row">
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (confirmingDelete = false)}>Cancel</button>
                <button type="button" class="del-btn solid" disabled={deletingChannel} onclick={deleteChannel}><Trash2 size={13} /> {deletingChannel ? 'Removing…' : 'Confirm Remove'}</button>
              </div>
            {/if}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .ch-wrap { display: flex; flex-direction: column; gap: 14px; }
  .view-intro {
    margin: -4px 2px 0; font-size: 0.87rem; line-height: 1.5; color: var(--muted); max-width: 72ch;
  }
  .yt-pill {
    display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px;
    font-size: 0.72rem; font-weight: 700;
  }
  .yt-pill.ok { background: rgba(16, 185, 129, 0.14); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .yt-pill.warn { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }

  .crumb-r { display: flex; align-items: center; gap: 8px; }
  .search-wrap { position: relative; display: flex; align-items: center; }
  .search-wrap :global(.s-ic) { position: absolute; left: 10px; color: var(--dim); pointer-events: none; }
  .s-in { padding-left: 30px !important; width: min(200px, 100%); height: 34px; font-size: 0.82rem; }
  .xs-b { height: 30px; padding: 0 10px; font-size: 0.76rem; }

  .warn-banner {
    display: flex; align-items: center; gap: 10px; padding: 11px 14px; border-radius: 10px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a; font-size: 0.84rem;
  }

  .add-drawer { padding: 18px; }
  .drawer-head { margin-bottom: 14px; }
  .drawer-head h3 { margin: 2px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; align-items: start; }
  .form-grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; align-items: start; }
  .sub-toggle-box {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 8px 12px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .sub-toggle-box strong { display: block; font-size: 0.8rem; color: #e2e8f0; }
  .sub-toggle-box span { font-size: 0.72rem; color: #94a3b8; }
  .drawer-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }

  .empty-dashed {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 10px;
    padding: 48px 24px; border: 1px dashed rgba(99, 102, 241, 0.35); background: rgba(15, 23, 42, 0.45);
  }
  .empty-ic {
    width: 56px; height: 56px; border-radius: 14px; display: grid; place-items: center;
    background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.32); color: #f87171;
  }
  .empty-dashed h3 { margin: 4px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .empty-dashed p { margin: 0; max-width: 480px; color: #94a3b8; font-size: 0.86rem; }

  .ch-list { display: flex; flex-direction: column; gap: 10px; }
  .ch-card {
    width: 100%; display: flex; align-items: center; justify-content: space-between; gap: 14px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 11px; color: inherit;
    background: rgba(17, 24, 39, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
    transition: border-color 0.15s, background 0.15s;
  }
  .ch-card:hover, .ch-card.active { border-color: rgba(129, 140, 248, 0.48); background: rgba(30, 41, 59, 0.72); }
  .ch-main-hit {
    flex: 1; min-width: min(260px, 100%); display: flex; align-items: center; gap: 14px; text-align: left;
    background: transparent; border: none; padding: 0; color: inherit; cursor: pointer;
  }
  .ch-actions { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }
  .ch-avatar {
    width: 52px; height: 52px; border-radius: 999px; overflow: hidden; flex-shrink: 0;
    display: grid; place-items: center;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.3), rgba(239, 68, 68, 0.25));
    border: 1px solid rgba(129, 140, 248, 0.35); font-weight: 800; font-size: 1.15rem; color: #f8fafc;
  }
  .ch-avatar img { width: 100%; height: 100%; object-fit: cover; }
  .ch-info { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
  .ch-top { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .ch-top strong { font-size: 0.95rem; color: #f8fafc; }
  .found-pill {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 999px;
    font-size: 0.7rem; font-weight: 700;
    background: rgba(16, 185, 129, 0.14); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.32);
  }
  .ch-meta { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; color: #94a3b8; font-size: 0.78rem; }
  .ch-err-line { display: inline-flex; align-items: center; gap: 5px; font-size: 0.75rem; color: #fca5a5; margin-top: 2px; }
  .q-badge { padding: 1px 7px; border-radius: 999px; background: rgba(99, 102, 241, 0.16); color: #a5b4fc; font-weight: 700; font-size: 0.7rem; }
  .cc-badge { display: inline-flex; align-items: center; gap: 3px; padding: 1px 6px; border-radius: 999px; background: rgba(245, 158, 11, 0.14); color: #fcd34d; font-size: 0.68rem; font-weight: 700; }
  .jail-tag { display: inline-flex; align-items: center; gap: 4px; color: var(--dim); }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.68rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }
  .pulse { animation: vpulse 1.6s ease-in-out infinite; }
  @keyframes vpulse { 0%, 100% { opacity: 1; } 50% { opacity: 0.55; } }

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
  .sd-kicker { font-size: 0.7rem; font-weight: 700; letter-spacing: 0.08em; color: #f87171; }
  .sd-head h3 { margin: 4px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .sd-close {
    width: 30px; height: 30px; border-radius: 7px; display: grid; place-items: center; cursor: pointer;
    background: rgba(30, 41, 59, 0.8); border: 1px solid rgba(148, 163, 184, 0.2); color: #cbd5e1;
  }
  .sd-body { padding: 18px 20px; display: flex; flex-direction: column; gap: 16px; }
  .sd-box {
    display: flex; flex-direction: column; gap: 8px; padding: 12px; border-radius: 10px;
    background: rgba(17, 24, 39, 0.72); border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .kv span { display: block; font-size: 0.7rem; color: #94a3b8; margin-bottom: 2px; }
  .kv code { font-size: 0.76rem; color: #c7d2fe; word-break: break-all; }
  .kv strong { font-size: 0.84rem; color: #f1f5f9; }
  .sd-actions-2 { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
  .sd-actions-2 button { justify-content: center; }
  .full-w { width: 100%; justify-content: center; }
  .sd-sec h4 { margin: 0 0 8px; font-size: 0.76rem; text-transform: uppercase; letter-spacing: 0.06em; color: #94a3b8; }
  .muted-note { margin: 0; font-size: 0.8rem; color: var(--dim); }

  .err-fold {
    padding: 10px 12px; border-radius: 8px;
    background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.3); color: #fca5a5;
  }
  .err-fold summary { display: flex; align-items: center; gap: 6px; cursor: pointer; font-size: 0.8rem; font-weight: 600; }
  .err-fold pre { margin: 8px 0 0; font-size: 0.72rem; white-space: pre-wrap; word-break: break-word; max-height: 180px; overflow-y: auto; }

  .vid-list { display: flex; flex-direction: column; gap: 6px; }
  .vid-row {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 8px 10px; border-radius: 8px;
    background: rgba(17, 24, 39, 0.65); border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .vid-info { flex: 1; min-width: 0; }
  .vid-title { font-size: 0.8rem; font-weight: 600; color: #e2e8f0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .vid-meta { display: flex; gap: 5px; font-size: 0.71rem; color: #94a3b8; margin-top: 2px; }

  .danger-zone { padding-top: 12px; border-top: 1px solid rgba(148, 163, 184, 0.14); display: flex; flex-direction: column; gap: 10px; }
  .chk-row { display: flex; align-items: center; gap: 8px; font-size: 0.8rem; color: #fca5a5; cursor: pointer; }
  .del-confirm-row { display: flex; justify-content: flex-end; gap: 8px; }
  .del-btn {
    display: inline-flex; align-items: center; justify-content: center; gap: 6px;
    padding: 8px 12px; border-radius: 8px; font-size: 0.8rem; font-weight: 600; cursor: pointer;
    background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5;
  }
  .del-btn.solid { background: #dc2626; border-color: #ef4444; color: #fff; }
</style>
