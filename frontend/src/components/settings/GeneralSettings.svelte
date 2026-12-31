<script>
  import { t } from '../../lib/i18n.svelte.js';
  import AuthModeRiskModal from '../AuthModeRiskModal.svelte';
  import { portal } from '../../lib/portal.js';
  import { Globe, Sparkles, LocateFixed, FolderOpen, ShieldCheck, AlertTriangle, ChevronRight, LayoutGrid } from '@lucide/svelte';
  import { router } from '../../lib/stores/router.svelte.js';
  import { normalizeWorkspaceSettings } from '../../lib/stores/workspace.svelte.js';
  import { appSettingsLinks } from '../../lib/appMenus.js';
  import NumericSelect from '../NumericSelect.svelte';
  import WorkspaceModeWizard from '../WorkspaceModeWizard.svelte';
  import { WORKSPACE_TOOL_KEYS as wpToolKeys, stackLabelFor, shownToolCountFor } from './workspaceSummary.js';

  let {
    draft = $bindable(), saved = null, tmdbInput = $bindable(''),
    protocolLabel = '', downloaderLabel = '', onNotice, onWizardSaved, fieldErrors = {},
  } = $props();

  const advancedHasError = $derived(Boolean(fieldErrors.tmdb_api_key || fieldErrors.ytdlp_path || fieldErrors.server_announcement || fieldErrors.support_link_url || fieldErrors.support_link_label));
  let advancedOpen = $state(false);
  $effect(() => { if (advancedHasError) advancedOpen = true; });

  // Home "Quick Setup Guide" visibility (browser-local; the guide's Dismiss button sets the same key).
  const SETUP_GUIDE_KEY = 'vibarr_hide_setup_guide';
  let showSetupGuide = $state((() => {
    try { return localStorage.getItem(SETUP_GUIDE_KEY) !== '1'; } catch { return true; }
  })());
  function setShowSetupGuide(on) {
    showSetupGuide = !!on;
    try {
      if (on) localStorage.removeItem(SETUP_GUIDE_KEY);
      else localStorage.setItem(SETUP_GUIDE_KEY, '1');
    } catch {}
    onNotice?.(on ? t('Setup Guide will show on Home again.') : t('Setup Guide hidden from Home.'));
  }

  const appLinks = $derived(saved ? appSettingsLinks(normalizeWorkspaceSettings(saved)) : []);

  let showModeWizard = $state(false);
  const stackLabel = $derived(stackLabelFor(saved));
  const shownToolCount = $derived(shownToolCountFor(saved));

  function modeWizardSaved(updated) {
    showModeWizard = false;
    onWizardSaved?.(updated);
  }

  let pendingRiskMode = $state('');

  const authModes = [
    { id: 'login', title: 'Login Required', badge: 'Recommended', desc: 'Always require username, password, and optional 2FA.' },
    { id: 'local_bypass', title: 'Local Network Bypass', badge: 'LAN Only · Owner', desc: 'Direct LAN devices skip login using your full Owner account; external traffic still authenticates. Disables Desktop password lock.' },
    { id: 'no_auth', title: 'Disable Login (No Auth)', badge: 'Extreme Risk', desc: 'Removes all login screens (unrestricted Owner access). Automatically disables external accounts, member requests, and Desktop password lock.' },
    { id: 'proxy_auth', title: 'Reverse Proxy Auth', badge: 'Advanced', desc: 'Delegate authentication to Authelia or Authentik.' },
  ];

  function selectAuthMode(mode) {
    if (!draft) return;
    if ((mode === 'local_bypass' || mode === 'no_auth') && saved?.auth_mode !== mode) {
      pendingRiskMode = mode;
      return;
    }
    draft.auth_mode = mode;
    draft.auth_mode_confirm = '';
  }

  function confirmAuthRisk() {
    if (!draft) return;
    if (pendingRiskMode === 'local_bypass' || pendingRiskMode === 'no_auth') {
      draft.auth_mode = pendingRiskMode;
      draft.auth_mode_confirm = 'UNDERSTAND';
    }
    pendingRiskMode = '';
  }

  const timezones = [
    { group: 'Universal', zones: ['UTC'] },
    { group: 'Americas', zones: ['America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles', 'America/Anchorage', 'Pacific/Honolulu', 'America/Toronto', 'America/Vancouver', 'America/Sao_Paulo', 'America/Mexico_City'] },
    { group: 'Europe & UK', zones: ['Europe/London', 'Europe/Dublin', 'Europe/Paris', 'Europe/Berlin', 'Europe/Amsterdam', 'Europe/Madrid', 'Europe/Rome', 'Europe/Stockholm', 'Europe/Warsaw', 'Europe/Athens'] },
    { group: 'Asia & Pacific', zones: ['Asia/Tokyo', 'Asia/Seoul', 'Asia/Singapore', 'Asia/Hong_Kong', 'Asia/Kolkata', 'Asia/Dubai', 'Australia/Sydney', 'Australia/Melbourne', 'Pacific/Auckland'] },
  ];

  const diskFloorOptions = [
    { value: 5, label: '5 GB — Minimal buffer' },
    { value: 10, label: '10 GB — Recommended floor' },
    { value: 25, label: '25 GB — Comfortable NAS buffer' },
    { value: 50, label: '50 GB — Heavy 4K Remux buffer' },
    { value: 100, label: '100 GB — Enterprise safety floor' },
    { value: 250, label: '250 GB — Large RAID reserve' },
  ];

  function detectBrowserTimezone() {
    try {
      const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
      if (tz && draft) draft.timezone = tz;
    } catch {}
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && showModeWizard) showModeWizard = false; }} />

<div class="v-page-head">
  <div>
    <h2>{t('General')}</h2>
    <p>{t('Name, time zone, disk safety, Home page and sign-in.')}</p>
  </div>
</div>

<div class="s-stack">
  <!-- Workspace Mode & Tools (edited through the shared, re-runnable Mode & Tools Wizard) -->
  <section class="v-card wp-compact-card">
    <div class="wp-compact-head">
      <div class="wp-compact-title">
        <div class="sec-bar" style="margin-bottom: 2px;">
          <span class="sec-ic gold"><Sparkles size={15} /></span>
          <span class="sec-cap">{t('WORKSPACE MODE & TOOLS')}</span>
        </div>
        <p class="sub" style="margin: 0;">{t('Tailor Vibarr to how you actually use it. Hidden sections stay safely preserved, so you can switch anytime.')}</p>
      </div>
      <button type="button" class="v-btn sm wp-wizard-btn" onclick={() => (showModeWizard = true)}>
        <Sparkles size={14} /> {t('Run Mode & Tools Wizard')}
      </button>
    </div>
    <div class="wp-summary">
      <div class="wp-summary-row"><span>{t('Interface Mode')}</span><strong>{t(saved?.feature_locks?.disable_desktop ? 'Classic (Desktop Disabled by Env)' : saved?.desktop_locked_off ? 'Classic (Desktop Locked Off)' : saved?.ui_shell_mode === 'desktop' ? 'Vibarr Desktop Mode' : 'Classic Interface')}</strong></div>
      <div class="wp-summary-row"><span>{t('Stack Mode')}</span><strong>{t(stackLabel)}</strong></div>
      <div class="wp-summary-row"><span>{t('Download Protocol')}</span><strong>{t(protocolLabel)}</strong></div>
      <div class="wp-summary-row"><span>{t('Downloader')}</span><strong>{t(downloaderLabel)}</strong></div>
      {#if saved?.module_requests !== false}
        <div class="wp-summary-row"><span>{t('Non-Admin Requests')}</span><strong>{t(saved?.requests_for_members ? 'Enabled (Household)' : 'Hidden (Admin Only)')}</strong></div>
      {/if}
      <div class="wp-summary-row"><span>{t('Optional Tools')}</span><strong>{shownToolCount} / {wpToolKeys.length} {t('shown')}</strong></div>
    </div>
    {#if saved?.download_mode_source === 'inferred'}
      <div class="ks-meta" style="margin-top: 8px;">{t('Detected automatically from your existing torrent/VPN configuration. Run the wizard to lock this choice.')}</div>
    {/if}
  </section>

  {#if appLinks.length > 0}
    <section class="v-card app-links-card">
      <div class="sec-bar" style="margin-bottom: 12px;">
        <span class="sec-ic gold"><LayoutGrid size={15} /></span>
        <span class="sec-cap">{t('APP SETTINGS')}</span>
      </div>
      <p class="sub" style="margin: 0 0 12px;">{t('Each part of Vibarr keeps its own settings. Jump straight to them.')}</p>
      <div class="app-links">
        {#each appLinks as a (a.id)}
          <button type="button" class="v-btn-ghost sm app-link" title={t(a.hint)} onclick={() => router.navigate(a.route, a.query)}>
            <a.icon size={14} /> {t(a.label)} <ChevronRight size={14} />
          </button>
        {/each}
      </div>
    </section>
  {/if}

  {#if showModeWizard}
    <div class="wp-modal-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) showModeWizard = false; }}>
      <div class="wp-modal" role="dialog" aria-modal="true" aria-labelledby="wmw-title">
        <WorkspaceModeWizard
          settings={saved}
          variant="modal"
          onCancel={() => (showModeWizard = false)}
          onSaved={modeWizardSaved}
        />
      </div>
    </div>
  {/if}

  <section class="v-card">
    <div class="sec-bar">
      <span class="sec-ic gold"><Globe size={16} /></span>
      <span class="sec-cap">SYSTEM SETTINGS</span>
    </div>
    <div class="form-grid-2">
      <label class="v-field">
        <span class="v-field-label">Instance Name</span>
        <input id="settingsview-input-1" name="settingsview_input_1" class="v-input" class:v-input-invalid={fieldErrors.instance_name} type="text" maxlength="64" bind:value={draft.instance_name} placeholder="Vibarr" aria-invalid={fieldErrors.instance_name ? 'true' : undefined} />
        {#if fieldErrors.instance_name}<span class="field-err" role="alert">{fieldErrors.instance_name}</span>{/if}
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Hosting Mode')}</span>
        <select id="settingsview-hosting-mode" name="settingsview_hosting_mode" class="v-input" bind:value={draft.hosting_mode}>
          <option value="personal">{t('Personal (Just Me)')}</option>
          <option value="household">{t('Household & Friends (Multi-User)')}</option>
        </select>
        <span class="v-field-hint">{t('Household & Friends unlocks multi-user requests, invite links, guest expiry, and per-user stream caps.')}</span>
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Media Focus')}</span>
        <select id="settingsview-media-scope" name="settingsview_media_scope" class="v-input" bind:value={draft.media_scope}>
          <option value="both">{t('Movies & TV Shows')}</option>
          <option value="movies">{t('Movies Only')}</option>
          <option value="tv">{t('TV Shows Only')}</option>
          <option value="none">{t('None (Watch / IPTV Only)')}</option>
        </select>
        <span class="v-field-hint">{t('Hides unused media categories across navigation, Smart Hunt, Discover, and Setup Checklist.')}</span>
      </label>

      <div class="v-field">
        <span class="v-field-label">Timezone</span>
        <div class="tz-row">
          <select id="settingsview-select-3" name="settingsview_select_3" class="v-input" aria-label={t('Time zone')} bind:value={draft.timezone}>
            {#if !timezones.some((g) => g.zones.includes(draft.timezone))}
              <option value={draft.timezone}>{draft.timezone}</option>
            {/if}
            {#each timezones as g}
              <optgroup label={g.group}>
                {#each g.zones as z}<option value={z}>{z.replace('_', ' ')}</option>{/each}
              </optgroup>
            {/each}
          </select>
          <button type="button" class="v-btn-ghost tz-btn" title="Use browser timezone" onclick={detectBrowserTimezone}>
            <LocateFixed size={15} /> Detect
          </button>
        </div>
        {#if fieldErrors.timezone}<span class="field-err" role="alert">{fieldErrors.timezone}</span>{/if}
        <span class="v-field-hint">{t('Used for scheduled job times.')}</span>
      </div>

      <div class="v-field">
        <label class="v-field-label" for="settingsview-select-4">Low-Disk Safety Brake</label>
        <NumericSelect id="settingsview-select-4" name="settingsview_select_4" bind:value={draft.disk_floor_gb} options={diskFloorOptions} min={1} max={2000} unit="GB" />
        {#if fieldErrors.disk_floor_gb}<span class="field-err" role="alert">{fieldErrors.disk_floor_gb}</span>{/if}
        <span class="v-field-hint">{t('Downloads pause when free space drops below this.')}</span>
      </div>
    </div>
  </section>

  <section class="v-card">
    <div class="sec-bar">
      <span class="sec-ic emerald"><ShieldCheck size={16} /></span>
      <span class="sec-cap">HOME & AUTOMATION GUARDRAILS</span>
    </div>
    <div class="toggle-stack">
      <div class="toggle-row">
        <div>
          <strong>Show Smart Hunt on Home</strong>
          <p class="sub">{t('Show the Smart Hunt posters on the Home page.')}</p>
        </div>
        <label class="v-switch">
          <input id="settingsview-input-7" aria-label={t('Show Smart Hunt on Home')} name="settingsview_input_7"  type="checkbox" bind:checked={draft.show_smart_hunt_home} />
          <span class="v-switch-track"></span>
        </label>
      </div>
      <div class="divider sm"></div>
      <div class="toggle-row">
        <div>
          <strong>Show Setup Guide</strong>
          <p class="sub">{t('Show the Quick Setup Guide card on Home. Saved in this browser right away.')}</p>
        </div>
        <label class="v-switch">
          <input id="settings-show-setup-guide" name="settings_show_setup_guide" type="checkbox" aria-label={t('Show Setup Guide')} checked={showSetupGuide} onchange={(e) => setShowSetupGuide(e.currentTarget.checked)} />
          <span class="v-switch-track"></span>
        </label>
      </div>
      <div class="divider sm"></div>
      <div class="toggle-row">
        <div>
          <strong>Air-Date Guard</strong>
          <p class="sub">{t('Do not hunt TV episodes before they have aired, and warn on manual searches for them.')}</p>
        </div>
        <label class="v-switch">
          <input id="settingsview-input-9" aria-label={t('Air-Date Guard')} name="settingsview_input_9" type="checkbox" bind:checked={draft.air_date_guard} />
          <span class="v-switch-track"></span>
        </label>
      </div>
      <div class="divider sm"></div>
      <div class="toggle-row">
        <div>
          <strong>{t('Check for Updates')}</strong>
          <p class="sub">{t('About every 12 hours, Vibarr asks vibarr.com, or GitHub when that does not answer, whether a newer version is out. Nothing is installed by itself.')}</p>
        </div>
        <label class="v-switch">
          <input id="settings-check-for-updates" name="settings_check_for_updates" type="checkbox" aria-label={t('Check for Updates')} bind:checked={draft.check_for_updates} />
          <span class="v-switch-track"></span>
        </label>
      </div>
      <div class="divider sm"></div>
      <div class="toggle-row">
        <div>
          <strong>Online Theme Music Previews</strong>
          <p class="sub">Look up 30-second soundtrack previews from Apple iTunes when opening a title page. Switch off to use only local theme.mp3 files in your library.</p>
        </div>
        <label class="v-switch">
          <input id="settings-theme-music-online" name="settings_theme_music_online" type="checkbox" aria-label="Online Theme Music Previews" bind:checked={draft.theme_music_online} />
          <span class="v-switch-track"></span>
        </label>
      </div>
      <div class="divider sm"></div>
      <div class="toggle-row">
        <div>
          <strong>{t('Folders & Auto-Import')}</strong>
          <p class="sub">{t('Download and library folders, and importing finished downloads, are set in Root Folders & Paths.')}</p>
        </div>
        <button type="button" class="v-btn-ghost sm link-btn" onclick={() => router.navigate('config-folders')}>
          <FolderOpen size={14} /> {t('Open')} <ChevronRight size={14} />
        </button>
      </div>
    </div>
  </section>

  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>Authentication Mode</h3>
        <p class="sub">{t('Choose how people sign in when they open Vibarr.')}</p>
      </div>
    </div>
    <div class="choice-grid">
      {#each authModes as m (m.id)}
        <button
          type="button"
          class="v-tile"
          class:selected={draft.auth_mode === m.id}
          aria-pressed={draft.auth_mode === m.id}
          onclick={() => selectAuthMode(m.id)}
        >
          <div class="tile-head">
            <strong>{t(m.title)}</strong>
            <span
              class="v-pill"
              class:gold={m.id === 'login'}
              class:cyan={m.id === 'local_bypass'}
              class:coral={m.id === 'no_auth'}
            >{t(m.badge)}</span>
          </div>
          <p class="tile-desc">{t(m.desc)}</p>
        </button>
      {/each}
    </div>
    {#if draft.auth_mode === 'local_bypass'}
      <div class="ks-warn" style="margin-top: 12px;">
        <AlertTriangle size={15} />
        <span><strong>{t('Direct LAN Only — Full Owner Account:')}</strong> {t('Unproxied devices on your local network skip login with full Owner privileges. Desktop password lock & auto-lock are disabled while bypass is active. Proxied or tunnel traffic still requires sign-in.')}</span>
      </div>
    {:else if draft.auth_mode === 'no_auth'}
      <div class="ks-warn danger-warn" style="margin-top: 12px;">
        <AlertTriangle size={15} />
        <span><strong>{t('Login Completely Disabled:')}</strong> {t('Anyone able to reach this server gets immediate Owner access with no password or 2FA. External member accounts, invites, member requests, and Desktop password lock are automatically disabled. Never expose directly to the internet.')}</span>
      </div>
    {:else if draft.auth_mode === 'proxy_auth'}
      <div class="probe-banner ok" style="margin-top: 12px;">
        <ShieldCheck size={15} />
        <span><strong>{t('Reverse Proxy SSO:')}</strong> {t('Configure your proxy IP/CIDR and identity header under')} <strong>{t('2FA & Privacy → Reverse Proxy & Hosting')}</strong>. {t('Password login and API keys stay active as break-glass recovery.')}</span>
      </div>
    {/if}

    <AuthModeRiskModal
      mode={pendingRiskMode}
      onCancel={() => { pendingRiskMode = ''; }}
      onConfirm={confirmAuthRisk}
    />
  </section>

  <details class="v-card adv-card" bind:open={advancedOpen}>
    <summary class="adv-sum">
      <span class="sec-ic gold"><Sparkles size={16} /></span>
      <span class="sec-cap">{t('ADVANCED & OPTIONAL')}</span>
      <span class="adv-hint">{t('TMDB key, announcement, support link')}</span>
      <ChevronRight size={16} class="adv-chev" />
    </summary>
    <div class="s-stack adv-body">
      <label class="v-field">
        <span class="v-field-label">{t('TMDB API Key')} {t(saved?.has_tmdb_api_key ? '(Configured)' : '(Optional)')}</span>
        <input id="settingsview-input-6" name="settingsview_input_6" class="v-input" type="password" autocomplete="new-password" placeholder={saved?.has_tmdb_api_key ? t('Saved — leave blank to keep it') : t('Paste a TMDB v3 key')} bind:value={tmdbInput} aria-invalid={fieldErrors.tmdb_api_key ? 'true' : undefined} />
        {#if fieldErrors.tmdb_api_key}<span class="field-err" role="alert">{fieldErrors.tmdb_api_key}</span>{/if}
        <span class="v-field-hint">{t('Only needed if you want to use your own key. Vibarr has a built-in one.')}</span>
      </label>
      {#if saved?.module_creators || saved?.ytdlp_path}
        <label class="v-field">
          <span class="v-field-label">{t('yt-dlp Program Path (Creator Channels)')}</span>
          <input id="settings-ytdlp-path" name="settings_ytdlp_path" class="v-input" type="text" spellcheck="false" autocomplete="off" placeholder="/usr/local/bin/yt-dlp" bind:value={draft.ytdlp_path} aria-invalid={fieldErrors.ytdlp_path ? 'true' : undefined} />
          {#if fieldErrors.ytdlp_path}<span class="field-err" role="alert">{fieldErrors.ytdlp_path}</span>{/if}
          <span class="v-field-hint">{t('Leave blank to use yt-dlp from the system PATH.')}</span>
        </label>
      {/if}
      <div class="divider sm"></div>
      <h4 class="adv-h">{t('Announcement & Support Link')}</h4>
      <p class="sub" style="margin-bottom: 14px;">{t('Optional. A short note shown at the top of every page, and a link for tips or server costs.')}</p>
    <div class="s-stack" style="gap: 14px;">
      <label class="v-field">
        <span class="v-field-label">{t('Server Announcement Banner (Optional)')}</span>
        <textarea
          id="settingsview-announcement"
          name="settingsview_announcement"
          class="v-input"
          rows="2"
          maxlength="400"
          placeholder={t('e.g. Server restarts Sunday at 3 AM, or welcome to our family library!')}
          bind:value={draft.server_announcement}
          aria-invalid={fieldErrors.server_announcement ? 'true' : undefined}
        ></textarea>
        {#if fieldErrors.server_announcement}<span class="field-err" role="alert">{fieldErrors.server_announcement}</span>{/if}
        <span class="v-field-hint">{t('Plain text only (max 400 characters). Leave blank to hide the banner.')}</span>
      </label>
      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">{t('Support / Donation Link (Optional HTTPS URL)')}</span>
          <input
            id="settingsview-support-url"
            name="settingsview_support_url"
            class="v-input"
            type="url"
            maxlength="256"
            placeholder="https://ko-fi.com/yourserver"
            bind:value={draft.support_link_url}
            aria-invalid={fieldErrors.support_link_url ? 'true' : undefined}
          />
          {#if fieldErrors.support_link_url}<span class="field-err" role="alert">{fieldErrors.support_link_url}</span>{/if}
          <span class="v-field-hint">{t('Must start with https://. Hidden automatically on Child-Safe profiles.')}</span>
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Support Button Label')}</span>
          <input
            id="settingsview-support-label"
            name="settingsview_support_label"
            class="v-input"
            type="text"
            maxlength="32"
            placeholder={t('Help with Server Costs')}
            bind:value={draft.support_link_label}
            aria-invalid={fieldErrors.support_link_label ? 'true' : undefined}
          />
          {#if fieldErrors.support_link_label}<span class="field-err" role="alert">{fieldErrors.support_link_label}</span>{/if}
          <span class="v-field-hint">{t('Short button label shown in the top bar (max 32 characters).')}</span>
        </label>
      </div>
    </div>

    </div>
  </details>
</div>

<style>
  .sec-bar {
    display: flex;
    align-items: center;
    gap: 11px;
    padding-bottom: 14px;
    margin-bottom: 18px;
    border-bottom: 1px solid var(--stroke);
  }
  .sec-ic {
    width: 34px; height: 34px; border-radius: 9px; display: grid; place-items: center; flex-shrink: 0;
  }
  .sec-ic.gold { background: rgba(99, 102, 241, 0.14); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.3); }
  .sec-ic.emerald { background: rgba(34, 197, 94, 0.14); color: #22c55e; border: 1px solid rgba(34, 197, 94, 0.3); }
  .sec-cap { font-size: 0.75rem; font-weight: 700; letter-spacing: 0.12em; color: #cbd5e1; }
  .s-stack { display: flex; flex-direction: column; gap: 18px; }
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .form-grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px; }
  .choice-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .tile-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; width: 100%; }
  .tile-desc { margin: 0; font-size: 0.81rem; color: var(--muted); line-height: 1.45; }
  .divider { height: 1px; background: var(--stroke); margin: 18px 0; }
  .divider.sm { margin: 12px 0; }
  .tz-row { display: flex; gap: 8px; align-items: center; }
  .tz-btn { height: 41px; padding: 0 12px; flex-shrink: 0; }
  .toggle-stack { display: flex; flex-direction: column; }
  .toggle-row { display: flex; justify-content: space-between; align-items: center; gap: 16px; }
  .toggle-row strong { font-size: 0.92rem; }
  .probe-banner {
    margin-top: 12px;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 11px 14px;
    border-radius: 10px;
    font-size: 0.85rem;
    font-weight: 600;
    background: var(--coral-soft);
    border: 1px solid rgba(235, 87, 87, 0.35);
    color: var(--coral);
  }
  .probe-banner.ok {
    background: var(--emerald-soft);
    border-color: rgba(56, 189, 125, 0.35);
    color: var(--emerald-text);
  }
  .ks-warn {
    display: flex; align-items: center; gap: 9px; padding: 10px 12px; border-radius: 9px;
    background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fcd34d; font-size: 0.8rem;
  }
  .ks-warn.danger-warn {
    background: rgba(244, 63, 94, 0.14);
    border-color: rgba(244, 63, 94, 0.48);
    color: #fecdd3;
  }
  .ks-meta { font-size: 0.76rem; color: var(--muted); }
  .field-err { font-size: 0.78rem; color: var(--coral, #f87171); font-weight: 600; }
  :global(.v-input.v-input-invalid), :global(.v-input[aria-invalid='true']) { border-color: var(--coral, #f87171); }
  .app-links { display: flex; flex-wrap: wrap; gap: 8px; }
  .app-link { display: inline-flex; align-items: center; gap: 6px; }
  .link-btn { flex-shrink: 0; display: inline-flex; align-items: center; gap: 6px; }
  .adv-card { padding-top: 16px; padding-bottom: 16px; }
  .adv-sum { display: flex; align-items: center; gap: 11px; cursor: pointer; list-style: none; flex-wrap: wrap; }
  .adv-sum::-webkit-details-marker { display: none; }
  .adv-hint { font-size: 0.78rem; color: var(--muted); margin-left: auto; }
  .adv-sum :global(.adv-chev) { color: var(--muted); transition: transform 0.15s ease; }
  .adv-card[open] .adv-sum :global(.adv-chev) { transform: rotate(90deg); }
  .adv-body { margin-top: 18px; padding-top: 16px; border-top: 1px solid var(--stroke); }
  .adv-h { margin: 0; font-size: 0.92rem; font-weight: 700; }
  @media (max-width: 960px) {
    .form-grid-2, .choice-grid { grid-template-columns: 1fr; }
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  .wp-compact-card { padding: 16px 18px; }
  .wp-compact-head {
    display: flex; align-items: flex-start; justify-content: space-between;
    gap: 14px; flex-wrap: wrap; margin-bottom: 12px;
  }
  .wp-compact-title { min-width: 0; flex: 1 1 320px; }
  .wp-wizard-btn { flex-shrink: 0; align-self: center; }
  .wp-summary {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(175px, 1fr));
    gap: 8px;
  }
  .wp-summary-row {
    display: flex; flex-direction: column; gap: 3px;
    padding: 8px 11px; border-radius: 9px;
    background: rgba(15, 23, 42, 0.5); border: 1px solid rgba(148, 163, 184, 0.12);
    min-width: 0;
  }
  .wp-summary-row span {
    color: var(--muted); font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.04em;
  }
  .wp-summary-row strong {
    font-size: 0.84rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .wp-modal-backdrop {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center; padding: 24px;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
  }
  .wp-modal {
    width: 100%; max-width: 880px; padding: 26px 26px 22px; border-radius: 18px;
    background: rgba(15, 23, 42, 0.97); border: 1px solid rgba(148, 163, 184, 0.14);
    box-shadow: 0 18px 60px rgba(0, 0, 0, 0.5);
    animation: vFadeRise 0.18s ease;
  }
</style>
