<script>
  import { clientKindLabel } from './settings/downloadClients.js';
  import { t, tf } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { onMount } from 'svelte';
  import { registerUnsaved } from '../lib/unsavedGuard.js';
  import {
    ArrowLeft, ShieldCheck, ShieldAlert, Save, Play, CheckCircle2,
    AlertTriangle, Trash2, Plus, X, Flame, Sprout, Bug, Search, RefreshCw,
    Newspaper, Magnet, Layers
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';

  let { initialTab = 'stalled', torrentsEnabled = true, usenetEnabled = true, onBack, onNotice } = $props();

  // Queue Guard adapts to the protocols this workspace actually runs.
  const protocolMode = $derived(torrentsEnabled && usenetEnabled ? 'both' : torrentsEnabled ? 'torrent' : 'usenet');
  const PROTOCOL_INFO = {
    usenet: {
      badge: 'Usenet Protection',
      lede: 'Watching your Usenet grabs for failed unpacks, encrypted archives, slow or stalled downloads and malware, then swapping in a clean release for you.',
      items: ['Failed Unpacks', 'Encrypted Archives', 'Slow & Stalled Grabs', 'Malware Shield', 'Auto-Swap'],
    },
    torrent: {
      badge: 'Torrent Protection',
      lede: 'Watching your torrents for zero-peer stalls, metadata hangs, slow crawlers and malware, and tidying up finished seeds for you.',
      items: ['Zero-Peer Stalls', 'Metadata Hangs', 'Slow Crawlers', 'Malware Shield', 'Seeding Cleanup'],
    },
    both: {
      badge: 'Usenet & Torrent Protection',
      lede: 'Full dual-protocol protection: failed unpacks, encrypted archives, zero-peer stalls, metadata hangs, malware and seeding cleanup.',
      items: ['Failed Unpacks', 'Encrypted Archives', 'Zero-Peer Stalls', 'Metadata Hangs', 'Malware Shield', 'Seeding Cleanup', 'Auto-Swap'],
    },
  };
  const protoInfo = $derived(PROTOCOL_INFO[protocolMode]);
  const ENABLE_DESC = {
    usenet: 'Monitors Vibarr Built-In Usenet for failed, stalled, or crawling grabs and automatically swaps them for a clean release.',
    torrent: 'Monitors Vibarr Built-In BitTorrent for zero-peer stalls, metadata hangs and crawling downloads and automatically swaps them out.',
    both: 'Monitors Vibarr Built-In Usenet and BitTorrent for dead, stalled, or crawling downloads and automatically swaps them out.',
  };
  const STALL_HINT = {
    usenet: 'How long a Usenet grab may sit without progress before it earns a strike.',
    torrent: 'Also catches zero-peer stalls and torrents stuck fetching metadata.',
    both: 'Applies to stalled Usenet grabs, zero-peer torrents and metadata hangs.',
  };
  const FAILED_DESC = {
    usenet: 'Removes Usenet jobs that failed to unpack, are encrypted or passworded, or have broken PAR2 repair, then blocklists them so a clean release is grabbed.',
    torrent: 'Removes torrent jobs your client marked as failed or errored, then blocklists them so a clean release is grabbed.',
    both: 'Removes failed jobs (failed unpacks, encrypted archives, broken PAR2, errored torrents) and blocklists them so a clean release is grabbed.',
  };

  let tab = $state('stalled');
  $effect(() => {
    if (initialTab) tab = (!torrentsEnabled && initialTab === 'seeding') ? 'stalled' : initialTab;
  });

  const strikeOptions = $derived([1, 2, 3, 4, 5, 6, 8, 10].map((n) => ({ value: n, label: n === 1 ? t('1 Strike') : tf('{n} Strikes', { n }) })));
  const stallOptions = [
    { value: 30, label: '30 minutes' },
    { value: 60, label: '1 hour' },
    { value: 120, label: '2 hours (Recommended)' },
    { value: 240, label: '4 hours' },
    { value: 480, label: '8 hours' },
  ];
  const speedFloorOptions = $derived([
    { value: 0, label: 'Disabled (stalled-state only)' },
    ...[50, 100, 250, 500].map((n) => ({ value: n, label: tf('{n} KB/s minimum', { n }) })),
    { value: 1024, label: '1 MB/s (1024 KB/s)' },
  ]);
  const sizeOptions = [
    { value: 0, label: 'No size limit' },
    { value: 15, label: '15 GB' },
    { value: 25, label: '25 GB (Protect 4K Remuxes)' },
    { value: 50, label: '50 GB' },
    { value: 100, label: '100 GB' },
  ];
  const seedRatioOptions = [
    { value: 0, label: 'Disabled (no ratio limit)' },
    { value: 1, label: '1.0 ratio' },
    { value: 1.5, label: '1.5 ratio' },
    { value: 2, label: '2.0 ratio (Recommended)' },
    { value: 3, label: '3.0 ratio' },
    { value: 5, label: '5.0 ratio' },
  ];
  const seedHoursOptions = [
    { value: 0, label: 'Disabled (no time limit)' },
    { value: 24, label: '24 hours (1 day)' },
    { value: 72, label: '72 hours (3 days)' },
    { value: 168, label: '168 hours (7 days — Recommended)' },
    { value: 336, label: '336 hours (14 days)' },
    { value: 720, label: '720 hours (30 days)' },
  ];

  let cfg = $state(null);
  let builtinExts = $state([]);
  let strikes = $state([]);
  let clients = $state([]);
  let clientCategories = $state([]);
  let saving = $state(false);
  let sweeping = $state(false);
  let loading = $state(true);
  let loadError = $state('');
  let lastSweep = $state(null);

  const SUGGESTED_EXTS = ['.iso', '.dmg', '.exe'];

  let newExt = $state('');
  let newCategory = $state('');
  let testFilename = $state('Movie.2026.2160p.exe');
  let testResult = $state(null);
  let testingMalware = $state(false);
  let testError = $state('');

  function strikeStatusLabel(status) {
    if (status === 'dry_run_hit') return t('Dry-Run Hit');
    if (status === 'remove_failed') return t('Remove Failed');
    if (status === 'swapped') return t('Swapped');
    return t('Watching');
  }

  let savedCfg = null;
  let saveQueue = Promise.resolve(true);

  async function loadAll() {
    loading = true;
    loadError = '';
    try {
      const [cRes, sRes, clRes, catRes] = await Promise.all([
        fetch('/api/v1/queue-guard/config'),
        fetch('/api/v1/queue-guard/strikes'),
        fetch('/api/v1/download-clients'),
        fetch('/api/v1/download-clients/categories'),
      ]);
      if (cRes.ok) {
        const data = await cRes.json();
        cfg = data.config ? { auto_search_replacement: false, ...data.config } : null;
        savedCfg = cfg ? JSON.parse(JSON.stringify(cfg)) : null;
        builtinExts = data.builtin_blocked_exts || [];
      } else {
        const d = await cRes.json().catch(() => ({}));
        loadError = d.detail || tf('Failed to load Queue Guard policy (HTTP {status}).', { status: cRes.status });
      }
      if (sRes.ok) strikes = await sRes.json();
      if (clRes.ok) clients = await clRes.json();
      if (catRes.ok) clientCategories = (await catRes.json()).categories || [];
    } catch (err) {
      loadError = err?.message || t('Network error loading Queue Guard settings.');
    } finally {
      loading = false;
    }
  }

  async function saveConfig(silent = false, fieldPatch = null) {
    if (!cfg) return false;
    const run = async () => {
      saving = true;
      try {
        const payload = fieldPatch && savedCfg ? { ...savedCfg, ...fieldPatch } : { ...cfg };
        const res = await fetch('/api/v1/queue-guard/config', {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        });
        if (res.ok) {
          const updated = await res.json();
          savedCfg = JSON.parse(JSON.stringify(updated));
          if (fieldPatch) {
            for (const k of Object.keys(fieldPatch)) {
              cfg[k] = updated[k];
            }
          } else {
            cfg = updated;
          }
          if (!silent) onNotice?.(t('Queue Guard policy saved.'));
          return true;
        } else {
          const d = await res.json().catch(() => ({}));
          onNotice?.(d.detail || t('Failed to save Queue Guard policy.'));
          return false;
        }
      } catch (err) {
        onNotice?.(err?.message || t('Network error saving Queue Guard policy.'));
        return false;
      } finally {
        saving = false;
      }
    };
    const next = saveQueue.then(run, run);
    saveQueue = next;
    return next;
  }

  async function runSweep() {
    if (!cfg.dry_run) {
      const ok = await confirmAction({
        title: t('Run Live Queue Guard Sweep?'),
        message: t('Run a LIVE Queue Guard sweep now? Stalled or failed items may be removed from your download client according to the current settings.'),
        confirmLabel: t('Run Sweep Now'),
        cancelLabel: t('Cancel'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    sweeping = true;
    try {
      // Auto-save any pending edits so the live sweep always uses the options shown on screen.
      if (!(await saveConfig(true))) return;
      const res = await fetch('/api/v1/queue-guard/sweep', { method: 'POST' });
      if (res.ok) {
        lastSweep = await res.json();
        strikes = lastSweep.strikes || [];
        onNotice?.(
          lastSweep.errors?.length
            ? tf('Queue Guard sweep finished with {n} client error(s): {error}', { n: lastSweep.errors.length, error: lastSweep.errors[0] })
            : tf('Queue Guard sweep: {checked} queued checked, {stalled} stalled, {swapped} swapped ({removed} removed), {failed} failed cleaned.', {
                checked: lastSweep.checked,
                stalled: lastSweep.stalled,
                swapped: lastSweep.swapped,
                removed: lastSweep.removed_from_client || 0,
                failed: lastSweep.failed_cleaned || 0,
              }) + (lastSweep.dry_run ? ` [${t('Dry-Run')}]` : '')
        );
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || tf('Queue Guard sweep failed (HTTP {status}).', { status: res.status }));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error running Queue Guard sweep.'));
    } finally {
      sweeping = false;
    }
  }

  async function dismissStrike(id) {
    try {
      const res = await fetch(`/api/v1/queue-guard/strikes/${id}`, { method: 'DELETE' });
      if (res.ok) {
        strikes = strikes.filter((s) => s.id !== id);
        onNotice?.(t('Strike dismissed.'));
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Failed to dismiss strike.'));
      }
    } catch (err) {
      onNotice?.(err?.message || t('Network error dismissing strike.'));
    }
  }

  async function addExtraExt(e) {
    e?.preventDefault?.();
    if (!cfg) return;
    let clean = newExt.trim().toLowerCase();
    if (!clean) return;
    if (!clean.startsWith('.')) clean = '.' + clean;
    const prev = cfg.extra_blocked_exts || [];
    if (!prev.includes(clean)) {
      const next = [...prev, clean];
      cfg.extra_blocked_exts = next;
      const ok = await saveConfig(true, { extra_blocked_exts: next });
      if (!ok) {
        cfg.extra_blocked_exts = prev;
        return;
      }
      onNotice?.(tf('Blocked extension {ext} saved.', { ext: clean }));
    }
    newExt = '';
  }

  async function removeExtraExt(ext) {
    if (!cfg) return;
    const prev = cfg.extra_blocked_exts || [];
    const next = prev.filter((x) => x !== ext);
    cfg.extra_blocked_exts = next;
    if (!(await saveConfig(true, { extra_blocked_exts: next }))) {
      cfg.extra_blocked_exts = prev;
    }
  }

  async function addProtectCat(e) {
    e?.preventDefault?.();
    if (!cfg) return;
    const clean = newCategory.trim();
    if (!clean) return;
    const prev = cfg.protect_categories || [];
    if (!prev.some((x) => x.toLowerCase() === clean.toLowerCase())) {
      const next = [...prev, clean];
      cfg.protect_categories = next;
      const ok = await saveConfig(true, { protect_categories: next });
      if (!ok) {
        cfg.protect_categories = prev;
        return;
      }
      onNotice?.(tf('Protected category “{name}” saved.', { name: clean }));
    }
    newCategory = '';
  }

  async function removeProtectCat(cat) {
    if (!cfg) return;
    const prev = cfg.protect_categories || [];
    const next = prev.filter((x) => x !== cat);
    cfg.protect_categories = next;
    if (!(await saveConfig(true, { protect_categories: next }))) {
      cfg.protect_categories = prev;
    }
  }

  async function runMalwareTest(e) {
    e?.preventDefault?.();
    if (!testFilename.trim() || testingMalware) return;
    testingMalware = true;
    testError = '';
    try {
      const res = await fetch('/api/v1/queue-guard/malware/check', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ filename: testFilename.trim() }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        testResult = data;
      } else {
        testResult = null;
        testError = data.detail || tf('Malware check failed (HTTP {status}).', { status: res.status });
      }
    } catch {
      testResult = null;
      testError = t('Network error checking filename.');
    } finally {
      testingMalware = false;
    }
  }

  function policyDirty() {
    if (!cfg || !savedCfg) return false;
    const keys = new Set([...Object.keys(cfg), ...Object.keys(savedCfg)]);
    for (const k of keys) {
      if (JSON.stringify(cfg[k]) !== JSON.stringify(savedCfg[k])) return true;
    }
    return false;
  }

  onMount(() => {
    loadAll();
    return registerUnsaved(policyDirty);
  });
</script>

<div class="qg-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path">
        <ShieldCheck size={14} class="c-ic" /> Queue Guard <span class="c-sep">›</span>
        <strong>{tab === 'malware' ? 'Malware Shield' : tab === 'seeding' ? 'Seeding Cleanup' : 'Stalled & Swap'}</strong>
      </span>
    </div>
    <div class="crumb-acts">
      <button type="button" class="v-btn-ghost sm-b" onclick={runSweep} disabled={sweeping || !cfg}>
        <Play size={14} /> {sweeping ? 'Sweeping…' : 'Run Sweep Now'}
      </button>
      <button type="button" class="v-btn sm-b" onclick={() => saveConfig(false)} disabled={saving || !cfg}>
        <Save size={14} /> {saving ? 'Saving…' : 'Save Policy'}
      </button>
    </div>
  </div>

  <!-- Active protocol focus -->
  <div class="qg-proto" class:torrent={protocolMode === 'torrent'} class:both={protocolMode === 'both'}>
    <div class="qg-proto-top">
      <span class="qg-proto-badge">
        {#if protocolMode === 'torrent'}<Magnet size={13} />{:else if protocolMode === 'both'}<Layers size={13} />{:else}<Newspaper size={13} />{/if}
        {t(protoInfo.badge)}
      </span>
      <span class="qg-proto-lede">{t(protoInfo.lede)}</span>
    </div>
    <div class="qg-proto-items">
      {#each protoInfo.items as item (item)}
        <span class="qg-proto-item"><CheckCircle2 size={12} /> {t(item)}</span>
      {/each}
    </div>
  </div>

  <!-- Live Monitored Download Clients Bar -->
  <div class="qg-clients-bar">
    <span class="qg-cl-lbl">{t('Monitored Clients')} ({clients.filter((c) => c.enabled).length}):</span>
    {#if clients.length === 0}
      <span class="sub">{protocolMode === 'usenet'
        ? t('No Usenet providers configured yet — add a provider in Downloads → Settings.')
        : protocolMode === 'torrent'
          ? t('Vibarr Built-In BitTorrent is monitored automatically once enabled in Downloads → Settings.')
          : t('Add a Usenet provider or enable Built-In BitTorrent in Downloads → Settings.')}</span>
    {:else}
      <div class="qg-cl-chips">
        {#each clients as c (c.id)}
          <span class="v-pill" class:emerald={c.enabled} class:slate={!c.enabled}>{c.name} · {t(clientKindLabel(c.kind))}</span>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Sub-navigation tabs -->
  <div class="qg-tabs" role="tablist" aria-label={t('Queue Guard sections')}>
    <button type="button" role="tab" aria-selected={tab === 'stalled'} class="qg-tab" class:active={tab === 'stalled'} onclick={() => (tab = 'stalled')}>
      <Flame size={14} /> Stalled &amp; Swap
    </button>
    <button type="button" role="tab" aria-selected={tab === 'malware'} class="qg-tab" class:active={tab === 'malware'} onclick={() => (tab = 'malware')}>
      <Bug size={14} /> Malware Shield
    </button>
    {#if torrentsEnabled}
      <button type="button" role="tab" aria-selected={tab === 'seeding'} class="qg-tab" class:active={tab === 'seeding'} onclick={() => (tab = 'seeding')}>
        <Sprout size={14} /> Protected Tags
      </button>
    {/if}
  </div>

  {#if loadError && !cfg}
    <div class="qg-err" role="alert">
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost sm-b" onclick={loadAll}><RefreshCw size={13} /> Retry</button>
    </div>
  {:else if loading && !cfg}
    <div class="v-card"><p class="sub">Loading Queue Guard settings…</p></div>
  {:else if cfg}
    {#if cfg.dry_run}
      <div class="dry-banner">
        <AlertTriangle size={16} />
        <span><strong>Dry-Run Safety Mode is ON</strong> — Queue Guard logs strikes and previews removals without touching your download clients or blocklist until you switch Dry-Run off.</span>
      </div>
    {/if}

    {#if lastSweep}
      <div class="sweep-banner" class:has-errors={lastSweep.errors?.length > 0} role={lastSweep.errors?.length > 0 ? 'alert' : 'status'}>
        {#if lastSweep.errors?.length > 0}
          <AlertTriangle size={15} />
        {:else}
          <CheckCircle2 size={15} />
        {/if}
        <div class="sweep-summary-col">
          <span>
            {t(lastSweep.dry_run ? 'Last sweep (Dry-Run)' : 'Last sweep')}:
            <strong>{lastSweep.checked}</strong> active checked ·
            <strong>{lastSweep.stalled}</strong> stalled ·
            <strong>{lastSweep.swapped}</strong> swapped ·
            <strong>{lastSweep.removed_from_client || 0}</strong> removed ·
            <strong>{lastSweep.failed_cleaned || 0}</strong> failed cleaned
          </span>
          {#if lastSweep.errors?.length > 0}
            <span class="sweep-err-list">{t('Client errors')}: {lastSweep.errors.join(' · ')}</span>
          {/if}
        </div>
      </div>
    {/if}

    {#if tab === 'stalled'}
      <section class="v-card">
        <div class="sec-bar">
          <span class="sec-ic"><ShieldAlert size={16} /></span>
          <span class="sec-cap">STALLED &amp; SLOW DOWNLOAD GUARD</span>
          <span class="v-pill" class:emerald={cfg.enabled} class:amber={!cfg.enabled} style="margin-left: auto;">
            {cfg.enabled ? (cfg.dry_run ? 'Enabled (Dry-Run)' : 'Active Live') : 'Paused'}
          </span>
        </div>

        <div class="toggle-stack">
          <div class="toggle-row">
            <div>
              <strong>Enable Automated Queue Guard</strong>
              <p class="sub">{t(ENABLE_DESC[protocolMode])}</p>
            </div>
            <label class="v-switch"><input id="qg-enabled" aria-label={t('Enable Automated Queue Guard')} name="qg_enabled" type="checkbox" bind:checked={cfg.enabled} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>Dry-Run Safety Mode (Recommended First)</strong>
              <p class="sub">Logs strikes and previews what would be swapped without deleting anything from clients or blocklisting releases.</p>
            </div>
            <label class="v-switch"><input id="qg-dry-run" aria-label={t('Dry-Run Safety Mode (Recommended First)')} name="qg_dry_run" type="checkbox" bind:checked={cfg.dry_run} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>Auto-Remove Exhausted Downloads</strong>
              <p class="sub">Once a release hits max strikes (in live mode), automatically removes it from Vibarr’s active download queue.</p>
            </div>
            <label class="v-switch"><input id="qg-remove-client" aria-label={t('Auto-Remove Exhausted Downloads from Client')} name="qg_remove_client" type="checkbox" bind:checked={cfg.remove_from_client} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>Delete Partial Files on Stalled Removal</strong>
              <p class="sub">Reclaims staging disk space by deleting incomplete files when removing a stalled download.</p>
            </div>
            <label class="v-switch"><input id="qg-del-files" aria-label={t('Delete Partial Files on Stalled Removal')} name="qg_del_files" type="checkbox" bind:checked={cfg.delete_files_on_remove} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>Auto-Blocklist Swapped Releases (Deduplicated)</strong>
              <p class="sub">Prevents Vibarr from grabbing the exact same broken release again while keeping your blocklist free of duplicates.</p>
            </div>
            <label class="v-switch"><input id="qg-blocklist" aria-label={t('Auto-Blocklist Swapped Releases (Deduplicated)')} name="qg_blocklist" type="checkbox" bind:checked={cfg.blocklist_on_remove} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>{t('Auto-Search Replacement After Swap')}</strong>
              <p class="sub">{t('Automatically search & grab a replacement release after swapping out a stalled or blocked download')}</p>
            </div>
            <label class="v-switch"><input id="qg-auto-search-replacement" aria-label={t('Automatically search & grab a replacement release after swapping out a stalled or blocked download')} name="qg_auto_search_replacement" type="checkbox" bind:checked={cfg.auto_search_replacement} /><span class="v-switch-track"></span></label>
          </div>
          <div class="divider"></div>
          <div class="toggle-row">
            <div>
              <strong>{protocolMode === 'torrent' ? t('Clean Up Failed & Errored Torrents') : t('Clean Up Failed Unpacks & Encrypted Archives')}</strong>
              <p class="sub">{t(FAILED_DESC[protocolMode])}</p>
            </div>
            <label class="v-switch"><input id="qg-failed-imports" aria-label={protocolMode === 'torrent' ? t('Clean Up Failed & Errored Torrents') : t('Clean Up Failed Unpacks & Encrypted Archives')} name="qg_failed_imports" type="checkbox" bind:checked={cfg.remove_failed_imports} /><span class="v-switch-track"></span></label>
          </div>
          {#if usenetEnabled}
            <div class="divider"></div>
            <div class="toggle-row">
              <div>
                <strong>Ignore Queued Usenet Items (0%)</strong>
                <p class="sub">Protects stacked Usenet entries waiting their turn in the queue so they never receive false strikes.</p>
              </div>
              <label class="v-switch"><input id="qg-ignore-usenet" aria-label={t('Ignore Queued Usenet Items (0%)')} name="qg_ignore_usenet" type="checkbox" bind:checked={cfg.ignore_usenet_queued} /><span class="v-switch-track"></span></label>
            </div>
          {/if}
        </div>

        <div class="divider"></div>
        <div class="form-grid-2">
          <div class="v-field">
            <label class="v-field-label" for="qg-max-strikes">Max Strikes Before Swap</label>
            <NumericSelect id="qg-max-strikes" name="qg_max_strikes" bind:value={cfg.max_strikes} options={strikeOptions} min={1} max={50} unit="strikes" />
          </div>
          <div class="v-field">
            <label class="v-field-label" for="qg-max-stall">Max Stalled Time</label>
            <NumericSelect id="qg-max-stall" name="qg_max_stall" bind:value={cfg.max_download_min} options={stallOptions} min={5} max={1440} unit="min" />
            <span class="qg-hint">{t(STALL_HINT[protocolMode])}</span>
          </div>
          <div class="v-field">
            <label class="v-field-label" for="qg-min-speed">Minimum Speed Floor (Slow Crawler Guard)</label>
            <NumericSelect id="qg-min-speed" name="qg_min_speed" bind:value={cfg.min_speed_kbps} options={speedFloorOptions} min={0} max={50000} unit="KB/s" />
          </div>
          <div class="v-field">
            <label class="v-field-label" for="qg-ignore-gb">Ignore Files Larger Than</label>
            <NumericSelect id="qg-ignore-gb" name="qg_ignore_gb" bind:value={cfg.ignore_above_gb} options={sizeOptions} min={0} max={500} unit="GB" />
          </div>
        </div>
      </section>

      <section class="v-card">
        <div class="sec-bar">
          <span class="sec-ic amber"><AlertTriangle size={16} /></span>
          <span class="sec-cap">ACTIVE STRIKE TRACKER</span>
          <span class="v-pill tnum" style="margin-left: auto;">{tf('{n} Tracked', { n: strikes.length })}</span>
        </div>
        {#if strikes.length === 0}
          <div class="ok-strip">
            <CheckCircle2 size={17} />
            <span>No stalled downloads on watch. Completed (100%) items waiting for import are always protected, and strikes auto-clear if a download recovers.</span>
          </div>
        {:else}
          <div class="st-list">
            {#each strikes as st (st.id)}
              <div class="st-row">
                <div>
                  <strong>{st.release_title}</strong>
                  <span class="sub">{st.last_reason}</span>
                </div>
                <div class="st-r">
                  <span class="v-pill amber tnum">{st.strikes} / {cfg.max_strikes}</span>
                  <span class="v-pill" class:coral={st.status === 'swapped' || st.status === 'remove_failed'} class:gold={st.status === 'dry_run_hit'}>{strikeStatusLabel(st.status)}</span>
                  <button type="button" class="v-btn-ghost xs-ic" title="Dismiss strike" aria-label={tf('Dismiss strike for {name}', { name: st.release_title })} onclick={() => dismissStrike(st.id)}>
                    <Trash2 size={13} />
                  </button>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </section>

    {:else if tab === 'malware'}
      <section class="v-card">
        <div class="sec-bar">
          <span class="sec-ic"><Bug size={16} /></span>
          <span class="sec-cap">MALWARE &amp; EXECUTABLE PAYLOAD SHIELD</span>
          <span class="v-pill emerald" style="margin-left: auto;">Always Active on Import</span>
        </div>

        <div class="toggle-row">
          <div>
            <strong>Enforce Custom Blocked Extensions</strong>
            <p class="sub">Blocks custom dangerous file extensions in addition to Vibarr's immutable executable shield during grab and import.</p>
          </div>
          <label class="v-switch"><input id="qg-malware-on" aria-label={t('Enforce Custom Blocked Extensions')} name="qg_malware_on" type="checkbox" bind:checked={cfg.malware_guard_enabled} /><span class="v-switch-track"></span></label>
        </div>

        <div class="divider"></div>
        <div class="chip-sec">
          <span class="v-field-label">Built-In Immutable Blocked Extensions</span>
          <div class="chip-grid">
            {#each builtinExts as ext}
              <span class="ext-chip locked mono">{ext}</span>
            {/each}
          </div>
        </div>

        <div class="chip-sec" style="margin-top: 16px;">
          <span class="v-field-label">Custom Extra Blocked Extensions</span>
          <form class="inline-add" onsubmit={addExtraExt}>
            <input id="qg-extra-ext" name="qg_extra_ext" class="v-input" type="text" aria-label={t('File extension to block')} placeholder="e.g. .iso, .dmg" bind:value={newExt} />
            <button type="submit" class="v-btn-ghost"><Plus size={14} /> Add Extension</button>
          </form>
          <div class="sug-row">
            <span class="sug-lbl">Quick Add:</span>
            {#each SUGGESTED_EXTS.filter((x) => !builtinExts.includes(x) && !(cfg.extra_blocked_exts || []).includes(x)) as sug}
              <button type="button" class="sug-chip mono" onclick={() => { newExt = sug; addExtraExt(); }}>+ {sug}</button>
            {/each}
          </div>
          {#if cfg.extra_blocked_exts?.length > 0}
            <div class="chip-grid" style="margin-top: 10px;">
              {#each cfg.extra_blocked_exts as ext}
                <span class="ext-chip custom mono">
                  {ext}
                  <button type="button" class="chip-x" aria-label={tf('Remove {name}', { name: ext })} onclick={() => removeExtraExt(ext)}><X size={11} /></button>
                </span>
              {/each}
            </div>
          {:else}
            <p class="sub" style="margin-top: 8px;">No extra custom extensions configured. Added extensions are saved automatically.</p>
          {/if}
        </div>

        <div class="divider"></div>
        <form class="test-box" onsubmit={runMalwareTest}>
          <label class="v-field" style="flex: 1;">
            <span class="v-field-label">Test Filename Against Malware Shield</span>
            <input id="qg-test-filename" name="qg_test_filename" class="v-input mono" type="text" bind:value={testFilename} placeholder="Release.2026.2160p.exe" />
          </label>
          <button type="submit" class="v-btn-ghost" style="align-self: flex-end;" disabled={testingMalware || !testFilename.trim()}><Search size={14} /> {testingMalware ? 'Checking…' : 'Check File'}</button>
        </form>
        {#if testError}
          <div class="test-res blocked" role="alert">
            <ShieldAlert size={15} />
            <span>{testError}</span>
          </div>
        {:else if testResult}
          <div class="test-res" class:blocked={testResult.blocked}>
            {#if testResult.blocked}<ShieldAlert size={15} />{:else}<CheckCircle2 size={15} />{/if}
            <span>
              <strong>{testResult.filename}</strong> — {testResult.blocked ? tf('BLOCKED ({reason})', { reason: t(testResult.reason) }) : t('ALLOWED (safe media extension)')}
            </span>
          </div>
        {/if}
      </section>

    {:else if tab === 'seeding'}
      <section class="v-card">
        <div class="sec-bar">
          <span class="sec-ic"><Sprout size={16} /></span>
          <span class="sec-cap">PROTECTED CATEGORIES &amp; TRACKER TAGS</span>
        </div>
        <p class="sub" style="margin-bottom: 12px;">
          {t('Categories and tags listed here are never auto-removed by Queue Guard. Built-In BitTorrent seed ratio and duration limits are configured in Downloads → Settings.')}
        </p>
        <div class="chip-sec">
          <span class="v-field-label">Protected Categories / Tracker Tags (Never Auto-Removed)</span>
          <form class="inline-add" onsubmit={addProtectCat}>
            <input id="qg-protect-cat" name="qg_protect_cat" class="v-input" type="text" aria-label={t('Category to protect')} placeholder="e.g. private, permaseed, keep" bind:value={newCategory} />
            <button type="submit" class="v-btn-ghost"><Plus size={14} /> Protect Tag</button>
          </form>
          {#if clientCategories.length > 0}
            <div class="sug-row">
              <span class="sug-lbl">Detected Client Categories:</span>
              {#each clientCategories.filter((c) => !(cfg.protect_categories || []).some((x) => x.toLowerCase() === c.toLowerCase())) as cat}
                <button type="button" class="sug-chip" onclick={() => { newCategory = cat; addProtectCat(); }}>+ {cat}</button>
              {/each}
            </div>
          {/if}
          {#if cfg.protect_categories?.length > 0}
            <div class="chip-grid" style="margin-top: 10px;">
              {#each cfg.protect_categories as cat}
                <span class="ext-chip safe">
                  {cat}
                  <button type="button" class="chip-x" aria-label={tf('Remove {name}', { name: cat })} onclick={() => removeProtectCat(cat)}><X size={11} /></button>
                </span>
              {/each}
            </div>
          {/if}
        </div>
      </section>
    {/if}
  {/if}
</div>

<style>
  .qg-wrap { width: 100%; display: flex; flex-direction: column; gap: 16px; }
  .crumb-acts { display: flex; align-items: center; gap: 10px; }
  .xs-ic { height: 28px; width: 28px; padding: 0; justify-content: center; }

  .qg-tabs { display: flex; gap: 8px; flex-wrap: wrap; }
  .qg-proto {
    display: flex; flex-direction: column; gap: 9px; padding: 12px 14px; border-radius: 12px;
    background: linear-gradient(135deg, rgba(56, 189, 248, 0.08), rgba(15, 23, 42, 0.55));
    border: 1px solid rgba(56, 189, 248, 0.22);
  }
  .qg-proto.torrent {
    background: linear-gradient(135deg, rgba(168, 85, 247, 0.09), rgba(15, 23, 42, 0.55));
    border-color: rgba(168, 85, 247, 0.24);
  }
  .qg-proto.both {
    background: linear-gradient(135deg, rgba(34, 197, 94, 0.08), rgba(15, 23, 42, 0.55));
    border-color: rgba(34, 197, 94, 0.24);
  }
  .qg-proto-top { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .qg-proto-badge {
    display: inline-flex; align-items: center; gap: 6px; height: 24px; padding: 0 10px; border-radius: 999px;
    font-size: 0.72rem; font-weight: 700; letter-spacing: 0.02em; white-space: nowrap;
    background: rgba(56, 189, 248, 0.14); color: #7dd3fc; border: 1px solid rgba(56, 189, 248, 0.32);
  }
  .qg-proto.torrent .qg-proto-badge { background: rgba(168, 85, 247, 0.14); color: #d8b4fe; border-color: rgba(168, 85, 247, 0.34); }
  .qg-proto.both .qg-proto-badge { background: rgba(34, 197, 94, 0.14); color: #86efac; border-color: rgba(34, 197, 94, 0.34); }
  .qg-proto-lede { flex: 1 1 280px; font-size: 0.8rem; color: #b6c6dc; line-height: 1.45; }
  .qg-proto-items { display: flex; gap: 6px; flex-wrap: wrap; }
  .qg-proto-item {
    display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px;
    font-size: 0.72rem; font-weight: 600; color: #cbd5e1;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .qg-proto-item :global(svg) { color: #4ade80; }
  .qg-hint { display: block; margin-top: 5px; font-size: 0.74rem; color: var(--muted); line-height: 1.4; }
  .qg-clients-bar {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 9px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(99, 102, 241, 0.14);
  }
  .qg-cl-lbl { font-size: 0.76rem; font-weight: 700; color: #a5b4fc; text-transform: uppercase; letter-spacing: 0.05em; }
  .qg-cl-chips { display: flex; gap: 6px; flex-wrap: wrap; }
  .sug-row { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-top: 8px; }
  .sug-lbl { font-size: 0.72rem; color: var(--muted); font-weight: 600; }
  .sug-chip {
    height: 24px; padding: 0 8px; border-radius: 6px; font-size: 0.72rem; font-weight: 600;
    border: 1px solid rgba(99, 102, 241, 0.28); background: rgba(99, 102, 241, 0.12); color: #c7d2fe;
    cursor: pointer; transition: all 0.14s ease;
  }
  .sug-chip:hover { background: rgba(99, 102, 241, 0.25); color: #fff; }
  .qg-tab {
    display: inline-flex; align-items: center; gap: 7px; height: 34px; padding: 0 14px;
    border-radius: 9px; border: 1px solid rgba(99, 102, 241, 0.16);
    background: rgba(17, 24, 39, 0.6); color: var(--muted); font-size: 0.82rem; font-weight: 600; cursor: pointer;
    transition: all 0.15s ease;
  }
  .qg-tab:hover { border-color: rgba(99, 102, 241, 0.45); color: #e2e8f0; }
  .qg-tab.active {
    background: linear-gradient(135deg, #6366f1, #818cf8); border-color: transparent; color: #fff;
    box-shadow: 0 4px 14px rgba(99, 102, 241, 0.35);
  }

  .qg-err {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.84rem;
  }
  .dry-banner {
    display: flex; align-items: center; gap: 10px; padding: 11px 14px; border-radius: 10px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a; font-size: 0.83rem;
  }
  .sweep-banner {
    display: flex; align-items: flex-start; gap: 10px; padding: 10px 14px; border-radius: 10px;
    background: rgba(34, 197, 94, 0.1); border: 1px solid rgba(34, 197, 94, 0.3);
    color: #86efac; font-size: 0.82rem;
  }
  .sweep-banner.has-errors {
    background: rgba(244, 63, 94, 0.12); border-color: rgba(244, 63, 94, 0.4); color: #fda4af;
  }
  .sweep-summary-col { display: flex; flex-direction: column; gap: 4px; }
  .sweep-err-list { font-size: 0.78rem; color: #fecdd3; font-weight: 600; }

  .sec-bar { display: flex; align-items: center; gap: 10px; padding-bottom: 14px; margin-bottom: 14px; border-bottom: 1px solid var(--stroke); }
  .sec-ic { width: 32px; height: 32px; border-radius: 8px; display: grid; place-items: center; background: rgba(99, 102, 241, 0.14); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.3); }
  .sec-ic.amber { background: rgba(245, 158, 11, 0.14); color: #fbbf24; border-color: rgba(245, 158, 11, 0.32); }
  .sec-cap { font-size: 0.74rem; font-weight: 700; letter-spacing: 0.12em; color: #cbd5e1; }

  .toggle-stack { display: flex; flex-direction: column; }
  .toggle-row { display: flex; justify-content: space-between; align-items: center; gap: 16px; padding: 4px 0; }
  .toggle-row :global(.v-switch) { flex-shrink: 0; }
  .toggle-row strong { display: block; font-size: 0.88rem; color: #f8fafc; }
  .sub { margin: 3px 0 0; font-size: 0.78rem; color: var(--muted); }
  .divider { height: 1px; background: var(--stroke); margin: 12px 0; }

  .form-grid-2 { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 14px; align-items: start; }

  .ok-strip {
    display: flex; align-items: center; gap: 10px; padding: 12px 14px; border-radius: 10px;
    background: rgba(34, 197, 94, 0.08); border: 1px solid rgba(34, 197, 94, 0.25); color: #86efac; font-size: 0.83rem;
  }
  .st-list { display: flex; flex-direction: column; gap: 8px; }
  .st-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 10px 12px;
    border-radius: 10px; background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke);
  }
  .st-row > div:first-child { min-width: 0; overflow-wrap: anywhere; }
  .st-row strong { display: block; font-size: 0.85rem; color: #f8fafc; }
  .st-r { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }

  .chip-sec { display: flex; flex-direction: column; gap: 6px; }
  .chip-grid { display: flex; flex-wrap: wrap; gap: 7px; }
  .ext-chip {
    display: inline-flex; align-items: center; gap: 6px; padding: 4px 9px; border-radius: 999px;
    font-size: 0.75rem; font-weight: 600;
  }
  .ext-chip.locked { background: rgba(239, 68, 68, 0.12); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.28); }
  .ext-chip.custom { background: rgba(99, 102, 241, 0.16); color: #c7d2fe; border: 1px solid rgba(99, 102, 241, 0.35); }
  .ext-chip.safe { background: rgba(34, 197, 94, 0.14); color: #86efac; border: 1px solid rgba(34, 197, 94, 0.32); }
  .chip-x { display: inline-grid; place-items: center; width: 24px; height: 24px; border-radius: 50%; border: none; background: rgba(15,23,42,0.5); color: inherit; cursor: pointer; padding: 0; }
  .inline-add { display: flex; gap: 8px; max-width: 480px; flex-wrap: wrap; }
  .inline-add input { flex: 1 1 200px; min-width: 0; }
  .test-box { display: flex; gap: 10px; align-items: flex-end; flex-wrap: wrap; }
  .test-res {
    margin-top: 10px; display: flex; align-items: center; gap: 8px; padding: 10px 12px; border-radius: 9px;
    font-size: 0.82rem; background: rgba(34, 197, 94, 0.1); border: 1px solid rgba(34, 197, 94, 0.3); color: #86efac;
  }
  .test-res.blocked { background: rgba(239, 68, 68, 0.12); border-color: rgba(239, 68, 68, 0.35); color: #fca5a5; }
  @media (max-width: 480px) {
    .crumb-acts { width: 100%; }
    .crumb-acts > button { flex: 1; justify-content: center; }
    .st-row { flex-direction: column; align-items: flex-start; }
  }
</style>
