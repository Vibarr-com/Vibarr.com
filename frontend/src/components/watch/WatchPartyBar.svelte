<script>
  import { onDestroy } from 'svelte';
  import {
    Users, Copy, Check, MessageSquare, Send, LogOut, Radio, Play, X,
  } from '@lucide/svelte';
  import { subscribeEvents } from '../../lib/events.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    videoEl = null,
    currentUser = null,
    currentMedia = null,
    timeOffset = 0,
    onLiveSeek = null,
    onSyncMedia = null,
    onRoomChange = null,
    onCloseBar = null,
    onNotice = null,
  } = $props();

  const REACTIONS = ['👍', '🔥', '😂', '😱', '❤️', '👏'];

  let room = $state(null);
  let joinCode = $state('');
  let busy = $state(false);
  let errorMsg = $state('');
  let copied = $state(false);
  let syncBadge = $state(t('Synced'));
  let chatOpen = $state(false);
  let chatDraft = $state('');
  let sendingChat = $state(false);
  let messages = $state([]);
  let floatingBursts = $state([]);

  let applyingRemoteSync = false;
  let remoteGuardTimer = null;
  let appliedState = null;
  let localChangeWaiting = false;
  let postStateTimer = null;
  let pollTimer = null;
  let copyTimer = null;
  let unsubEvents = null;
  let burstSeq = 0;
  let seenMsgKeys = new Set();
  let lastStateRev = -1;
  let destroyed = false;

  const roomCode = $derived(String(room?.code || room?.room_code || room?.id || '').toUpperCase());
  const participants = $derived.by(() => {
    const raw = room?.participants ?? room?.members ?? room?.viewers ?? room?.users;
    return Array.isArray(raw) ? raw : [];
  });
  const canControlPlayback = $derived.by(() => {
    if (!room) return false;
    if (typeof room.can_control === 'boolean') return room.can_control;
    const hostId = Number(room.host_user_id ?? room.host_id ?? 0);
    const myId = Number(currentUser?.id ?? 0);
    if (room.controller_only_host === true && hostId > 0 && myId > 0) {
      return hostId === myId;
    }
    if (room.allow_member_control || room.everyone_can_control) return true;
    if (hostId > 0 && myId > 0) return hostId === myId;
    if (room.host_username && currentUser?.username) return room.host_username === currentUser.username;
    return true;
  });

  function localAbsPosition() {
    const cur = Number(videoEl?.currentTime);
    const rel = Number.isFinite(cur) && cur >= 0 ? cur : 0;
    return Math.max(0, (Number(timeOffset) || 0) + rel);
  }

  function armRemoteGuard() {
    applyingRemoteSync = true;
    appliedState = null;
    localChangeWaiting = false;
    if (remoteGuardTimer) clearTimeout(remoteGuardTimer);
    remoteGuardTimer = setTimeout(() => {
      const sendNow = localChangeWaiting && differsFromApplied();
      applyingRemoteSync = false;
      remoteGuardTimer = null;
      localChangeWaiting = false;
      if (sendNow) schedulePushLocalState(true);
    }, 750);
  }

  // True when the video no longer matches what the room just set, so the viewer changed it.
  function differsFromApplied() {
    if (!videoEl || !appliedState) return false;
    const { paused, speed, position, atMs } = appliedState;
    if (Boolean(videoEl.paused) !== paused) return true;
    if (Math.abs((videoEl.playbackRate || 1) - speed) > 0.02) return true;
    const expected = position + (paused ? 0 : ((Date.now() - atMs) / 1000) * speed);
    return Math.abs(localAbsPosition() - expected) > 1.75;
  }

  function spawnReactionBurst(emoji, sender = '') {
    if (!emoji) return;
    const id = ++burstSeq;
    const leftPct = 15 + ((id * 23) % 70);
    floatingBursts = [...floatingBursts.slice(-14), { id, emoji, sender, leftPct }];
    setTimeout(() => {
      floatingBursts = floatingBursts.filter((b) => b.id !== id);
    }, 2400);
  }

  function recordChatMessage(raw) {
    if (!raw || typeof raw !== 'object') return;
    const kind = String(raw.kind || '').toLowerCase();
    const emoji = String(raw.emoji || '');
    const text = String(raw.text ?? raw.message ?? '').trim();
    const sender = String(raw.username || raw.sender || raw.user || t('Viewer'));
    const ts = String(raw.created_at || raw.ts || '');
    const key = String(raw.id || `${sender}:${emoji}:${text}:${ts}`);
    if (seenMsgKeys.has(key)) return;
    seenMsgKeys.add(key);
    if (seenMsgKeys.size > 200) {
      seenMsgKeys = new Set([...seenMsgKeys].slice(-120));
    }
    if (kind === 'reaction' || (emoji && (!text || text === emoji))) {
      spawnReactionBurst(emoji || text, sender);
      return;
    }
    if (emoji) spawnReactionBurst(emoji, sender);
    if (text || emoji) {
      messages = [...messages.slice(-79), { key, sender, text, emoji, ts }];
    }
  }

  function normalizeRoomPayload(payload) {
    const r = payload?.room && typeof payload.room === 'object' ? payload.room : payload;
    if (!r || typeof r !== 'object') return null;
    return r;
  }

  function applyRemoteRoomState(rawRoom, { fromJoin = false } = {}) {
    const next = normalizeRoomPayload(rawRoom);
    if (!next) return;
    const code = String(next.code || next.room_code || next.id || '').toUpperCase();
    if (roomCode && code && code !== roomCode && !fromJoin) return;

    const rev = Number(next.revision ?? next.rev ?? next.seq ?? -1);
    if (!fromJoin && rev >= 0 && lastStateRev >= 0 && rev < lastStateRev) {
      return;
    }
    if (rev >= 0) lastStateRev = rev;

    room = { ...(room || {}), ...next, code: code || roomCode };
    onRoomChange?.(room);

    if (Array.isArray(next.messages || next.recent_messages || next.chat)) {
      for (const m of (next.messages || next.recent_messages || next.chat)) {
        recordChatMessage(m);
      }
    }

    // Check if the room is playing a different file/title than the viewer currently has open.
    const st = next.state && typeof next.state === 'object' ? next.state : next;
    const remoteRel = String(st.rel_path ?? next.rel_path ?? '');
    const remoteTitleId = Number(st.title_id ?? next.title_id ?? 0);
    const remoteEpisodeId = Number(st.episode_id ?? next.episode_id ?? 0);
    const curRel = String(currentMedia?.relPath || '');
    const curTitleId = Number(currentMedia?.titleId || 0);
    const curEpisodeId = Number(currentMedia?.episodeId || 0);

    const mediaChanged =
      (remoteRel && remoteRel !== curRel) ||
      (!remoteRel && remoteTitleId > 0 && (remoteTitleId !== curTitleId || remoteEpisodeId !== curEpisodeId));

    const hasServerLivePos = Number.isFinite(Number(st.current_position_sec ?? next.current_position_sec));
    let targetPos = hasServerLivePos
      ? Number(st.current_position_sec ?? next.current_position_sec)
      : Number(st.position_sec ?? st.position_s ?? next.position_sec ?? next.position_s ?? NaN);
    const remotePaused = st.playing !== undefined ? !Boolean(st.playing) : Boolean(st.paused ?? next.paused ?? false);
    const remoteSpeed = Number(st.playback_rate ?? st.playback_speed ?? next.playback_rate ?? next.playback_speed ?? 1) || 1;
    const updatedMs = Number(st.updated_at_unix_ms ?? st.updated_at_ms ?? (st.updated_at ? Date.parse(String(st.updated_at)) : NaN));

    if (!hasServerLivePos && Number.isFinite(targetPos) && !remotePaused && Number.isFinite(updatedMs) && updatedMs > 0) {
      const driftSec = Math.max(0, Math.min(12, (Date.now() - updatedMs) / 1000));
      targetPos += driftSec * remoteSpeed;
    }

    if (mediaChanged && onSyncMedia) {
      armRemoteGuard();
      syncBadge = t('Syncing…');
      onSyncMedia({
        rel_path: remoteRel,
        root_id: String(st.root_id ?? next.root_id ?? ''),
        media_type: String(st.media_type ?? next.media_type ?? 'movie'),
        title_id: remoteTitleId,
        episode_id: remoteEpisodeId,
        title: String(st.title ?? next.title ?? ''),
        position_sec: Number.isFinite(targetPos) ? Math.max(0, targetPos) : 0,
        paused: remotePaused,
      });
      return;
    }

    if (!videoEl) return;

    // The viewer's own change is about to be sent; an older room state must not undo it.
    if (!fromJoin && (postStateTimer || (localChangeWaiting && differsFromApplied()))) return;

    const speedChanged = Math.abs((videoEl.playbackRate || 1) - remoteSpeed) > 0.02 && remoteSpeed > 0;
    // Only seek when drift exceeds 1.75 seconds so playback never micro-stutters.
    const seekNeeded = Number.isFinite(targetPos) && targetPos >= 0 && Math.abs(localAbsPosition() - targetPos) > 1.75;
    const pauseChanged = remotePaused !== Boolean(videoEl.paused);
    syncBadge = remotePaused ? t('Paused') : t('Synced');
    if (!speedChanged && !seekNeeded && !pauseChanged) return;

    armRemoteGuard();

    if (speedChanged) {
      try { videoEl.playbackRate = remoteSpeed; } catch {}
    }

    let streamRestarted = false;
    if (seekNeeded) {
      const relTarget = targetPos - (Number(timeOffset) || 0);
      if (onLiveSeek && (relTarget < 0 || !isBufferedAt(videoEl, relTarget))) {
        streamRestarted = true;
        onLiveSeek(targetPos);
      } else if (relTarget >= 0) {
        try { videoEl.currentTime = relTarget; } catch {}
      }
    }

    // A restarted stream pauses and seeks on its own, so nothing is compared while it loads.
    const applied = { paused: remotePaused, speed: videoEl.playbackRate || 1, position: localAbsPosition(), atMs: Date.now() };
    if (!streamRestarted) appliedState = applied;

    if (remotePaused && !videoEl.paused) {
      try { videoEl.pause(); } catch {}
    } else if (!remotePaused && videoEl.paused) {
      videoEl.play?.().catch((e) => {
        // The browser refused to start the video; that is not the viewer pausing the party.
        if (e?.name === 'NotAllowedError') applied.paused = true;
      });
    }
  }

  // Someone joined or left: the message carries no playback state, so the video is left alone.
  function applyRosterChange(data) {
    const next = { ...room };
    if (Array.isArray(data?.participants)) next.participants = data.participants;
    if (Number(data?.host_user_id) > 0) next.host_user_id = data.host_user_id;
    room = next;
    onRoomChange?.(room);
  }

  function isBufferedAt(el, sec) {
    if (!el?.buffered || el.buffered.length === 0) return !(Number(timeOffset) > 0);
    for (let i = 0; i < el.buffered.length; i++) {
      if (sec >= el.buffered.start(i) && sec <= el.buffered.end(i) + 1) return true;
    }
    return false;
  }

  function connectRoomSubscriptions(code) {
    disconnectRoomSubscriptions();
    if (!code) return;

    unsubEvents = subscribeEvents(
      ['message', 'watch_party.state', 'watch_party.chat', 'watch_party.updated', 'watch_party.reaction'],
      (msg) => {
        if (destroyed || !room) return;
        let payload = null;
        try {
          payload = JSON.parse(msg.data);
        } catch {
          return;
        }
        const evType = String(payload?.type || msg.type || '');
        if (!evType.startsWith('watch_party.')) return;
        const data = payload?.data && typeof payload.data === 'object' ? payload.data : payload;
        const evCode = String(data?.code || data?.room_code || data?.room?.code || '').toUpperCase();
        if (evCode && evCode !== code) return;

        if (evType === 'watch_party.chat' || evType === 'watch_party.reaction') {
          recordChatMessage(data?.chat || data?.reaction || data);
        } else if (evType === 'watch_party.updated') {
          applyRosterChange(data);
        } else {
          applyRemoteRoomState(data);
        }
      }
    );

    pollTimer = setInterval(async () => {
      if (destroyed || !roomCode) return;
      try {
        const res = await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(roomCode)}`);
        if (!res.ok) {
          if (destroyed || roomCode !== code) return;
          if (res.status === 404) closeRoom(t('Watch Party room ended.'));
          else if (res.status === 403) closeRoom(t('You are no longer in this Watch Party.'));
          return;
        }
        const d = await res.json();
        if (destroyed || roomCode !== code) return;
        const myId = Number(currentUser?.id ?? 0);
        if (myId > 0 && Array.isArray(d?.participants) && !d.participants.some((p) => Number(p.user_id) === myId)) {
          closeRoom(t('You are no longer in this Watch Party.'));
          return;
        }
        applyRemoteRoomState(d);
      } catch {}
    }, 5000);
  }

  function closeRoom(notice) {
    disconnectRoomSubscriptions();
    room = null;
    messages = [];
    chatOpen = false;
    errorMsg = '';
    onRoomChange?.(null);
    onNotice?.(notice);
  }

  function disconnectRoomSubscriptions() {
    if (unsubEvents) {
      unsubEvents();
      unsubEvents = null;
    }
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  function schedulePushLocalState(immediate = false) {
    if (!room || !roomCode || !canControlPlayback) return;
    if (applyingRemoteSync) {
      localChangeWaiting = true;
      return;
    }
    if (postStateTimer) clearTimeout(postStateTimer);
    const delay = immediate ? 40 : 240;
    postStateTimer = setTimeout(async () => {
      postStateTimer = null;
      if (destroyed || !room || !roomCode || applyingRemoteSync) return;
      const pos = localAbsPosition();
      const paused = videoEl ? Boolean(videoEl.paused) : true;
      syncBadge = paused ? t('Paused') : t('Synced');
      try {
        const res = await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(roomCode)}/state`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            position_sec: pos,
            position_s: pos,
            paused,
            playback_speed: videoEl?.playbackRate || 1,
            media_type: currentMedia?.mediaType || 'movie',
            title_id: Number(currentMedia?.titleId || 0),
            episode_id: Number(currentMedia?.episodeId || 0),
            rel_path: currentMedia?.relPath || '',
            root_id: currentMedia?.rootId || '',
            title: currentMedia?.title || '',
          }),
        });
        if (res.ok) {
          const d = await res.json().catch(() => null);
          const rev = Number(d?.revision ?? d?.room?.revision ?? -1);
          if (rev >= 0) lastStateRev = Math.max(lastStateRev, rev);
        }
      } catch {}
    }, delay);
  }

  // Attach play/pause/seeked listeners onto <video> to broadcast host/controller actions.
  $effect(() => {
    const el = videoEl;
    const activeCode = roomCode;
    if (!el || !activeCode) return;
    const onPlay = () => schedulePushLocalState(true);
    const onPause = () => schedulePushLocalState(true);
    const onSeeked = () => schedulePushLocalState(false);
    const onRate = () => schedulePushLocalState(false);
    el.addEventListener('play', onPlay);
    el.addEventListener('pause', onPause);
    el.addEventListener('seeked', onSeeked);
    el.addEventListener('ratechange', onRate);
    return () => {
      el.removeEventListener('play', onPlay);
      el.removeEventListener('pause', onPause);
      el.removeEventListener('seeked', onSeeked);
      el.removeEventListener('ratechange', onRate);
    };
  });

  // Broadcast media switches when the host picks a new episode/movie during an active party.
  let lastBroadcastMediaKey = '';
  $effect(() => {
    const mk = `${currentMedia?.relPath || ''}:${currentMedia?.titleId || 0}:${currentMedia?.episodeId || 0}`;
    if (!roomCode || !canControlPlayback || applyingRemoteSync) {
      lastBroadcastMediaKey = mk;
      return;
    }
    if (mk && mk !== '::0:0' && mk !== lastBroadcastMediaKey) {
      lastBroadcastMediaKey = mk;
      schedulePushLocalState(true);
    }
  });

  async function startParty() {
    if (busy) return;
    busy = true;
    errorMsg = '';
    try {
      const pos = localAbsPosition();
      const res = await fetch('/api/v1/watch-party/rooms', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: currentMedia?.mediaType || 'movie',
          title_id: Number(currentMedia?.titleId || 0),
          episode_id: Number(currentMedia?.episodeId || 0),
          rel_path: currentMedia?.relPath || '',
          root_id: currentMedia?.rootId || '',
          title: currentMedia?.title || '',
          poster_url: currentMedia?.posterUrl || '',
          position_sec: pos,
          position_s: pos,
          paused: videoEl ? Boolean(videoEl.paused) : true,
          playback_speed: videoEl?.playbackRate || 1,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        errorMsg = d.detail || t('Could not create Watch Party room.');
        return;
      }
      messages = [];
      seenMsgKeys = new Set();
      lastStateRev = -1;
      const created = normalizeRoomPayload(d);
      room = created;
      onRoomChange?.(room);
      const code = String(created?.code || created?.room_code || created?.id || '').toUpperCase();
      connectRoomSubscriptions(code);
      onNotice?.(`${t('Watch Party started — room code')} ${code}`);
    } catch {
      errorMsg = t('Network error starting Watch Party.');
    } finally {
      busy = false;
    }
  }

  async function joinParty(e) {
    e?.preventDefault?.();
    const code = joinCode.trim().toUpperCase().replace(/[^A-Z0-9]/g, '');
    if (!code || busy) return;
    busy = true;
    errorMsg = '';
    try {
      const res = await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(code)}/join`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        errorMsg = d.detail || t('Room code not found or expired.');
        return;
      }
      messages = [];
      seenMsgKeys = new Set();
      lastStateRev = -1;
      joinCode = '';
      applyRemoteRoomState(d, { fromJoin: true });
      connectRoomSubscriptions(String(room?.code || code).toUpperCase());
      onNotice?.(`${t('Joined Watch Party')} ${code}`);
    } catch {
      errorMsg = t('Network error joining Watch Party.');
    } finally {
      busy = false;
    }
  }

  async function leaveParty() {
    const code = roomCode;
    disconnectRoomSubscriptions();
    room = null;
    messages = [];
    chatOpen = false;
    errorMsg = '';
    onRoomChange?.(null);
    if (!code) return;
    try {
      await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(code)}/leave`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
      });
    } catch {}
  }

  async function sendReaction(emoji) {
    if (!roomCode) return;
    spawnReactionBurst(emoji, currentUser?.username || t('You'));
    try {
      await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(roomCode)}/react`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ emoji, text: '' }),
      });
    } catch {}
  }

  async function submitChat(e) {
    e?.preventDefault?.();
    const text = chatDraft.trim();
    if (!text || !roomCode || sendingChat) return;
    sendingChat = true;
    chatDraft = '';
    errorMsg = '';
    try {
      const res = await fetch(`/api/v1/watch-party/rooms/${encodeURIComponent(roomCode)}/react`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text, message: text, emoji: '' }),
      });
      if (res.ok) {
        const d = await res.json().catch(() => null);
        if (d?.chat || d?.message) recordChatMessage(d.chat || d);
        else recordChatMessage({ username: currentUser?.username || t('You'), text, created_at: new Date().toISOString() });
      } else {
        const d = await res.json().catch(() => ({}));
        chatDraft = text;
        errorMsg = d.detail || t('Could not send message.');
      }
    } catch {
      chatDraft = text;
      errorMsg = t('Could not send message.');
    } finally {
      sendingChat = false;
    }
  }

  async function copyRoomCode() {
    if (!roomCode) return;
    try {
      await navigator.clipboard.writeText(roomCode);
      copied = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => { copied = false; }, 1800);
    } catch {}
  }

  onDestroy(() => {
    destroyed = true;
    disconnectRoomSubscriptions();
    if (remoteGuardTimer) clearTimeout(remoteGuardTimer);
    if (postStateTimer) clearTimeout(postStateTimer);
    if (copyTimer) clearTimeout(copyTimer);
  });
</script>

<div class="wpb-wrap">
  {#if floatingBursts.length > 0}
    <div class="wpb-burst-layer" aria-hidden="true">
      {#each floatingBursts as b (b.id)}
        <span class="wpb-burst" style="left: {b.leftPct}%;">
          <span class="em">{b.emoji}</span>
          {#if b.sender}<small>{b.sender}</small>{/if}
        </span>
      {/each}
    </div>
  {/if}

  {#if !room}
    <div class="v-card wpb-lobby">
      <div class="wpb-lobby-left">
        <span class="wpb-ic"><Users size={16} /></span>
        <div>
          <strong>{t('Synchronized Watch Party')}</strong>
          <span>
            {currentMedia?.title
              ? `${t('Ready to host')}: ${currentMedia.title}`
              : t('Watch any movie or episode together in frame-accurate sync with live reactions & chat.')}
          </span>
        </div>
      </div>

      <div class="wpb-lobby-actions">
        <button
          type="button"
          class="v-btn sm-b"
          disabled={busy || (!currentMedia?.relPath && !currentMedia?.titleId)}
          title={!currentMedia?.relPath && !currentMedia?.titleId ? t('Start playing a movie or episode first to host a room') : t('Create a 6-character room code')}
          onclick={startParty}
        >
          <Play size={13} fill="currentColor" />
          <span>{busy ? t('Starting…') : t('Start Watch Party')}</span>
        </button>

        <form class="wpb-join-form" onsubmit={joinParty}>
          <input
            id="watch-party-join-code"
            name="watch_party_join_code"
            class="v-input wpb-code-in tnum"
            type="text"
            maxlength="8"
            placeholder={t('6-char code')}
            aria-label={t('6-character Watch Party room code')}
            bind:value={joinCode}
          />
          <button type="submit" class="v-btn-ghost sm-b" disabled={busy || joinCode.trim().length < 4}>
            {t('Join')}
          </button>
        </form>

        {#if onCloseBar}
          <button type="button" class="wpb-x" aria-label={t('Close Watch Party bar')} onclick={() => onCloseBar?.()}>
            <X size={15} />
          </button>
        {/if}
      </div>

      {#if errorMsg}
        <p class="wpb-err" role="alert">{errorMsg}</p>
      {/if}
    </div>
  {:else}
    <div class="v-card wpb-active">
      <div class="wpb-bar-row">
        <div class="wpb-room-meta">
          <button
            type="button"
            class="wpb-code-pill tnum"
            onclick={copyRoomCode}
            title={t('Click to copy room code')}
          >
            <Radio size={12} class="live-ic" />
            <strong>{roomCode}</strong>
            {#if copied}<Check size={12} /> <span>{t('Copied')}</span>{:else}<Copy size={12} />{/if}
          </button>

          <span class="v-pill emerald">{syncBadge}</span>

          <div class="wpb-avatars" title={participants.map((p) => p.username || p.name || '').filter(Boolean).join(', ')}>
            {#each participants.slice(0, 6) as p, i (p.user_id || p.username || i)}
              <span class="wpb-av">{String(p.username || p.name || '?').slice(0, 1).toUpperCase()}</span>
            {/each}
            <span class="wpb-pcount tnum">
              <Users size={12} /> {Math.max(1, Number(room.participant_count ?? participants.length) || 1)}
            </span>
          </div>
        </div>

        <div class="wpb-reactions" role="group" aria-label={t('Quick emoji reactions')}>
          {#each REACTIONS as em (em)}
            <button
              type="button"
              class="wpb-em-btn"
              aria-label={`${t('React')} ${em}`}
              onclick={() => sendReaction(em)}
            >
              {em}
            </button>
          {/each}
        </div>

        <div class="wpb-right-acts">
          <button
            type="button"
            class="v-btn-ghost sm-b"
            class:active={chatOpen}
            aria-expanded={chatOpen}
            onclick={() => { chatOpen = !chatOpen; }}
          >
            <MessageSquare size={13} />
            <span>{t('Chat')}</span>
            {#if messages.length > 0}<span class="wpb-cnt tnum">{messages.length}</span>{/if}
          </button>

          <button type="button" class="v-btn-danger sm-b" onclick={leaveParty}>
            <LogOut size={13} />
            <span>{t('Leave Party')}</span>
          </button>
        </div>
      </div>

      {#if chatOpen}
        <div class="wpb-chat-box">
          <div class="wpb-chat-feed" role="log" aria-live="polite">
            {#if messages.length === 0}
              <span class="wpb-chat-empty">{t('Say hi or tap a reaction — everyone in the room sees it live.')}</span>
            {:else}
              {#each messages as m (m.key)}
                <div class="wpb-msg">
                  <strong>{m.sender}:</strong>
                  <span>{#if m.emoji}{m.emoji} {/if}{m.text}</span>
                </div>
              {/each}
            {/if}
          </div>

          <form class="wpb-chat-form" onsubmit={submitChat}>
            <input
              id="watch-party-chat-msg"
              name="watch_party_chat_msg"
              class="v-input wpb-chat-in"
              type="text"
              maxlength="160"
              placeholder={t('Send a quick message to the party…')}
              aria-label={t('Watch Party chat message')}
              bind:value={chatDraft}
            />
            <button type="submit" class="v-btn sm-b" disabled={sendingChat || !chatDraft.trim()}>
              <Send size={13} />
              <span>{t('Send')}</span>
            </button>
          </form>
          {#if errorMsg}
            <p class="wpb-err" role="alert">{errorMsg}</p>
          {/if}
        </div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .wpb-wrap { position: relative; width: 100%; }

  .wpb-burst-layer {
    position: fixed; left: 0; right: 0; bottom: 96px; height: 220px;
    pointer-events: none; z-index: 260; overflow: hidden;
  }
  .wpb-burst {
    position: absolute; bottom: 0; display: inline-flex; flex-direction: column; align-items: center;
    animation: wpbFloat 2.3s ease-out forwards;
  }
  .wpb-burst .em { font-size: 1.85rem; filter: drop-shadow(0 6px 12px rgba(0, 0, 0, 0.5)); }
  .wpb-burst small {
    font-size: 0.66rem; font-weight: 700; padding: 1px 6px; border-radius: 999px;
    background: rgba(15, 23, 42, 0.85); color: #e2e8f0;
  }
  @keyframes wpbFloat {
    0% { transform: translateY(0) scale(0.75); opacity: 0; }
    15% { transform: translateY(-24px) scale(1.1); opacity: 1; }
    100% { transform: translateY(-185px) scale(0.95); opacity: 0; }
  }

  .wpb-lobby {
    display: flex; align-items: center; justify-content: space-between; gap: 14px; flex-wrap: wrap;
    padding: 12px 16px;
    background: linear-gradient(135deg, rgba(30, 27, 75, 0.55), rgba(15, 23, 42, 0.85));
    border-color: rgba(129, 140, 248, 0.28);
  }
  .wpb-lobby-left { display: flex; align-items: center; gap: 11px; min-width: 0; flex: 1; }
  .wpb-ic {
    width: 34px; height: 34px; border-radius: 10px; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(99, 102, 241, 0.22); color: #a5b4fc;
  }
  .wpb-lobby-left strong { display: block; font-size: 0.9rem; color: #f8fafc; }
  .wpb-lobby-left span { display: block; font-size: 0.78rem; color: #94a3b8; }

  .wpb-lobby-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .wpb-join-form { display: flex; align-items: center; gap: 6px; }
  .wpb-code-in {
    width: 124px; height: 34px; text-transform: uppercase; letter-spacing: 0.08em;
    font-weight: 700; font-size: 0.82rem; text-align: center;
  }
  .wpb-x {
    width: 32px; height: 32px; border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: transparent; color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }
  .wpb-err { width: 100%; margin: 2px 0 0; font-size: 0.79rem; color: #fca5a5; font-weight: 600; }

  .wpb-active {
    display: flex; flex-direction: column; gap: 10px; padding: 11px 15px;
    background: linear-gradient(135deg, rgba(30, 27, 75, 0.62), rgba(15, 23, 42, 0.9));
    border-color: rgba(129, 140, 248, 0.36);
  }
  .wpb-bar-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
  .wpb-room-meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .wpb-code-pill {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 11px;
    border-radius: 999px; border: 1px solid rgba(129, 140, 248, 0.55);
    background: rgba(99, 102, 241, 0.22); color: #e0e7ff; font-size: 0.8rem; cursor: pointer;
  }
  .wpb-code-pill strong { letter-spacing: 0.1em; }
  :global(.live-ic) { color: #34d399; }

  .wpb-avatars { display: inline-flex; align-items: center; gap: 4px; }
  .wpb-av {
    width: 24px; height: 24px; border-radius: 50%; display: grid; place-items: center;
    background: linear-gradient(135deg, #6366f1, #06b6d4); color: #fff;
    font-size: 0.68rem; font-weight: 800; border: 1px solid rgba(255, 255, 255, 0.25);
  }
  .wpb-pcount {
    display: inline-flex; align-items: center; gap: 4px; font-size: 0.76rem;
    font-weight: 700; color: #cbd5e1; margin-left: 4px;
  }

  .wpb-reactions { display: flex; align-items: center; gap: 4px; }
  .wpb-em-btn {
    width: 32px; height: 32px; border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(15, 23, 42, 0.65); font-size: 1rem; cursor: pointer;
    display: grid; place-items: center; transition: transform 0.12s ease, background 0.12s ease;
  }
  .wpb-em-btn:hover { transform: scale(1.16); background: rgba(99, 102, 241, 0.28); }

  .wpb-right-acts { display: flex; align-items: center; gap: 8px; }
  .wpb-cnt {
    padding: 1px 6px; border-radius: 999px; background: rgba(99, 102, 241, 0.35);
    color: #fff; font-size: 0.68rem; font-weight: 700;
  }

  .wpb-chat-box {
    display: flex; flex-direction: column; gap: 8px; padding-top: 8px;
    border-top: 1px solid rgba(148, 163, 184, 0.16);
  }
  .wpb-chat-feed {
    max-height: 150px; overflow-y: auto; display: flex; flex-direction: column; gap: 5px;
    padding: 6px 8px; border-radius: 9px; background: rgba(7, 11, 22, 0.58);
  }
  .wpb-chat-empty { font-size: 0.78rem; color: #64748b; }
  .wpb-msg { font-size: 0.8rem; color: #e2e8f0; display: flex; gap: 6px; flex-wrap: wrap; }
  .wpb-msg strong { color: #a5b4fc; }
  .wpb-chat-form { display: flex; gap: 8px; }
  .wpb-chat-in { flex: 1; min-width: 0; height: 34px; font-size: 0.82rem; }
  @media (max-width: 720px) {
    .wpb-reactions { overflow-x: auto; max-width: 100%; scrollbar-width: none; }
    .wpb-reactions::-webkit-scrollbar { display: none; }
    .wpb-em-btn { width: 40px; height: 40px; flex-shrink: 0; }
    .wpb-right-acts { flex-wrap: wrap; width: 100%; justify-content: flex-end; }
  }
</style>
