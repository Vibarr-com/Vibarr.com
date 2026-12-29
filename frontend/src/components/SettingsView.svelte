<script>
  import { t } from '../lib/i18n.svelte.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { onMount, tick, untrack } from 'svelte';
  import { SlidersHorizontal, ArrowLeft } from '@lucide/svelte';
  import SaveBar from './appshell/SaveBar.svelte';
  import GeneralSettings from './settings/GeneralSettings.svelte';
  import IndexersSettings from './settings/IndexersSettings.svelte';
  import McpSettings from './settings/McpSettings.svelte';
  import ConnectedAppsCard from './settings/ConnectedAppsCard.svelte';
  import MigrationSettings from './settings/MigrationSettings.svelte';
  import SecuritySettings from './settings/SecuritySettings.svelte';
  import { protocolLabelFor, downloaderLabelFor, stackLabelFor } from './settings/workspaceSummary.js';

  let {
    indexers = [], profiles = [], ledger = [], isOwner = true, compactMobile = false, onShowDesktopAdmin = null, initialTab = 'general',
    onRefresh, onNotice, onBack, onSettingsChanged,
  } = $props();

  const protocolLabel = $derived(protocolLabelFor(saved));
  const downloaderLabel = $derived(downloaderLabelFor(saved));

  let tab = $state('general');
  let shownRoute = router.route;
  // A page change has already asked about unsaved edits, so General drops them. The split pane changes
  // tabs without asking, so there they stay.
  $effect(() => {
    const next = initialTab;
    const asked = router.route !== shownRoute;
    shownRoute = router.route;
    if (!next) return;
    untrack(() => {
      if (asked && tab === 'general' && next !== 'general') discardGeneral();
      tab = next;
    });
  });

  const tabMeta = {
    general: 'General',
    indexers: 'Indexers',
    mcp: 'AI / MCP & Keys',
    migration: '3rd-Party Apps',
    security: '2FA & Privacy',
  };
  const tabSection = $derived(
    ['indexers', 'migration'].includes(tab) ? 'Sources & Folders' : tab === 'general' ? 'Settings' : 'Security & Keys'
  );

  // General Settings + Dirty-state tracking
  let saved = $state(null);
  let draft = $state(null);
  let loadingSettings = $state(true);
  let loadError = $state('');
  let tmdbInput = $state('');
  let saving = $state(false);
  let totpEnabled = $state(false);
  /** @type {Record<string, string>} */
  let fieldErrors = $state({});

  function modeWizardSaved(updated) {
    if (updated) {
      const dirtyKeys = new Set(Object.keys(changedGeneralPayload()));
      const prevDraft = draft || {};
      saved = { ...(saved || {}), ...updated };
      const nextDraft = { ...prevDraft, ...updated };
      // Preserve any unsaved General Settings edits (except media_scope which the wizard explicitly owns).
      for (const k of dirtyKeys) {
        if (k !== 'media_scope' && k in prevDraft) {
          nextDraft[k] = prevDraft[k];
        }
      }
      draft = nextDraft;
      onSettingsChanged?.(updated);
    }
    onNotice?.(t('Workspace mode & tools saved.'));
    onRefresh?.();
  }

  const BOOL_GENERAL_KEYS = new Set([
    'air_date_guard',
    'show_smart_hunt_home',
    'check_for_updates',
    'theme_music_online',
  ]);
  const NUM_GENERAL_KEYS = new Set(['disk_floor_gb']);
  const EDITABLE_GENERAL_KEYS = [
    'instance_name',
    'hosting_mode',
    'media_scope',
    'server_announcement',
    'support_link_url',
    'support_link_label',
    'auth_mode',
    'timezone',
    'disk_floor_gb',
    'air_date_guard',
    'show_smart_hunt_home',
    'check_for_updates',
    'theme_music_online',
    'ytdlp_path',
  ];

  function changedGeneralPayload() {
    if (!saved || !draft) return {};
    const payload = {};
    for (const k of EDITABLE_GENERAL_KEYS) {
      if (!(k in draft)) continue;
      if (BOOL_GENERAL_KEYS.has(k)) {
        if (Boolean(saved[k]) !== Boolean(draft[k])) payload[k] = Boolean(draft[k]);
      } else if (NUM_GENERAL_KEYS.has(k)) {
        if (Number(saved[k]) !== Number(draft[k])) payload[k] = Number(draft[k]);
      } else if (saved[k] !== draft[k]) {
        payload[k] = draft[k];
      }
    }
    if ((payload.auth_mode === 'local_bypass' || payload.auth_mode === 'no_auth') && draft.auth_mode_confirm === 'UNDERSTAND') {
      payload.auth_mode_confirm = 'UNDERSTAND';
    }
    if (tmdbInput.trim()) payload.tmdb_api_key = tmdbInput.trim();
    return payload;
  }

  const isDirty = $derived(Object.keys(changedGeneralPayload()).length > 0);

  async function loadSettings() {
    loadingSettings = true;
    loadError = '';
    try {
      const [sRes, meRes] = await Promise.all([fetch('/api/v1/settings'), fetch('/api/v1/auth/me')]);
      if (sRes.ok) {
        const data = await sRes.json();
        saved = { ...data };
        draft = { ...data };
        tmdbInput = '';
      } else {
        const err = await sRes.json().catch(() => ({}));
        const msg = err.detail || t('Could not load general settings.');
        loadError = msg;
        onNotice?.(msg);
      }
      if (meRes.ok) {
        const me = await meRes.json();
        totpEnabled = Boolean(me?.totp_enabled ?? me?.user?.totp_enabled);
      }
    } catch {
      const msg = t('Network error loading general settings.');
      loadError = msg;
      onNotice?.(msg);
    } finally {
      loadingSettings = false;
    }
  }

  async function saveGeneral() {
    const payload = changedGeneralPayload();
    if (Object.keys(payload).length === 0) return;
    saving = true;
    fieldErrors = {};
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (res.ok) {
        const updated = await res.json();
        saved = { ...updated };
        draft = { ...updated };
        tmdbInput = '';
        onSettingsChanged?.(updated);
        onNotice?.(t('Settings saved.'));
      } else {
        const err = await res.json().catch(() => ({}));
        const field = err.field === 'tmdb_api_key' ? 'tmdb_api_key' : err.field;
        if (field) {
          fieldErrors = { [field]: err.detail || t('Check this value.') };
          await tick();
          const bad = document.querySelector('.s-canvas [aria-invalid="true"]');
          bad?.scrollIntoView?.({ block: 'center' });
          bad?.focus?.({ preventScroll: true });
        }
        onNotice?.(field ? t('Some settings were not saved. Check the highlighted field.') : (err.detail || t('Failed to save settings.')));
      }
    } catch {
      onNotice?.(t('Network error saving settings.'));
    } finally {
      saving = false;
    }
  }

  function discardGeneral() {
    if (saved) draft = { ...saved };
    tmdbInput = '';
    fieldErrors = {};
  }

  onMount(() => {
    loadSettings();
  });
</script>

<!-- Sticky Breadcrumb Header Bar + Spacious Single-Column Settings -->
<div class="settings-single">
  {#if isOwner}
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><SlidersHorizontal size={14} class="c-ic" /> {t(tabSection)} <span class="c-sep">›</span> <strong>{t(tabMeta[tab] || 'General')}</strong></span>
    </div>
  </div>
  {/if}

  <div class="s-canvas">
    {#if tab === 'general'}
      {#if draft}
        <GeneralSettings bind:draft bind:tmdbInput {saved} {fieldErrors} {protocolLabel} {downloaderLabel} {onNotice} onWizardSaved={modeWizardSaved} />
      {:else if loadError}
        <div class="v-card s-load-state" role="alert">
          <p class="s-load-err">{loadError}</p>
          <button type="button" class="v-btn" onclick={loadSettings}>{t('Retry')}</button>
        </div>
      {:else if loadingSettings}
        <div class="v-card s-load-state" role="status" aria-busy="true">
          <p class="s-load-msg">{t('Loading settings…')}</p>
        </div>
      {/if}
    {:else if tab === 'indexers'}
      <IndexersSettings {indexers} {profiles} {isOwner} {onRefresh} {onNotice} />
    {:else if tab === 'mcp'}
      <McpSettings {isOwner} {onNotice} />
    {:else if tab === 'migration'}
      <ConnectedAppsCard companion={Boolean(saved) && stackLabelFor(saved) !== 'Vibarr Only'} {onRefresh} {onNotice} />
      <MigrationSettings {onRefresh} {onNotice} />
    {:else if tab === 'security'}
      <SecuritySettings {isOwner} {compactMobile} {onShowDesktopAdmin} {ledger} bind:totpEnabled {onNotice} />
    {/if}
  </div>
</div>

<SaveBar dirty={isDirty} {saving} onSave={saveGeneral} onDiscard={discardGeneral} />

<style>
  .settings-single {
    width: 100%;
  }
  .crumb-bar {
    position: sticky;
    top: calc(var(--topbar-h, 40px) + 8px);
    z-index: 12;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    min-height: 52px;
    padding: 8px 14px;
    margin-bottom: 20px;
    border-radius: 12px;
    background: #0f172a;
    border: 1px solid rgba(99, 102, 241, 0.24);
    box-shadow: 0 10px 24px rgba(2, 6, 23, 0.65);
  }
  .settings-single :global(.v-card),
  .settings-single :global(input),
  .settings-single :global(select),
  .settings-single :global(textarea) {
    scroll-margin-top: 118px;
  }
  .s-canvas { min-width: 0; width: 100%; }
  .s-load-state {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 12px;
    padding: 36px 20px;
    text-align: center;
  }
  .s-load-msg { margin: 0; color: var(--muted); font-size: 0.9rem; }
  .s-load-err { margin: 0; color: #fda4af; font-size: 0.9rem; }
</style>
