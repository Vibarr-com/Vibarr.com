<script>
  import { onDestroy } from 'svelte';
  import { portal } from '../lib/portal.js';
  import { t, tf, fmtNum } from '../lib/i18n.svelte.js';
  import { serverData } from '../lib/stores/serverData.svelte.js';
  import { profileDisplayName } from '../lib/profileName.js';
  import {
    X, Search, RefreshCw, ShieldAlert, Shield, Check, AlertTriangle,
    ChevronDown, ChevronRight, Download, Ban, Sparkles, Radio, CalendarClock
  } from '@lucide/svelte';

  let {
    target = null,
    onClose,
    onGrabbed,
    onOpenVPN,
    onOpenIndexers,
    onOpenClients,
    onNotice,
  } = $props();

  let loading = $state(false);
  let errorMsg = $state('');
  let errorCode = $state('');
  let outcome = $state(null);
  let filterQuery = $state('');
  let protocolFilter = $state('all'); // 'all' | 'usenet' | 'torrent'
  let showRejected = $state(false);
  let expandedIds = $state({});
  let grabbingId = $state('');
  let grabbedInfo = $state({}); // id -> { label, dispatched }
  let confirmForceId = $state('');
  let downgradeAsk = $state(null); // { id, current, candidate, force }
  let rowErrors = $state({}); // id -> { msg, pushFailed }
  let searchSeq = 0;
  let searchAbort = null;

  function abortActiveSearch() {
    if (searchAbort) {
      try { searchAbort.abort(); } catch {}
      searchAbort = null;
    }
  }

  onDestroy(() => {
    searchSeq++;
    abortActiveSearch();
  });
  let vpnBanner = $state(null);
  let retriedExpired = false;

  function shortId(id) {
    if (!id) return '';
    return id.length > 14 ? id.slice(0, 10) + '…' : id;
  }

  const friendlyProfileName = (id) => profileDisplayName(id, serverData.profiles);

  const protocolCounts = $derived.by(() => {
    const list = outcome?.candidates || [];
    let usenet = 0;
    let torrent = 0;
    for (const c of list) {
      if ((c.protocol || '').toLowerCase() === 'torrent') torrent++;
      else usenet++;
    }
    return { total: list.length, usenet, torrent };
  });

  const visibleCandidates = $derived.by(() => {
    const list = outcome?.candidates || [];
    const q = filterQuery.trim().toLowerCase();
    return list.filter((c) => {
      if (!showRejected && (!c.accepted || c.blocklisted)) return false;
      const p = (c.protocol || '').toLowerCase() === 'torrent' ? 'torrent' : 'usenet';
      if (protocolFilter !== 'all' && p !== protocolFilter) return false;
      if (!q) return true;
      return (
        c.release_title.toLowerCase().includes(q) ||
        (c.indexer_name || '').toLowerCase().includes(q) ||
        (c.protocol || '').toLowerCase().includes(q)
      );
    });
  });

  const hiddenCount = $derived.by(() => {
    const list = outcome?.candidates || [];
    if (showRejected) return 0;
    return list.filter((c) => !c.accepted || c.blocklisted).length;
  });

  $effect(() => {
    if (target) {
      filterQuery = '';
      protocolFilter = 'all';
      showRejected = false;
      expandedIds = {};
      grabbedInfo = {};
      confirmForceId = '';
      downgradeAsk = null;
      rowErrors = {};
      vpnBanner = null;
      retriedExpired = false;
      outcome = null;
      runSearch();
    } else {
      searchSeq++;
      abortActiveSearch();
      loading = false;
      outcome = null;
    }
  });

  async function runSearch() {
    const activeTarget = target;
    if (!activeTarget) return;
    const seq = ++searchSeq;
    abortActiveSearch();
    const ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
    searchAbort = ctrl;
    loading = true;
    errorMsg = '';
    errorCode = '';
    rowErrors = {};
    confirmForceId = '';
    downgradeAsk = null;
    try {
      const url =
        activeTarget.kind === 'movie'
          ? `/api/v1/movies/${activeTarget.titleId}/search`
          : activeTarget.kind === 'season'
            ? `/api/v1/tv/${activeTarget.titleId}/seasons/${activeTarget.season}/search`
            : `/api/v1/tv/${activeTarget.titleId}/episodes/${activeTarget.episodeId}/search`;
      const payload =
        activeTarget.kind === 'movie'
          ? { slot_id: activeTarget.slotId || 0 }
          : { profile_id: activeTarget.profileId || '' };
      const res = await fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
        signal: ctrl?.signal,
      });
      if (seq !== searchSeq) return;
      const data = await res.json().catch(() => ({}));
      if (seq !== searchSeq) return;
      if (!res.ok) {
        errorMsg = data.detail || `${t('Search failed')} (HTTP ${res.status})`;
        errorCode = data.code || '';
        outcome = null;
        return;
      }
      outcome = data;
      // If everything came back rejected or blocklisted, auto-reveal so the user sees why!
      if ((data.accepted || 0) === 0 && (data.candidates?.length || 0) > 0) {
        showRejected = true;
      }
    } catch (err) {
      if (seq !== searchSeq || err?.name === 'AbortError') return;
      errorMsg = t('Could not reach Vibarr while searching indexers — verify the server is running and retry.');
    } finally {
      if (seq === searchSeq) {
        if (searchAbort === ctrl) searchAbort = null;
        loading = false;
      }
    }
  }

  async function grabCandidate(cand, force = false, confirmDowngrade = false) {
    if (!target || grabbingId) return;
    grabbingId = cand.candidate_id;
    downgradeAsk = null;
    rowErrors = { ...rowErrors, [cand.candidate_id]: null };
    try {
      const url =
        target.kind === 'movie'
          ? `/api/v1/movies/${target.titleId}/grab`
          : target.kind === 'season'
            ? `/api/v1/tv/${target.titleId}/seasons/${target.season}/grab`
            : `/api/v1/tv/${target.titleId}/episodes/${target.episodeId}/grab`;
      const payload =
        target.kind === 'movie'
          ? { candidate_id: cand.candidate_id, slot_id: target.slotId, force, confirm_downgrade: confirmDowngrade }
          : { candidate_id: cand.candidate_id, force, confirm_downgrade: confirmDowngrade };
      const res = await fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));

      if (res.status === 409 && data.code === 'downgrade_needs_confirmation') {
        downgradeAsk = { id: cand.candidate_id, current: data.current || '', candidate: data.candidate || '', force };
        return;
      }
      if (res.status === 503 && data.code === 'vpn_kill_switch') {
        vpnBanner = {
          detail: data.detail || t('VPN kill switch blocked this torrent grab.'),
          status: data.vpn_status || 'down',
        };
        return;
      }
      if (res.status === 502 && data.code === 'client_push_failed') {
        const tried = (data.attempts || []).map((a) => `${a.client_name}: ${a.detail}`).join(' · ');
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: {
            msg: `${data.detail || t('The downloader rejected this release.')}${tried ? ' — ' + tried : ''}`,
            pushFailed: true,
          },
        };
        return;
      }
      if (res.status === 409 && data.code === 'protocol_disabled') {
        confirmForceId = '';
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: {
            msg: data.detail || t('This download protocol is disabled in your Workspace Profile (Settings → General).'),
            pushFailed: false,
          },
        };
        return;
      }
      if (res.status === 409 && data.code === 'duplicate_download') {
        confirmForceId = '';
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: {
            msg: `${t('Already active in your download queue')}${data.existing_id ? ` (${t('Download')} #${data.existing_id})` : ''}.`,
            pushFailed: false,
          },
        };
        return;
      }
      if (res.status === 422 && data.code === 'blocklisted') {
        confirmForceId = '';
        if (outcome?.candidates) {
          outcome = {
            ...outcome,
            candidates: outcome.candidates.map((x) => (x.candidate_id === cand.candidate_id ? { ...x, blocklisted: true } : x)),
          };
        }
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: { msg: t('This release is on your Release Blocklist (Activity → Blocklist).'), pushFailed: false },
        };
        return;
      }
      if (res.status === 422 && data.code === 'invalid_link') {
        confirmForceId = '';
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: { msg: t('Indexer returned an unusable or unsafe download link.'), pushFailed: false },
        };
        return;
      }
      if (res.status === 410 && data.code === 'candidate_expired' && !retriedExpired) {
        confirmForceId = '';
        retriedExpired = true;
        onNotice?.(t('Search results expired — refreshing live indexers…'));
        await runSearch();
        return;
      }
      if (!res.ok) {
        confirmForceId = '';
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: { msg: data.detail || `${t('Grab failed')} (HTTP ${res.status})`, pushFailed: false },
        };
        return;
      }

      confirmForceId = '';
      if (data.download?.state === 'blocked') {
        rowErrors = {
          ...rowErrors,
          [cand.candidate_id]: {
            msg: data.download.last_error || t('Blocked by malware hygiene guard.'),
            pushFailed: false,
          },
        };
        onNotice?.(t('Release blocked by download hygiene guard.'));
        await onGrabbed?.();
        return;
      }

      const d = data.dispatch || {};
      grabbedInfo = {
        ...grabbedInfo,
        [cand.candidate_id]: {
          label: d.dispatched ? `${t('Sent')} · ${d.client_name}` : t('Saved locally'),
          dispatched: !!d.dispatched,
        },
      };
      onNotice?.(
        d.dispatched
          ? `${t('Sent to')} ${d.client_name}${d.external_id ? ` (ID ${shortId(d.external_id)})` : ''}.`
          : t('Saved, but no downloader is switched on, so nothing was sent. Switch one on in Settings → Downloaders and Vibarr will search for it again.')
      );
      await onGrabbed?.();
    } catch (err) {
      rowErrors = {
        ...rowErrors,
        [cand.candidate_id]: { msg: err?.message || t('Network error during grab.'), pushFailed: false },
      };
    } finally {
      grabbingId = '';
    }
  }

  function toggleExpand(id) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  function onKeydown(e) {
    if (e.key !== 'Escape' || !target || grabbingId) return;
    const active = document.activeElement;
    if (active && (active.tagName === 'INPUT' || active.tagName === 'TEXTAREA') && /** @type {HTMLInputElement} */ (active).value) {
      return;
    }
    onClose?.();
  }

  function formatSize(gb) {
    if (!gb || gb <= 0) return '—';
    if (gb < 1) return `${Math.round(gb * 1024)} MB`;
    return `${fmtNum(gb, 2)} GB`;
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if target}
  <div class="rsm-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !grabbingId) onClose?.(); }}>
    <div class="rsm-dialog" role="dialog" aria-modal="true" aria-labelledby="rsm-title">
      <header class="rsm-head">
        <div class="rsm-head-txt">
          <p class="v-kicker">{t('Search Releases')}</p>
          <h3 id="rsm-title">{target.title} <span class="rsm-sub">· {target.subtitle}</span></h3>
          <div class="rsm-meta">
            {#if outcome?.profile_id}
              <span class="v-pill indigo"><Sparkles size={11} /> {friendlyProfileName(outcome.profile_id)}</span>
            {/if}
            {#if outcome?.query}
              <span class="rsm-query mono">{t('Query')}: "{outcome.query}"</span>
            {/if}
            {#if outcome}
              <span class="v-pill emerald tnum">{outcome.accepted || 0} {t('accepted')}</span>
              {#if (outcome.rejected || 0) > 0}
                <span class="v-pill coral tnum">{outcome.rejected} {t('rejected')}</span>
              {/if}
              {#if (outcome.blocklisted || 0) > 0}
                <span class="v-pill coral tnum">{outcome.blocklisted} {t('blocklisted')}</span>
              {/if}
            {/if}
          </div>
        </div>
        <div class="rsm-head-btns">
          <button type="button" class="v-btn-ghost sm" disabled={loading || !!grabbingId} onclick={runSearch} aria-label={t('Search Again')}>
            <RefreshCw size={14} class={loading ? 'spin' : ''} /> <span class="rsm-again-lbl">{t('Search Again')}</span>
          </button>
          <button type="button" class="rsm-close" aria-label={t('Close modal')} disabled={!!grabbingId} onclick={() => { if (!grabbingId) onClose?.(); }}>
            <X size={16} />
          </button>
        </div>
      </header>

      {#if outcome?.unaired}
        <div class="rsm-air-banner" class:guarded={outcome.air_date_guarded} role="status">
          <CalendarClock size={17} />
          <div class="rsm-air-copy">
            <strong>
              {t(outcome.air_date_guarded ? 'Air-Date Guard Active' : 'Unaired Episode Warning')} · {t('Scheduled')} {outcome.air_date}
            </strong>
            <p>
              {t(outcome.air_date_guarded
                ? 'Automated Missing Hunt skips this episode until its UTC air date. Manual grabs remain available below — watch for fake pre-release uploads.'
                : 'This episode has not aired yet (UTC). Air-Date Guard is currently off in Settings — verify release authenticity before grabbing.')}
            </p>
          </div>
        </div>
      {/if}

      {#if vpnBanner}
        <div class="rsm-vpn-banner" role="alert">
          <ShieldAlert size={18} />
          <div class="rsm-vpn-copy">
            <strong>{t('VPN Kill-Switch Active')} ({vpnBanner.status})</strong>
            <p>{t(vpnBanner.detail)} {t('Usenet releases below can still be grabbed safely.')}</p>
          </div>
          <button type="button" class="v-btn sm" onclick={() => { onClose?.(); onOpenVPN?.(); }}>
            {t('Open VPN Settings')}
          </button>
        </div>
      {/if}

      <div class="rsm-toolbar">
        <div class="rsm-search-box">
          <Search size={14} class="rsm-search-ic" />
          <input
            id="rsm-filter"
            name="rsm_filter"
            class="v-input rsm-search-in"
            type="search"
            placeholder={t('Filter releases, indexer, codec…')}
            bind:value={filterQuery}
          />
        </div>
        <label class="rsm-toggle">
          <input id="rsm-show-rejected" name="rsm_show_rejected" type="checkbox" bind:checked={showRejected} />
          <span>{t('Show rejected & blocklisted')} {#if hiddenCount > 0}<em class="tnum">({hiddenCount} {t('hidden')})</em>{/if}</span>
        </label>
        {#if protocolCounts.usenet > 0 && protocolCounts.torrent > 0}
          <div class="rsm-proto-chips" role="group" aria-label={t('Filter by protocol')}>
            <button type="button" class="proto-chip" class:active={protocolFilter === 'all'} aria-pressed={protocolFilter === 'all'} onclick={() => (protocolFilter = 'all')}>{t('All')} ({protocolCounts.total})</button>
            <button type="button" class="proto-chip" class:active={protocolFilter === 'usenet'} aria-pressed={protocolFilter === 'usenet'} onclick={() => (protocolFilter = 'usenet')}>Usenet ({protocolCounts.usenet})</button>
            <button type="button" class="proto-chip" class:active={protocolFilter === 'torrent'} aria-pressed={protocolFilter === 'torrent'} onclick={() => (protocolFilter = 'torrent')}>Torrent ({protocolCounts.torrent})</button>
          </div>
        {/if}
      </div>

      <div class="rsm-body">
        {#if loading}
          <div class="rsm-skeletons">
            {#each [1, 2, 3, 4] as _}
              <div class="rsm-skel"></div>
            {/each}
          </div>
        {:else if errorMsg}
          <div class="rsm-empty">
            <AlertTriangle size={26} class="warn-ic" />
            <h4>{t(errorCode === 'no_indexers' ? 'No Indexers Configured' : 'Indexer Search Error')}</h4>
            <p>{t(errorMsg)}</p>
            {#if errorCode === 'no_indexers'}
              <button type="button" class="v-btn" onclick={() => { onClose?.(); onOpenIndexers?.(); }}>
                <Radio size={14} /> {t('Open Index Master')}
              </button>
            {:else}
              <button type="button" class="v-btn-ghost" onclick={runSearch}>{t('Retry Search')}</button>
            {/if}
          </div>
        {:else if !outcome || visibleCandidates.length === 0}
          <div class="rsm-empty">
            <Search size={24} class="dim-ic" />
            <h4>{t('No Matching Releases')}</h4>
            <p>
              {#if (outcome?.candidates?.length || 0) === 0}
                {#if target.kind === 'season' && (outcome?.single_episodes || 0) > 0}
                  {t('No season packs found, but {n} single episodes of this season are available. Search each episode on its own row.').replace('{n}', String(outcome.single_episodes))}
                {:else}
                  {t('No releases found.')} {t('Healthy indexers searched')}: {outcome?.healthy_indexers ?? 0}.
                {/if}
                {#if (outcome?.healthy_indexers ?? 0) === 0}{t('Check Index Master for indexers in cooldown or invalid API keys.')}{/if}
              {:else}
                {t('Every result is hidden by your filters')} ({outcome.candidates.length}). {t('Turn on "Show rejected & blocklisted" or clear the filter box.')}
              {/if}
            </p>
            {#if (outcome?.candidates?.length || 0) === 0 && onOpenIndexers}
              <button type="button" class="v-btn-ghost sm" onclick={() => { onClose?.(); onOpenIndexers?.(); }}>
                <Radio size={14} /> {t('Open Index Master')}
              </button>
            {/if}
          </div>
        {:else}
          <div class="rsm-list">
            {#each visibleCandidates as c (c.candidate_id)}
              {@const isExpanded = !!expandedIds[c.candidate_id]}
              {@const gInfo = grabbedInfo[c.candidate_id]}
              {@const rErr = rowErrors[c.candidate_id]}
              {@const isGrabbing = grabbingId === c.candidate_id}
              <div class="rsm-row" class:rejected={!c.accepted} class:blocklisted={c.blocklisted}>
                <div class="rsm-row-main">
                  <button
                    type="button"
                    class="rsm-exp-btn"
                    aria-label={t('Toggle Explain-Why details')}
                    onclick={() => toggleExpand(c.candidate_id)}
                  >
                    {#if isExpanded}<ChevronDown size={15} />{:else}<ChevronRight size={15} />{/if}
                  </button>

                  <div class="rsm-info">
                    <button type="button" class="rsm-rel-title mono" onclick={() => toggleExpand(c.candidate_id)}>{c.release_title}</button>
                    <div class="rsm-badges">
                      {#if c.protocol === 'torrent'}
                        <span class="v-pill amber"><Shield size={11} /> Torrent</span>
                        {#if c.seeders_known}
                          <span class="v-pill tnum" class:emerald={c.seeders >= 10} class:amber={c.seeders > 0 && c.seeders < 10} class:coral={c.seeders <= 0}>
                            {c.seeders} {t('seeders')}
                          </span>
                        {/if}
                      {:else}
                        <span class="v-pill indigo">Usenet</span>
                      {/if}
                      {#if c.is_pack}
                        <span class="v-pill indigo">{t('Season Pack')}</span>
                      {/if}
                      <span class="v-pill tnum">{formatSize(c.size_gb)}</span>
                      <span class="rsm-idx">{c.indexer_name || t('Indexer')}</span>
                      {#if c.blocklisted}
                        <span class="v-pill coral"><Ban size={11} /> {t('Blocklisted')}</span>
                      {:else}
                        <span class="v-pill tnum" class:emerald={c.accepted} class:coral={!c.accepted}>
                          {t('Score')} {c.score}
                        </span>
                      {/if}
                      {#if c.rejected_reason && !c.blocklisted}
                        <span class="rsm-rej-note">{c.rejected_reason}</span>
                      {/if}
                    </div>
                  </div>

                  <div class="rsm-actions">
                    {#if c.blocklisted}
                      <span class="rsm-blocked-lbl">{t('Blocked')}</span>
                    {:else if gInfo}
                      <span class="v-pill" class:emerald={gInfo.dispatched} class:amber={!gInfo.dispatched}>
                        <Check size={13} /> {gInfo.label}
                      </span>
                    {:else if !c.accepted}
                      {#if confirmForceId === c.candidate_id}
                        <button
                          type="button"
                          class="v-btn sm danger"
                          disabled={!!grabbingId}
                          onclick={() => grabCandidate(c, true)}
                        >
                          {t(isGrabbing ? 'Grabbing…' : 'Confirm Override')}
                        </button>
                      {:else}
                        <button
                          type="button"
                          class="v-btn-ghost sm"
                          disabled={!!grabbingId}
                          onclick={() => (confirmForceId = c.candidate_id)}
                        >
                          {t('Grab Anyway')}
                        </button>
                      {/if}
                    {:else}
                      <button
                        type="button"
                        class="v-btn sm"
                        disabled={!!grabbingId}
                        onclick={() => grabCandidate(c, false)}
                      >
                        <Download size={13} /> {t(isGrabbing ? 'Grabbing…' : 'Grab')}
                      </button>
                    {/if}
                  </div>
                </div>

                {#if downgradeAsk?.id === c.candidate_id}
                  <div class="rsm-row-ask" role="alert">
                    <span>
                      {downgradeAsk.current && downgradeAsk.candidate
                        ? tf('This is lower quality than the file you have: {current} → {candidate}. Replace it anyway?', { current: downgradeAsk.current, candidate: downgradeAsk.candidate })
                        : t('This is lower quality than the file you have. Replace it anyway?')}
                    </span>
                    <span class="rsm-ask-btns">
                      <button type="button" class="v-btn-ghost sm" disabled={!!grabbingId} onclick={() => (downgradeAsk = null)}>
                        {t('Keep my file')}
                      </button>
                      <button type="button" class="v-btn sm danger" disabled={!!grabbingId} onclick={() => grabCandidate(c, downgradeAsk.force, true)}>
                        {t('Replace it')}
                      </button>
                    </span>
                  </div>
                {/if}

                {#if rErr}
                  <div class="rsm-row-err">
                    <span>{t(rErr.msg)}</span>
                    {#if rErr.pushFailed && onOpenClients}
                      <button type="button" class="v-btn-ghost sm" onclick={() => { onClose?.(); onOpenClients?.(); }}>
                        {t('Downloaders')}
                      </button>
                    {/if}
                  </div>
                {/if}

                {#if isExpanded}
                  <div class="rsm-why">
                    <span class="rsm-why-lbl">{t('Explain Why')}:</span>
                    {#if c.verdict?.reasons?.length}
                      <div class="rsm-chips">
                        {#each c.verdict.reasons as r}
                          <span
                            class="why-chip"
                            class:pos={r.impact > 0}
                            class:neg={r.impact < 0}
                            title={r.detail}
                          >
                            {r.impact > 0 ? `+${r.impact}` : r.impact} {r.rule}
                            <small>· {r.detail}</small>
                          </span>
                        {/each}
                      </div>
                    {:else}
                      <span class="rsm-why-empty">{c.verdict?.summary || t('No scoring rules triggered.')}</span>
                    {/if}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .rsm-backdrop {
    position: fixed;
    inset: 0;
    z-index: 200;
    background: rgba(6, 10, 19, 0.78);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 20px;
  }
  .rsm-dialog {
    width: min(940px, 96vw);
    max-height: 86vh;
    display: flex;
    flex-direction: column;
    border-radius: 16px;
    background: linear-gradient(180deg, rgba(18, 28, 48, 0.98) 0%, rgba(12, 19, 34, 0.99) 100%);
    border: 1px solid rgba(99, 102, 241, 0.34);
    box-shadow: 0 28px 70px rgba(0, 0, 0, 0.65), 0 0 0 1px rgba(129, 140, 248, 0.12);
    overflow: hidden;
  }
  .rsm-head {
    padding: 18px 20px 14px;
    border-bottom: 1px solid var(--stroke);
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 14px;
  }
  .rsm-head h3 {
    margin: 2px 0 6px;
    font-size: 1.08rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .rsm-sub { color: var(--muted); font-weight: 500; }
  .rsm-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 7px; }
  .rsm-query { font-size: 0.76rem; color: var(--muted); }
  .rsm-head-txt { flex: 1; min-width: 0; }
  .rsm-head h3, .rsm-query { overflow-wrap: anywhere; }
  .rsm-head-btns { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }
  .rsm-close {
    width: 34px; height: 34px; border-radius: 9px;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.65);
    color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .rsm-close:hover { color: #fff; border-color: rgba(129, 140, 248, 0.45); }

  .rsm-air-banner {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 11px 18px;
    background: rgba(245, 158, 11, 0.12);
    border-bottom: 1px solid rgba(245, 158, 11, 0.35);
    color: #fcd34d;
  }
  .rsm-air-banner.guarded {
    background: rgba(139, 92, 246, 0.14);
    border-bottom-color: rgba(139, 92, 246, 0.38);
    color: #c4b5fd;
  }
  .rsm-air-copy { flex: 1; font-size: 0.81rem; }
  .rsm-air-copy strong { display: block; margin-bottom: 2px; color: inherit; }
  .rsm-air-copy p { margin: 0; opacity: 0.92; }

  .rsm-vpn-banner {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 12px 18px;
    background: rgba(245, 158, 11, 0.14);
    border-bottom: 1px solid rgba(245, 158, 11, 0.38);
    color: #fde68a;
  }
  .rsm-vpn-copy { flex: 1; font-size: 0.82rem; }
  .rsm-vpn-copy strong { display: block; color: #fbbf24; margin-bottom: 2px; }
  .rsm-vpn-copy p { margin: 0; color: #fef3c7; }

  .rsm-toolbar {
    padding: 12px 20px;
    border-bottom: 1px solid var(--stroke);
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    background: rgba(10, 15, 28, 0.45);
  }
  .rsm-search-box { position: relative; display: flex; align-items: center; flex: 1; min-width: 220px; }
  :global(.rsm-search-ic) { position: absolute; left: 11px; color: var(--dim); pointer-events: none; }
  .rsm-search-in { padding-left: 34px; height: 36px; width: 100%; }
  .rsm-toggle {
    display: inline-flex; align-items: center; gap: 8px;
    font-size: 0.8rem; color: var(--muted); cursor: pointer; user-select: none;
  }
  .rsm-toggle em { font-style: normal; color: var(--dim); }

  .rsm-body {
    padding: 14px 20px 18px;
    overflow-y: auto;
    flex: 1;
    min-height: 220px;
  }
  .rsm-skeletons { display: flex; flex-direction: column; gap: 10px; }
  .rsm-skel {
    height: 64px;
    border-radius: 11px;
    background: linear-gradient(90deg, rgba(30, 41, 59, 0.45) 25%, rgba(51, 65, 85, 0.5) 50%, rgba(30, 41, 59, 0.45) 75%);
    background-size: 200% 100%;
    animation: shimmer 1.2s infinite;
  }
  @keyframes shimmer { 0% { background-position: 200% 0; } 100% { background-position: -200% 0; } }

  .rsm-empty {
    padding: 40px 20px;
    text-align: center;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
  }
  .rsm-empty h4 { margin: 4px 0 0; font-size: 1rem; }
  .rsm-empty p { margin: 0 0 8px; color: var(--muted); font-size: 0.84rem; max-width: 48ch; }
  :global(.warn-ic) { color: #fbbf24; }
  :global(.dim-ic) { color: var(--dim); }

  .rsm-list { display: flex; flex-direction: column; gap: 8px; }
  .rsm-row {
    border-radius: 11px;
    border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.72);
    padding: 11px 13px;
    transition: border-color 0.15s ease;
  }
  .rsm-row:hover { border-color: rgba(129, 140, 248, 0.35); }
  .rsm-row.rejected { opacity: 0.86; border-color: rgba(244, 63, 94, 0.25); }
  .rsm-row.blocklisted { opacity: 0.72; border-color: rgba(244, 63, 94, 0.35); }
  .rsm-row-main { display: flex; align-items: flex-start; gap: 10px; }
  .rsm-exp-btn {
    margin-top: 1px;
    width: 30px; height: 30px; border-radius: 7px;
    border: 1px solid transparent; background: transparent;
    color: var(--muted); display: grid; place-items: center; cursor: pointer; flex-shrink: 0;
  }
  .rsm-exp-btn:hover { background: rgba(99, 102, 241, 0.14); color: #e2e8f0; }

  .rsm-info { flex: 1; min-width: 0; }
  .rsm-rel-title {
    display: block; width: 100%; padding: 0; border: none; background: transparent;
    text-align: left; cursor: pointer;
    font-size: 0.82rem;
    font-weight: 600;
    color: #f1f5f9;
    word-break: break-word;
    line-height: 1.35;
    margin-bottom: 6px;
  }
  .rsm-rel-title:hover { color: #a5b4fc; }
  .rsm-proto-chips { display: inline-flex; align-items: center; gap: 5px; flex-wrap: wrap; }
  .proto-chip {
    padding: 4px 10px; border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; font-size: 0.74rem; font-weight: 600; cursor: pointer;
  }
  .proto-chip.active { border-color: #818cf8; background: rgba(99, 102, 241, 0.24); color: #e0e7ff; }
  .rsm-badges { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
  .rsm-idx { font-size: 0.76rem; color: var(--muted); }
  .rsm-rej-note { font-size: 0.74rem; color: #fda4af; }
  .rsm-actions { flex-shrink: 0; display: flex; align-items: center; gap: 6px; }
  .rsm-blocked-lbl { font-size: 0.76rem; font-weight: 600; color: #fb7185; padding: 4px 8px; }

  .rsm-row-ask {
    margin-top: 8px;
    margin-left: 34px;
    font-size: 0.8rem;
    color: #fcd34d;
    background: rgba(245, 158, 11, 0.12);
    border: 1px solid rgba(245, 158, 11, 0.32);
    padding: 8px 10px;
    border-radius: 7px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 10px;
  }
  .rsm-ask-btns { display: flex; gap: 6px; flex-shrink: 0; }

  .rsm-row-err {
    margin-top: 8px;
    margin-left: 34px;
    font-size: 0.77rem;
    color: #fda4af;
    background: rgba(244, 63, 94, 0.12);
    border: 1px solid rgba(244, 63, 94, 0.28);
    padding: 6px 10px;
    border-radius: 7px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }

  .rsm-why {
    margin-top: 10px;
    margin-left: 34px;
    padding-top: 9px;
    border-top: 1px dashed rgba(148, 163, 184, 0.2);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .rsm-why-lbl { font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.06em; color: var(--dim); font-weight: 700; }
  .rsm-why-empty { font-size: 0.78rem; color: var(--muted); }
  .rsm-chips { display: flex; flex-wrap: wrap; gap: 6px; }
  .why-chip {
    display: inline-flex; align-items: center; gap: 4px;
    font-size: 0.73rem; font-weight: 600;
    padding: 3px 8px; border-radius: 7px;
    background: rgba(148, 163, 184, 0.12); color: #cbd5e1;
    border: 1px solid rgba(148, 163, 184, 0.24);
  }
  .why-chip small { font-weight: 400; opacity: 0.85; }
  .why-chip.pos { background: rgba(16, 185, 129, 0.13); border-color: rgba(16, 185, 129, 0.32); color: #6ee7b7; }
  .why-chip.neg { background: rgba(244, 63, 94, 0.13); border-color: rgba(244, 63, 94, 0.34); color: #fda4af; }

  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; }
  :global(.spin) { animation: spin 0.9s linear infinite; }
  @keyframes spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
  .v-btn.sm, .v-btn-ghost.sm { padding: 6px 11px; font-size: 0.78rem; height: auto; }
  .v-btn.danger { background: linear-gradient(135deg, #e11d48, #be123c); color: #fff; }
  @media (max-width: 640px) {
    .rsm-backdrop { padding: 0; }
    .rsm-dialog { width: 100%; max-height: 100dvh; height: 100dvh; border-radius: 0; }
    .rsm-head { padding: 14px 14px 12px; gap: 10px; }
    .rsm-again-lbl { display: none; }
    .rsm-close { width: 40px; height: 40px; }
    .rsm-row-main { flex-wrap: wrap; }
    .rsm-exp-btn { width: 40px; height: 40px; }
    .rsm-actions { width: 100%; justify-content: flex-end; margin-top: 6px; }
    .rsm-actions button { min-height: 40px; }
    .rsm-rej-note { flex-basis: 100%; }
    .rsm-row-err, .rsm-row-ask, .rsm-why { margin-left: 0; }
  }
</style>
