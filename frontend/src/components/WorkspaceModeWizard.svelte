<script>
  import {
    Check, ArrowLeft, ArrowRight, Sparkles, Layers, Link2, Newspaper, Magnet, ShieldCheck,
    Users, Play, Tv, Cpu, MonitorPlay, Trophy, Recycle, AlertTriangle, X, Film, Radio,
  } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';

  // Shared Mode & Tools wizard: rendered inline as a Setup Wizard step (variant="setup") and as a
  // re-runnable modal from Settings → General (variant="modal"). It saves straight to /api/v1/settings.
  let {
    settings = null,
    noAuth = false,
    variant = 'setup',
    onSaved,
    onCancel,
    onBack,
  } = $props();

  const LEGACY_STACK = { standalone: 'vibarr', bridge: 'mixed', companion: 'apps_only' };

  function seed() {
    const s = settings || {};
    const rawStack = s.stack_mode || 'vibarr';
    const stack = LEGACY_STACK[rawStack] || rawStack;
    const protocol = s.download_mode || 'usenet';
    const legacySC = s.module_sports_creators === true;
    const isHousehold = s.hosting_mode === 'household' || s.requests_for_members === true;
    const rawScope = s.media_scope || 'both';
    const rawDelivery = s.delivery_mode || 'both';
    return {
      mediaScope: ['both', 'movies', 'tv', 'none'].includes(rawScope) ? rawScope : 'both',
      deliveryMode: ['both', 'ondemand', 'download'].includes(rawDelivery) ? rawDelivery : 'both',
      stack: ['vibarr', 'mixed', 'apps_only'].includes(stack) ? stack : 'vibarr',
      protocol: ['usenet', 'torrent', 'both'].includes(protocol) ? protocol : 'usenet',
      hostingMode: isHousehold ? 'household' : 'personal',
      requestsForMembers: isHousehold,
      queueGuard: typeof s.module_queue_guard === 'boolean'
        ? s.module_queue_guard
        : stack !== 'apps_only',
      tools: {
        module_requests: s.module_requests !== false,
        module_web_player: s.module_web_player !== false,
        module_iptv: s.module_iptv === true,
        module_media_convert: s.module_media_convert === true,
        module_creators: typeof s.module_creators === 'boolean' ? s.module_creators : legacySC,
        module_sports: typeof s.module_sports === 'boolean' ? s.module_sports : legacySC,
        module_cleanup: s.module_cleanup === true,
      },
    };
  }

  const initial = seed();
  let seededWithSaved = false;
  let mediaScope = $state(initial.mediaScope);
  let deliveryMode = $state(initial.deliveryMode);
  let stack = $state(initial.stack);
  let protocol = $state(initial.protocol);
  let hostingMode = $state(initial.hostingMode);
  let requestsForMembers = $state(initial.requestsForMembers);
  let queueGuard = $state(initial.queueGuard);
  let queueGuardTouched = $state(false);
  let tools = $state(initial.tools);
  let busy = $state(false);
  let error = $state('');
  let impact = $state(null);
  let phase = $state('scope'); // 'scope' | 'stack' | 'protocol' | 'tools'

  // If parent settings arrive asynchronously after mount (e.g. reloading SetupWizard on Step 4),
  // hydrate once from the loaded settings so defaults never overwrite existing configuration.
  $effect(() => {
    if (!seededWithSaved && settings && Object.keys(settings).length > 0) {
      seededWithSaved = true;
      const fresh = seed();
      mediaScope = fresh.mediaScope;
      deliveryMode = fresh.deliveryMode;
      stack = fresh.stack;
      protocol = fresh.protocol;
      hostingMode = fresh.hostingMode;
      requestsForMembers = fresh.requestsForMembers;
      queueGuard = fresh.queueGuard;
      tools = fresh.tools;
    }
  });

  const mediaScopeChoices = [
    { id: 'both', icon: Layers, title: 'Movies & TV Shows', badge: 'Recommended', desc: 'Full library, Smart Hunt, Calendar, and Requests for both movies and TV series.' },
    { id: 'movies', icon: Film, title: 'Movies Only', badge: 'Focused', desc: 'Streamlined for films only. Hides TV shows, seasons, and episodes everywhere — Smart Hunt focuses strictly on movies.' },
    { id: 'tv', icon: Tv, title: 'TV Shows Only', badge: 'Focused', desc: 'Streamlined for series & episodes only. Hides movie pages and filters — Smart Hunt focuses strictly on TV shows.' },
    { id: 'none', icon: Radio, title: 'None (Watch / IPTV Only)', badge: 'Minimal', desc: 'Skip movie/TV automation, indexers, requests, and downloaders. Use Vibarr purely to watch your library, Live TV (IPTV), or convert videos.' },
  ];

  const protocolSourceLabel = $derived(
    protocol === 'usenet' ? 'Usenet'
    : protocol === 'torrent' ? 'Torrents'
    : 'Usenet or Torrents'
  );

  const deliveryChoices = $derived([
    { id: 'both', icon: Sparkles, title: 'Stream on Demand + Download & Keep', badge: 'Recommended', desc: 'Stream Library titles instantly over {source} with a small 2 GB rolling cache, or save favorites permanently to your drives with 1 click.' },
    { id: 'ondemand', icon: Play, title: 'Stream on Demand Only', badge: 'Zero Storage', desc: 'Save massive disk space — add titles to your Library and stream them on demand over {source} without keeping permanent files on disk.' },
    { id: 'download', icon: Layers, title: 'Download & Keep Only', badge: 'Traditional Server', desc: 'Classic media server mode: download and organize complete media files onto your drives, hiding On-Demand streaming options.' },
  ]);

  const stackChoices = [
    { id: 'vibarr', icon: Sparkles, title: 'Vibarr Only', badge: 'Recommended', desc: 'Native all-in-one standalone mode. Vibarr finds, downloads, organizes and plays everything itself, with no bridge or companion clutter.' },
    { id: 'mixed', icon: Layers, title: 'Mixed Use', badge: 'Vibarr + 3rd-Party Apps', desc: 'Run Vibarr natively alongside your existing Radarr, Sonarr or Prowlarr apps.' },
    { id: 'apps_only', icon: Link2, title: '3rd-Party Apps Only', badge: 'Companion Mode', desc: 'A clean front-end for your existing Radarr, Sonarr and Prowlarr, without standalone downloader clutter.' },
  ];

  const protocolChoices = [
    { id: 'usenet', icon: Newspaper, title: 'Usenet Only (Recommended)', desc: 'Fast, encrypted Usenet for both full downloads and instant Watch on Demand streaming with Newznab indexers & Queue Guard. Torrents stay off by default.' },
    { id: 'torrent', icon: Magnet, title: 'Torrents Only', desc: 'Built-in BitTorrent & magnet engine for downloads and streaming with Torznab indexers, fail-closed VPN Guard & Queue Guard.' },
    { id: 'both', icon: Layers, title: 'Both (Usenet & Torrents)', desc: 'Full built-in Usenet & BitTorrent support for downloads and streaming, protected by VPN Guard and Queue Guard.' },
  ];

  const watchChoices = [
    { key: 'module_web_player', icon: Play, title: 'Web Player', desc: 'Stream movies & TV in your browser with subtitles & Continue Watching.' },
    { key: 'module_iptv', icon: Tv, title: 'Live TV (IPTV)', desc: 'Watch M3U/M3U8 channels with an interactive XMLTV guide & favorites.' },
  ];

  const extraToolChoices = [
    { key: 'module_media_convert', icon: Cpu, title: 'Media Convert', desc: 'Optimize & shrink library videos using your GPU.' },
    { key: 'module_cleanup', icon: Recycle, title: 'Storage Cleanup', desc: 'Auto-prune watched media safely (starts in Dry-Run).' },
    { key: 'module_creators', icon: MonitorPlay, title: 'Creator Channels', desc: 'Save videos from YouTube channels into your library.', automationOnly: true },
    { key: 'module_sports', icon: Trophy, title: 'Sports & Events', desc: 'Keep track of games, races and fights, and search your indexers for them.', automationOnly: true },
  ];

  const visibleToolCards = $derived([
    ...watchChoices,
    ...extraToolChoices.filter((c) => showAutomation || !c.automationOnly),
  ]);

  const isNoAuth = $derived(noAuth || settings?.auth_mode === 'no_auth');

  $effect(() => {
    if (isNoAuth) {
      hostingMode = 'personal';
      requestsForMembers = false;
    }
  });

  const showAutomation = $derived(mediaScope !== 'none');
  const showProtocol = $derived(showAutomation && stack !== 'apps_only');
  const phases = $derived.by(() => {
    const list = [{ id: 'scope', label: 'Media' }];
    if (showAutomation) list.push({ id: 'stack', label: 'Stack' });
    if (showProtocol) list.push({ id: 'protocol', label: 'Sources' });
    if (showAutomation) list.push({ id: 'delivery', label: 'Playback' });
    list.push({ id: 'hosting', label: 'Users' });
    list.push({ id: 'tools', label: 'Tools' });
    return list;
  });
  const phaseIndex = $derived(Math.max(0, phases.findIndex((p) => p.id === phase)));
  const isFirstPhase = $derived(phaseIndex === 0);
  const isLastPhase = $derived(phaseIndex === phases.length - 1);

  let wmwRoot = $state(null);
  const requestsRequired = $derived(showAutomation && stack === 'vibarr');

  function scrollWizardTop() {
    const scroller = wmwRoot?.closest?.('.setup-main, .wp-modal, .osw-body');
    if (scroller) scroller.scrollTop = 0;
    if (typeof window !== 'undefined') window.scrollTo({ top: 0, behavior: 'instant' });
  }

  function goNextPhase() {
    error = '';
    impact = null;
    if (phaseIndex + 1 < phases.length) {
      phase = phases[phaseIndex + 1].id;
      scrollWizardTop();
    }
  }

  function goPrevPhase() {
    error = '';
    impact = null;
    if (phaseIndex > 0) {
      phase = phases[phaseIndex - 1].id;
      scrollWizardTop();
    }
  }

  // Queue Guard's live description adapts to the protocol it will be protecting.
  const QUEUE_GUARD_DESC = {
    usenet: 'Usenet protection: catches failed unpacks, encrypted or passworded archives, malware and stuck grabs, then swaps in a clean release.',
    torrent: 'Torrent protection: catches zero-peer stalls, metadata hangs and malware, and tidies up finished seeds for you.',
    both: 'Full Usenet + Torrent protection: failed unpacks, encrypted archives, zero-peer stalls, metadata hangs, malware and seeding cleanup.',
  };
  const queueGuardDesc = $derived(QUEUE_GUARD_DESC[protocol] || QUEUE_GUARD_DESC.usenet);

  // Queue Guard is on for every native protocol until the user flips it themselves.
  function pickProtocol(id) {
    protocol = id;
    impact = null;
    if (!queueGuardTouched) queueGuard = stack !== 'apps_only';
  }

  function pickMediaScope(id) {
    mediaScope = id;
    impact = null;
    if (id === 'none') {
      tools.module_requests = false;
      requestsForMembers = false;
      queueGuard = false;
      if (!tools.module_web_player && !tools.module_iptv) {
        tools.module_web_player = true;
        tools.module_iptv = true;
      }
    } else {
      if (stack === 'vibarr') tools.module_requests = true;
      if (!queueGuardTouched) queueGuard = stack !== 'apps_only';
    }
  }

  function pickDeliveryMode(id) {
    deliveryMode = id;
    impact = null;
    if (id === 'both' || id === 'ondemand') {
      tools.module_web_player = true;
    }
  }

  function pickStack(id) {
    stack = id;
    impact = null;
    if (id === 'vibarr' && mediaScope !== 'none') tools.module_requests = true;
    if (!queueGuardTouched) queueGuard = id !== 'apps_only' && mediaScope !== 'none';
  }

  // One-click exit for first-run setup: the choices marked Recommended, nothing optional switched on.
  function useRecommended() {
    mediaScope = 'both';
    deliveryMode = 'both';
    stack = 'vibarr';
    protocol = 'usenet';
    queueGuard = true;
    hostingMode = 'personal';
    requestsForMembers = false;
    tools = {
      module_requests: true,
      module_web_player: true,
      module_iptv: false,
      module_media_convert: false,
      module_creators: false,
      module_sports: false,
      module_cleanup: false,
    };
    return save(false);
  }

  function impactMessage(imp) {
    if (!imp) return '';
    const parts = [];
    const off = imp.disabled_protocols || [];
    if (imp.torrent_active > 0) {
      parts.push(t('{n} active torrent operation(s) will be stopped and torrent clients & indexers turned off.').replace('{n}', String(imp.torrent_active)));
    } else if (off.includes('torrent')) parts.push(t('Torrent indexers and the built-in torrent downloader will be turned off.'));
    if (imp.usenet_active > 0) {
      parts.push(t('{n} active NZB operation(s) will be stopped and Usenet clients & indexers turned off.').replace('{n}', String(imp.usenet_active)));
    } else if (off.includes('usenet')) parts.push(t('Usenet indexers and the built-in Usenet downloader will be turned off.'));
    if (parts.length > 0) parts.push(t('Switching back later does not turn them on again. You will need to turn each one on yourself.'));
    return parts.join(' ');
  }

  function payload(confirmStop) {
    const noAuto = mediaScope === 'none';
    return {
      media_scope: mediaScope,
      delivery_mode: deliveryMode,
      stack_mode: stack,
      download_mode: protocol,
      downloader_mode: 'builtin',
      hosting_mode: hostingMode,
      module_queue_guard: noAuto ? false : Boolean(queueGuard),
      module_requests: noAuto ? false : (requestsRequired ? true : tools.module_requests),
      requests_for_members: noAuto ? false : Boolean((requestsRequired || tools.module_requests) && (hostingMode === 'household' || requestsForMembers)),
      module_web_player: tools.module_web_player,
      module_iptv: tools.module_iptv,
      module_media_convert: tools.module_media_convert,
      module_creators: tools.module_creators,
      module_sports: tools.module_sports,
      module_sports_creators: tools.module_creators || tools.module_sports,
      module_cleanup: tools.module_cleanup,
      confirm_stop: confirmStop,
    };
  }

  async function save(confirmStop = false) {
    error = '';
    busy = true;
    try {
      if (!confirmStop) {
        const q = new URLSearchParams({ download_mode: protocol, stack_mode: stack });
        const ir = await fetch(`/api/v1/settings/workspace/impact?${q}`);
        if (ir.ok) {
          const data = await ir.json().catch(() => null);
          // In first-run setup there is nothing to turn off yet.
          const turnsOff = variant === 'modal' && data?.disabled_protocols?.length > 0;
          if (data && (data.active_count > 0 || turnsOff)) {
            impact = data;
            return;
          }
        }
      }
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload(confirmStop && impact?.active_count > 0)),
      });
      if (res.status === 409) {
        const d = await res.json().catch(() => ({}));
        if (d.impact) {
          impact = d.impact;
          return;
        }
      }
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        error = d.detail || t('Could not save workspace profile.');
        return;
      }
      impact = null;
      const updated = await res.json().catch(() => null);
      onSaved?.(updated);
    } catch {
      error = t('Network error saving workspace profile.');
    } finally {
      busy = false;
    }
  }
</script>

<div class="wmw" class:in-modal={variant === 'modal'} bind:this={wmwRoot}>
  <div class="wmw-head">
    <div>
      <h2 id="wmw-title">{t('Workspace Mode & Tools')}</h2>
      <p class="wmw-lede">{t('Pick how you will use Vibarr and which optional tools to show. Everything you skip stays out of your sidebar.')}</p>
    </div>
    {#if variant === 'modal'}
      <button type="button" class="wmw-close" aria-label={t('Close')} onclick={() => onCancel?.()}><X size={16} /></button>
    {/if}
  </div>
  <p class="wmw-reassure"><Check size={14} /> {t('You can re-run this wizard anytime from Settings → General.')}</p>

  <!-- Phased Step Indicator -->
  <nav class="wmw-steps" aria-label={t('Setup phases')}>
    {#each phases as ph, idx (ph.id)}
      <button
        type="button"
        class="wmw-step"
        class:active={phase === ph.id}
        class:done={idx < phaseIndex}
        aria-current={phase === ph.id ? 'step' : undefined}
        onclick={() => { error = ''; impact = null; phase = ph.id; }}
      >
        <span class="wmw-step-num">
          {#if idx < phaseIndex}<Check size={12} strokeWidth={3} />{:else}{idx + 1}{/if}
        </span>
        <span class="wmw-step-lbl">{t(ph.label)}</span>
      </button>
      {#if idx < phases.length - 1}
        <span class="wmw-step-sep" class:done={idx < phaseIndex} aria-hidden="true"></span>
      {/if}
    {/each}
  </nav>

  {#if error}<div class="wmw-err" role="alert">{error}</div>{/if}

  {#if phase === 'scope'}
    <section class="wmw-section" aria-labelledby="wmw-scope-heading">
      <h3 id="wmw-scope-heading" class="wmw-heading">{t('Step')} 1 · {t('What Are You Collecting?')}</h3>
      <div class="wmw-scope-grid" role="radiogroup" aria-labelledby="wmw-scope-heading">
        {#each mediaScopeChoices as c (c.id)}
          <label class="v-tile wmw-tile" class:selected={mediaScope === c.id} class:featured={c.id === 'both'}>
            <input
              id="wmw-scope-{c.id}"
              name="wmw_media_scope"
              type="radio"
              value={c.id}
              checked={mediaScope === c.id}
              class="wmw-sr"
              onchange={() => pickMediaScope(c.id)}
            />
            <div class="wmw-tile-top">
              <span class="wmw-ic"><c.icon size={18} /></span>
              <span class="v-pill" class:emerald={c.id === 'both'} class:cyan={c.id !== 'both'}>{t(c.badge)}</span>
              {#if mediaScope === c.id}<span class="wmw-tick"><Check size={13} strokeWidth={3} /></span>{/if}
            </div>
            <strong>{t(c.title)}</strong>
            <p>{t(c.desc)}</p>
          </label>
        {/each}
      </div>
    </section>
  {:else if phase === 'protocol' && showProtocol}
    <section class="wmw-section" aria-labelledby="wmw-proto-heading">
      <h3 id="wmw-proto-heading" class="wmw-heading">{t('Step')} {phaseIndex + 1} · {t('How Will You Get Your Media? (Usenet / Torrents)')}</h3>
      <div class="wmw-proto-list" role="radiogroup" aria-labelledby="wmw-proto-heading">
        {#each protocolChoices as c (c.id)}
          <label class="wmw-row" class:on={protocol === c.id}>
            <input
              id="wmw-proto-{c.id}"
              name="wmw_download_mode"
              type="radio"
              value={c.id}
              checked={protocol === c.id}
              class="wmw-radio"
              onchange={() => pickProtocol(c.id)}
            />
            <span class="wmw-ic sm"><c.icon size={16} /></span>
            <div class="wmw-row-text">
              <strong>{t(c.title)}</strong>
              <span>{t(c.desc)}</span>
            </div>
          </label>
        {/each}
      </div>
    </section>
  {:else if phase === 'delivery' && showAutomation}
    <section class="wmw-section" aria-labelledby="wmw-delivery-heading">
      <h3 id="wmw-delivery-heading" class="wmw-heading">{t('Step')} {phaseIndex + 1} · {t('How Do You Want to Watch?')}</h3>
      <div class="wmw-stack-grid" role="radiogroup" aria-labelledby="wmw-delivery-heading">
        {#each deliveryChoices as c (c.id)}
          <label class="v-tile wmw-tile" class:selected={deliveryMode === c.id} class:featured={c.id === 'both'}>
            <input
              id="wmw-delivery-{c.id}"
              name="wmw_delivery_mode"
              type="radio"
              value={c.id}
              checked={deliveryMode === c.id}
              class="wmw-sr"
              onchange={() => pickDeliveryMode(c.id)}
            />
            <div class="wmw-tile-top">
              <span class="wmw-ic"><c.icon size={18} /></span>
              <span class="v-pill" class:emerald={c.id === 'both'} class:cyan={c.id !== 'both'}>{t(c.badge)}</span>
              {#if deliveryMode === c.id}<span class="wmw-tick"><Check size={13} strokeWidth={3} /></span>{/if}
            </div>
            <strong>{t(c.title)}</strong>
            <p>{t(c.desc).replace('{source}', t(protocolSourceLabel))}</p>
          </label>
        {/each}
      </div>
    </section>
  {:else if phase === 'stack' && showAutomation}
    <section class="wmw-section" aria-labelledby="wmw-stack-heading">
      <h3 id="wmw-stack-heading" class="wmw-heading">{t('Step')} {phaseIndex + 1} · {t('Choose Your Stack Mode')}</h3>
      <div class="wmw-stack-grid" role="radiogroup" aria-labelledby="wmw-stack-heading">
        {#each stackChoices as c (c.id)}
          <label class="v-tile wmw-tile" class:selected={stack === c.id} class:featured={c.id === 'vibarr'}>
            <input
              id="wmw-stack-{c.id}"
              name="wmw_stack_mode"
              type="radio"
              value={c.id}
              checked={stack === c.id}
              class="wmw-sr"
              onchange={() => pickStack(c.id)}
            />
            <div class="wmw-tile-top">
              <span class="wmw-ic"><c.icon size={18} /></span>
              <span class="v-pill" class:emerald={c.id === 'vibarr'} class:cyan={c.id !== 'vibarr'}>{t(c.badge)}</span>
              {#if stack === c.id}<span class="wmw-tick"><Check size={13} strokeWidth={3} /></span>{/if}
            </div>
            <strong>{t(c.title)}</strong>
            <p>{t(c.desc)}</p>
          </label>
        {/each}
      </div>
    </section>
  {:else if phase === 'hosting'}
    <section class="wmw-section" aria-labelledby="wmw-hosting-heading">
      <h3 id="wmw-hosting-heading" class="wmw-heading">{t('Step')} {phaseIndex + 1} · {t('Who Uses This Server?')}</h3>
      <div class="wmw-scope-grid" role="radiogroup" aria-labelledby="wmw-hosting-heading">
        <label class="v-tile wmw-tile" class:selected={hostingMode === 'personal'} class:featured={hostingMode === 'personal'}>
          <input
            id="wmw-hosting-personal"
            name="wmw_hosting_mode"
            type="radio"
            value="personal"
            checked={hostingMode === 'personal'}
            class="wmw-sr"
            onchange={() => { hostingMode = 'personal'; requestsForMembers = false; }}
          />
          <div class="wmw-tile-top">
            <span class="wmw-ic"><Sparkles size={18} /></span>
            <span class="v-pill emerald">{t('Solo Server')}</span>
            {#if hostingMode === 'personal'}<span class="wmw-tick"><Check size={13} strokeWidth={3} /></span>{/if}
          </div>
          <strong>{t('Personal (Just Me)')}</strong>
          <p>{t('Streamlined solo setup — hides multi-user approval queues, invite links, and guest quotas. Easy to expand to a household anytime.')}</p>
        </label>

        <label class="v-tile wmw-tile" class:selected={hostingMode === 'household' && !isNoAuth} class:featured={hostingMode === 'household' && !isNoAuth} class:disabled-tile={isNoAuth}>
          <input
            id="wmw-hosting-household"
            name="wmw_hosting_mode"
            type="radio"
            value="household"
            disabled={isNoAuth}
            checked={hostingMode === 'household' && !isNoAuth}
            class="wmw-sr"
            onchange={() => { if (!isNoAuth) { hostingMode = 'household'; requestsForMembers = true; tools.module_requests = true; } }}
          />
          <div class="wmw-tile-top">
            <span class="wmw-ic"><Users size={18} /></span>
            <span class="v-pill" class:cyan={!isNoAuth} class:coral={isNoAuth}>{t(isNoAuth ? 'Unavailable (No Login)' : 'Multi-User')}</span>
            {#if hostingMode === 'household' && !isNoAuth}<span class="wmw-tick"><Check size={13} strokeWidth={3} /></span>{/if}
          </div>
          <strong>{t('Household & Friends')}</strong>
          <p>{t(isNoAuth
            ? 'Disabled while login is turned off. External accounts, invites, and member requests require Login Mode.'
            : 'Unlock member & Child-Safe accounts, shareable invite links, request quotas, guest expiration dates, and per-user stream limits.'
          )}</p>
        </label>
      </div>
    </section>
  {:else}
    <section class="wmw-section" aria-labelledby="wmw-tools-heading">
      <h3 id="wmw-tools-heading" class="wmw-heading">{t('Step')} {phaseIndex + 1} · {t('Pick Your Optional Tools')}</h3>

      <div class="wmw-tools-grid">
        {#each visibleToolCards as c (c.key)}
          <label class="wmw-tool-card" class:on={tools[c.key]}>
            <span class="wmw-ic sm"><c.icon size={15} /></span>
            <div class="wmw-row-text">
              <strong>{t(c.title)}</strong>
              <span>{t(c.desc)}</span>
            </div>
            <input
              id="wmw-tool-{c.key}"
              name="wmw_tool_{c.key}"
              type="checkbox"
              role="switch"
              class="wmw-switch"
              bind:checked={tools[c.key]}
            />
          </label>
        {/each}
      </div>

      {#if showAutomation && (!requestsRequired || showProtocol)}
        <details class="wmw-adv">
          <summary>{t('Advanced automation toggles')} ({t('Queue Guard')}: {queueGuard ? t('On') : t('Off')})</summary>
          <div class="wmw-adv-body">
            {#if !requestsRequired}
              <label class="wmw-row" class:on={tools.module_requests}>
                <span class="wmw-ic sm"><Users size={15} /></span>
                <div class="wmw-row-text">
                  <strong>{t('Discover & Requests')}</strong>
                  <span>{t('Browse trending movies & TV with Smart Hunt and add titles straight to your library.')}</span>
                </div>
                <input
                  id="wmw-tool-module_requests"
                  name="wmw_tool_module_requests"
                  type="checkbox"
                  role="switch"
                  class="wmw-switch"
                  bind:checked={tools.module_requests}
                />
              </label>
            {/if}
            {#if showProtocol}
              <label class="wmw-row" class:on={queueGuard}>
                <span class="wmw-ic sm"><ShieldCheck size={15} /></span>
                <div class="wmw-row-text">
                  <strong>{t('Queue Guard')}</strong>
                  <span>{t(queueGuardDesc)}</span>
                </div>
                <input
                  id="wmw-queue-guard"
                  name="wmw_queue_guard"
                  type="checkbox"
                  role="switch"
                  class="wmw-switch"
                  bind:checked={queueGuard}
                  onchange={() => (queueGuardTouched = true)}
                />
              </label>
            {/if}
          </div>
        </details>
      {/if}
    </section>
  {/if}

  {#if impact}
    <div class="wmw-impact" role="alert">
      <AlertTriangle size={18} />
      <div>
        {#if impact.active_count > 0}<strong>{t('Active downloads will be stopped')}</strong>{/if}
        <span>{impactMessage(impact)}</span>
      </div>
    </div>
  {/if}

  <div class="wmw-actions">
    {#if isFirstPhase}
      {#if variant === 'setup'}
        <button type="button" class="v-btn-ghost" onclick={() => onBack?.()}><ArrowLeft size={14} /> {t('Back')}</button>
      {:else}
        <button type="button" class="v-btn-ghost" onclick={() => onCancel?.()}>{t('Cancel')}</button>
      {/if}
    {:else}
      <button type="button" class="v-btn-ghost" onclick={goPrevPhase}><ArrowLeft size={14} /> {t('Back')}</button>
    {/if}

    {#if variant === 'setup' && !(impact && impact.active_count > 0)}
      <button
        type="button"
        class="v-btn-ghost wmw-recommended"
        title={t('Vibarr Only, Usenet with the built-in downloader, Stream on Demand + Download, Requests and Web Player on. You can change all of it later in Settings → General.')}
        onclick={useRecommended}
        disabled={busy}
      >
        <Sparkles size={14} /> {t('Use recommended settings')}
      </button>
    {/if}

    {#if !isLastPhase}
      <button type="button" class="v-btn" onclick={goNextPhase}>
        {t('Next')} <ArrowRight size={15} />
      </button>
    {:else if impact && impact.active_count > 0}
      <button type="button" class="v-btn wmw-danger" onclick={() => save(true)} disabled={busy}>
        {busy ? t('Saving…') : t('Stop Active Operations & Switch Mode')}
      </button>
    {:else}
      <button type="button" class="v-btn" onclick={() => save(Boolean(impact))} disabled={busy}>
        {busy ? t('Saving…') : t(variant === 'setup' ? 'Continue' : 'Save Mode & Tools')} <ArrowRight size={15} />
      </button>
    {/if}
  </div>
</div>

<style>
  .wmw { display: flex; flex-direction: column; gap: 12px; min-width: 0; animation: vFadeRise 0.3s ease; }
  .wmw.in-modal { max-height: calc(100vh - 80px); overflow-y: auto; padding-right: 4px; }
  .wmw-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
  .wmw-head h2 { margin: 0; font-size: 1.38rem; font-weight: 800; letter-spacing: -0.02em; color: #f8fafc; }
  .wmw-lede { margin: 4px 0 0; color: #9ab0ce; font-size: 0.86rem; line-height: 1.45; }
  .wmw-close {
    display: grid; place-items: center; width: 32px; height: 32px; flex-shrink: 0; border-radius: 9px; cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.6); color: #cbd5e1;
  }
  .wmw-reassure {
    display: flex; align-items: center; gap: 7px; margin: 0;
    padding: 7px 11px; border-radius: 10px; font-size: 0.8rem; color: #a7f3d0;
    background: rgba(34, 197, 94, 0.08); border: 1px solid rgba(34, 197, 94, 0.22);
  }
  .wmw-steps {
    display: flex; align-items: center; flex-wrap: wrap; gap: 4px;
    padding: 7px 9px; border-radius: 11px; min-width: 0;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .wmw-step {
    display: inline-flex; align-items: center; gap: 5px; padding: 4px 7px; border-radius: 8px;
    border: 1px solid transparent; background: transparent; color: #94a3b8;
    font-size: 0.72rem; font-weight: 600; cursor: pointer; white-space: nowrap;
    transition: background 0.16s ease, color 0.16s ease, border-color 0.16s ease;
  }
  .wmw-step:hover { color: #e2e8f0; background: rgba(99, 102, 241, 0.08); }
  .wmw-step.active { color: #f8fafc; background: rgba(99, 102, 241, 0.16); border-color: rgba(99, 102, 241, 0.42); }
  .wmw-step.done { color: #a7f3d0; }
  .wmw-step-num {
    display: inline-grid; place-items: center; width: 17px; height: 17px; border-radius: 999px;
    font-size: 0.66rem; font-weight: 700; flex-shrink: 0;
    background: rgba(71, 85, 105, 0.45); color: #cbd5e1;
  }
  .wmw-step.active .wmw-step-num { background: #6366f1; color: #fff; }
  .wmw-step.done .wmw-step-num { background: #22c55e; color: #fff; }
  .wmw-step-sep {
    flex: 1 1 6px; min-width: 6px; max-width: 18px; height: 2px; border-radius: 2px;
    background: rgba(148, 163, 184, 0.18);
  }
  .wmw-step-sep.done { background: rgba(34, 197, 94, 0.55); }
  @media (max-width: 820px) {
    .wmw-step-sep { display: none; }
  }
  .wmw-err {
    background: rgba(235, 87, 87, 0.15); border: 1px solid rgba(235, 87, 87, 0.6); color: #ffb4b4;
    padding: 10px 14px; border-radius: 10px; font-size: 0.85rem;
  }
  .wmw-section { display: flex; flex-direction: column; gap: 10px; }
  .wmw-heading { margin: 0; font-size: 0.78rem; font-weight: 700; letter-spacing: 0.08em; text-transform: uppercase; color: #8da3c2; }
  .wmw-stack-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
  .wmw-scope-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  @media (max-width: 640px) { .wmw-scope-grid { grid-template-columns: 1fr; } }
  .wmw-tile { position: relative; cursor: pointer; padding: 12px 13px; gap: 5px; align-items: flex-start; text-align: left; }
  .wmw-tile.disabled-tile { opacity: 0.48; cursor: not-allowed; }
  .wmw-tile.featured { border-color: rgba(34, 197, 94, 0.35); }
  .wmw-tile strong { font-size: 0.89rem; color: #f8fafc; }
  .wmw-tile p { margin: 0; font-size: 0.76rem; color: #9cb2d0; line-height: 1.4; }
  .wmw-tile:focus-within { outline: 2px solid #6366f1; outline-offset: 2px; }
  .wmw-tile-top { display: flex; align-items: center; gap: 8px; width: 100%; flex-wrap: wrap; }
  .wmw-sr {
    position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden;
    clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
  }
  .wmw-ic {
    display: grid; place-items: center; width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.14); color: #a5b4fc;
  }
  .wmw-ic.sm { width: 30px; height: 30px; }
  .wmw-tick {
    margin-left: auto; display: grid; place-items: center; width: 22px; height: 22px; border-radius: 50%;
    background: linear-gradient(135deg, #22c55e 0%, #16a34a 100%); color: #fff;
  }
  .wmw-proto-list { display: flex; flex-direction: column; gap: 8px; }
  .wmw-tools-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
  @media (max-width: 640px) {
    .wmw-tools-grid { grid-template-columns: 1fr; }
  }
  .wmw-tool-card {
    display: flex; align-items: center; gap: 10px; padding: 10px 12px; border-radius: 11px; cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.14); background: rgba(15, 23, 42, 0.55);
    transition: border-color 0.16s ease, background 0.16s ease, opacity 0.16s ease;
    opacity: 0.78;
  }
  .wmw-tool-card.on {
    opacity: 1;
    border-color: rgba(99, 102, 241, 0.45);
    background: rgba(99, 102, 241, 0.1);
  }
  .wmw-tool-card:focus-within { outline: 2px solid #6366f1; outline-offset: 2px; }
  .wmw-adv {
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.42);
    padding: 8px 12px;
  }
  .wmw-adv summary {
    cursor: pointer;
    font-size: 0.76rem;
    font-weight: 600;
    color: #94a3b8;
    list-style: none;
  }
  .wmw-adv summary:hover { color: #e2e8f0; }
  .wmw-adv-body {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-top: 8px;
  }
  .wmw-row {
    display: flex; align-items: center; gap: 12px; padding: 10px 13px; border-radius: 11px; cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.14); background: rgba(15, 23, 42, 0.55);
    transition: border-color 0.16s ease, background 0.16s ease, opacity 0.16s ease;
    opacity: 0.74;
  }
  .wmw-row.on { opacity: 1; border-color: rgba(99, 102, 241, 0.4); background: rgba(99, 102, 241, 0.08); }
  .wmw-row:focus-within { outline: 2px solid #6366f1; outline-offset: 2px; }
  .wmw-row-text { flex: 1; min-width: 0; }
  .wmw-row-text strong { display: block; font-size: 0.86rem; color: #f8fafc; }
  .wmw-row-text span { display: block; font-size: 0.77rem; color: #94a3b8; margin-top: 2px; line-height: 1.4; }
  .wmw-radio { margin: 0; accent-color: #6366f1; flex-shrink: 0; }
  .wmw-switch {
    appearance: none; -webkit-appearance: none; flex-shrink: 0; position: relative; cursor: pointer;
    width: 40px; height: 22px; margin: 0; border-radius: 999px;
    background: rgba(71, 85, 105, 0.7); transition: background 0.18s ease;
  }
  .wmw-switch::after {
    content: ''; position: absolute; top: 3px; left: 3px; width: 16px; height: 16px; border-radius: 50%;
    background: #e2e8f0; transition: transform 0.18s ease;
  }
  .wmw-switch:checked { background: #6366f1; }
  .wmw-switch:checked::after { transform: translateX(18px); background: #fff; }
  .wmw-impact {
    display: flex; gap: 10px; align-items: flex-start; padding: 12px 14px; border-radius: 11px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.45); color: #fcd34d;
  }
  .wmw-impact strong { display: block; font-size: 0.88rem; color: #fde68a; }
  .wmw-impact span { display: block; font-size: 0.8rem; color: #fcd9a0; margin-top: 3px; line-height: 1.45; }
  .wmw-actions { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-top: 4px; flex-wrap: wrap; }
  .wmw-recommended { margin-left: auto; }
  @media (max-width: 560px) {
    .wmw-recommended { order: 3; width: 100%; margin-left: 0; justify-content: center; }
  }
  .wmw-danger { background: linear-gradient(135deg, #f59e0b 0%, #d97706 100%); color: #1f1300; }
  @media (max-width: 760px) {
    .wmw-stack-grid { grid-template-columns: 1fr; }
  }
</style>
