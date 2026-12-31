<script>
  import { untrack } from 'svelte';
  import QRCode from 'qrcode';
  import {
    User, Lock, ShieldCheck, Check, Copy, ArrowLeft, ArrowRight, Eye, EyeOff,
    AlertTriangle, Home, Shield, Heart, Monitor, PanelLeft, Cloud, Sparkles,
    Compass, Film, Download, HardDrive, Settings,
  } from '@lucide/svelte';
  import RotatingBackdrop from './RotatingBackdrop.svelte';
  import WorkspaceModeWizard from './WorkspaceModeWizard.svelte';
  import AuthModeRiskModal from './AuthModeRiskModal.svelte';
  import { t, LANGUAGES, getLang, setLang } from '../lib/i18n.svelte.js';
  import {
    saveSetupStep, readSetupShellChoice, saveSetupShellChoice, clearSetupStep, browserTimeZone,
    passwordTooLong, plainSetupError, plainRecoveryError, PASSWORD_TOO_LONG,
  } from '../lib/setupProgress.js';
  import { copyText as copyToClipboard } from './settings/clipboard.js';

  let { onComplete, resumeStep = 0, setupTokenRequired = false, linkedSetupToken = '', desktopDisabledByEnv = false } = $props();

  let isNarrowScreen = $state(typeof window !== 'undefined' ? window.innerWidth <= 820 : false);

  const savedShellChoice = readSetupShellChoice();
  let isDesktopScreen = $state(typeof window !== 'undefined' ? window.innerWidth >= 960 : true);
  let selectedShell = $state(savedShellChoice?.shell || 'classic'); // 'classic' | 'desktop' (previewed live, locked in only when Setup completes)
  let lockDesktopOff = $state(Boolean(savedShellChoice?.lockDesktopOff));
  let cloudCaps = $state(null);
  let finishing = $state(false);
  let appVersion = $state('');

  $effect(() => {
    let active = true;
    fetch('./api/v1/health', { cache: 'no-store' })
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (active && d?.version) appVersion = String(d.version).replace(/^v/i, '');
      })
      .catch(() => {});
    return () => { active = false; };
  });

  const canOfferDesktop = $derived(isDesktopScreen && !desktopDisabledByEnv);
  const desktopSelected = $derived(!desktopDisabledByEnv && !lockDesktopOff && selectedShell === 'desktop');
  const desktopPreviewActive = $derived(canOfferDesktop && selectedShell === 'desktop');

  function firstStep() {
    return resumeStep >= 2 && resumeStep <= 6 ? resumeStep : 0;
  }

  let step = $state(firstStep());
  let setupMainEl = $state(null);

  $effect(() => {
    const _cur = step;
    if (setupMainEl) setupMainEl.scrollTop = 0;
    if (typeof window !== 'undefined') window.scrollTo({ top: 0, behavior: 'instant' });
  });
  let username = $state('');
  let password = $state('');
  let setupToken = $state(untrack(() => linkedSetupToken));
  let recoveryPassword = $state('');
  let confirmPass = $state('');
  let showPass = $state(false);
  let error = $state('');
  let busy = $state(false);

  // An error belongs to the step it happened on, so Back or Continue never carries it along.
  let errorStep = null;
  $effect(() => {
    const cur = step;
    if (errorStep !== null && errorStep !== cur) error = '';
    errorStep = cur;
  });

  // Step 2: 2FA
  let totpSecret = $state('');
  let qrDataURL = $state('');
  let otpCode = $state('');
  let totpVerified = $state(false);
  let copiedSecret = $state(false);
  let settingUp2FA = $state(false);

  // Step 3: Auth Mode
  let authMode = $state('login');
  let pendingRiskMode = $state('');
  let confirmedRiskModes = $state({ local_bypass: false, no_auth: false });

  // Step 4: Workspace Mode & Tools (shared WorkspaceModeWizard; Vibarr Only + Usenet Only by default)
  let savedSettings = $state(null);

  // Step 5: Recovery Key
  let recoveryKey = $state('');
  let recoveryOtp = $state('');
  let recoveryLoading = $state(false);
  let recoveryError = $state('');
  let recoveryRefused = $state(false);
  let copiedRecovery = $state(false);
  let confirmedSaved = $state(false);
  let allowOwnerResetFile = $state(false);

  // Step 6: Doctor / Ready
  let doctor = $state(null);
  let showAllChecks = $state(false);
  // The finish step leads with real host/environment issues; expected first-run "not configured yet"
  // warnings (indexers, downloaders, backups) are handled in the post-setup checklist and stay under "Show all checks".
  const firstRunExpectedWarn = /^(indexers?\s+readiness|downloader\s+readiness|backup\s+freshness|connected\s+apps)$/i;
  let wizardChecks = $derived((doctor?.checks || []).filter((c) => savedSettings?.module_media_convert || !/gpu|transcod|ffmpeg/i.test(c.name || '')));
  let attentionChecks = $derived(
    wizardChecks.filter((c) => c.status === 'error' || (c.status === 'warn' && !firstRunExpectedWarn.test((c.name || '').trim())))
  );

  const showInterfaceStep = $derived(canOfferDesktop || desktopDisabledByEnv || step === 0.5 || selectedShell === 'desktop');
  const steps = $derived.by(() => {
    const list = [{ num: 0, title: 'Welcome', sub: 'A note from Admin9705' }];
    if (showInterfaceStep) {
      list.push({ num: 0.5, title: 'Interface', sub: 'Classic or Desktop' });
    }
    list.push(
      { num: 1, title: 'Account', sub: 'Create admin credentials' },
      { num: 2, title: '2FA', sub: 'Two-factor security' },
      { num: 3, title: 'Auth', sub: 'Access settings' },
      { num: 4, title: 'Workspace', sub: 'Mode & tools' },
      { num: 5, title: 'Recovery', sub: 'Backup key' },
      { num: 6, title: 'Finish', sub: 'Ready to go' },
    );
    return list;
  });

  const currentStepIdx = $derived(Math.max(0, steps.findIndex((s) => s.num === step)));
  const currentStepMeta = $derived(steps[currentStepIdx] || steps[0]);
  const progressPct = $derived(Math.round(((currentStepIdx + 1) / Math.max(1, steps.length)) * 100));

  const authChoices = [
    { id: 'login', title: 'Login Mode', badge: 'Recommended', desc: 'Standard login required for all connections. Best security for most users.' },
    { id: 'local_bypass', title: 'Local Bypass Mode', badge: 'LAN Only · Owner', desc: 'Direct LAN devices skip login using your full Owner account; external traffic still authenticates. Disables Desktop password lock.' },
    { id: 'no_auth', title: 'Disable Login (No Auth)', badge: 'Extreme Risk', desc: 'Removes all login screens (unrestricted Owner access). Automatically disables external accounts, member requests, and Desktop password lock.' },
    { id: 'proxy_auth', title: 'Reverse Proxy Mode', badge: 'Advanced', desc: 'Delegate sign-in to Authelia or Authentik.' },
  ];

  function selectAuthChoice(id) {
    error = '';
    if ((id === 'local_bypass' || id === 'no_auth') && !confirmedRiskModes[id]) {
      pendingRiskMode = id;
      return;
    }
    authMode = id;
  }

  function confirmAuthRisk() {
    if (pendingRiskMode === 'local_bypass' || pendingRiskMode === 'no_auth') {
      confirmedRiskModes = { ...confirmedRiskModes, [pendingRiskMode]: true };
      authMode = pendingRiskMode;
    }
    pendingRiskMode = '';
  }

  async function submitAccount(e) {
    e.preventDefault();
    error = '';
    if (password !== confirmPass) {
      error = t('Passwords do not match.');
      return;
    }
    if (passwordTooLong(password)) {
      error = t(PASSWORD_TOO_LONG);
      return;
    }
    busy = true;
    try {
      const payload = { username, password };
      if (setupTokenRequired) payload.setup_token = setupToken.trim();
      const res = await fetch('/api/v1/auth/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (!res.ok) {
        const detail = (await res.json().catch(() => ({}))).detail;
        // Another tab or browser finished this step first: reload into sign-in or the resumed setup.
        if (res.status === 403 && detail === 'initial setup already completed') {
          window.location.reload();
          return;
        }
        error = t(plainSetupError(detail, { status: res.status, tokenEntered: Boolean(payload.setup_token) }) || 'Setup failed');
        return;
      }
      recoveryPassword = password;
      password = '';
      confirmPass = '';
      setupToken = '';
      step = 2;
      await applyBrowserTimeZone();
      await init2FA();
    } catch {
      error = t('Network error creating admin account. Please try again.');
    } finally {
      busy = false;
    }
  }

  // A fresh install keeps times in UTC; adopt the browser's zone so the calendar and schedules match
  // the owner's clock from the first day. General settings can still change it.
  async function applyBrowserTimeZone() {
    const tz = browserTimeZone();
    if (!tz || tz === 'UTC') return;
    try {
      await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ timezone: tz }),
      });
    } catch {}
  }

  async function loadRecoveryKey() {
    // The key only stands in for the authenticator code, so there is nothing to make without one.
    if (!totpVerified || recoveryKey || recoveryLoading) return;
    const trimmedOtp = recoveryOtp.trim();
    if (trimmedOtp.length !== 6) return;
    recoveryLoading = true;
    recoveryError = '';
    try {
      const payload = { password: recoveryPassword, totp_code: trimmedOtp };
      const rkRes = await fetch('/api/v1/auth/recovery-key/generate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await rkRes.json().catch(() => ({}));
      if (rkRes.ok && data.recovery_key) {
        recoveryKey = data.recovery_key;
        recoveryPassword = '';
        recoveryOtp = '';
      } else {
        // Without a password session no code will be accepted here, so the step must not block setup.
        recoveryRefused = rkRes.status === 403 && data.code !== 'reconfirm_failed';
        recoveryError = t(plainRecoveryError(data.detail, { twoFactor: true })
          || 'Could not generate recovery key. Enter a fresh 6-digit authenticator code and try again.');
      }
    } catch {
      recoveryError = t('Network error generating recovery key. Please retry.');
    } finally {
      recoveryLoading = false;
    }
  }

  async function loadDoctor() {
    const [docRes, capRes] = await Promise.all([
      fetch('/api/v1/system/doctor').catch(() => null),
      fetch('/api/v1/drives/capabilities').catch(() => null),
    ]);
    if (docRes?.ok) doctor = await docRes.json().catch(() => null);
    if (capRes?.ok) cloudCaps = await capRes.json().catch(() => null);
  }

  async function finishSetup() {
    if (finishing) return;
    finishing = true;
    error = '';
    try {
      const shellMode = desktopSelected ? 'desktop' : 'classic';
      const patch = {
        ui_shell_mode: shellMode,
        desktop_locked_off: lockDesktopOff && shellMode === 'classic',
        owner_reset_file_enabled: allowOwnerResetFile,
        setup_completed: true,
      };
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      const updated = await res.json().catch(() => null);
      if (!res.ok) {
        error = t(updated?.detail || 'Could not complete setup. Please try again.');
        return;
      }
      const finalSettings = updated || (savedSettings ? { ...savedSettings, ...patch } : { ...patch });
      clearSetupStep();
      onComplete?.(finalSettings);
    } catch {
      error = t('Network error finishing setup. Please try again.');
    } finally {
      finishing = false;
    }
  }

  // Returning to a later step after a refresh: reload what that step shows.
  async function restoreStep() {
    const startStep = step;
    if (startStep < 2) return;
    const [res, meRes] = await Promise.all([
      startStep >= 3 ? fetch('/api/v1/settings').catch(() => null) : Promise.resolve(null),
      fetch('/api/v1/auth/me').catch(() => null),
    ]);
    if (res?.ok && step === startStep && !savingAuth && !savedSettings) {
      const loaded = await res.json().catch(() => null);
      if (loaded && step === startStep && !savingAuth && !savedSettings) {
        savedSettings = loaded;
        if (loaded.auth_mode) {
          authMode = loaded.auth_mode;
        }
      }
    }
    if (meRes?.ok) {
      const me = await meRes.json().catch(() => null);
      if (me) totpVerified = Boolean(me.totp_enabled);
    }
    if (step === 2 && !totpVerified) await init2FA();
    if (step === 5) await loadRecoveryKey();
    if (step === 6) await loadDoctor();
  }
  restoreStep();

  $effect(() => {
    saveSetupStep(step);
  });

  $effect(() => {
    saveSetupShellChoice(selectedShell, lockDesktopOff);
  });

  async function init2FA(fromUser = false) {
    if (settingUp2FA) return;
    if (!recoveryPassword) {
      if (fromUser) {
        error = t('Enter your account password to display the authenticator QR code.');
        if (typeof document !== 'undefined') {
          document.getElementById('setupwizard-2fa-password')?.focus();
        }
      }
      return;
    }
    settingUp2FA = true;
    error = '';
    try {
      const res = await fetch('/api/v1/auth/2fa/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password: recoveryPassword }),
      });
      if (res.ok) {
        const data = await res.json();
        totpSecret = data.secret;
        qrDataURL = await QRCode.toDataURL(data.otpauth_uri, {
          width: 196,
          margin: 2,
          color: { dark: '#060f1d', light: '#ffffff' },
        });
      } else {
        const d = await res.json().catch(() => ({}));
        error = t(d.detail || 'Could not start 2FA setup.');
      }
    } catch {
      error = t('Network error starting 2FA setup.');
    } finally {
      settingUp2FA = false;
    }
  }

  let verifying2FA = $state(false);

  async function verify2FA(e) {
    e.preventDefault();
    if (verifying2FA) return;
    verifying2FA = true;
    error = '';
    try {
      const res = await fetch('/api/v1/auth/2fa/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: otpCode }),
      });
      if (!res.ok) {
        const rawDetail = (await res.json().catch(() => ({}))).detail;
        const detail = typeof rawDetail === 'string' ? rawDetail : '';
        error = t(!detail || detail.toLowerCase() === 'invalid 6-digit authenticator code' ? 'Invalid 6-digit authenticator code' : detail);
        return;
      }
      totpVerified = true;
      recoveryKey = '';
      copiedRecovery = false;
      confirmedSaved = false;
      // From here the recovery key needs a fresh code, not the password.
      totpSecret = '';
      qrDataURL = '';
      otpCode = '';
      recoveryPassword = '';
      step = 3;
    } catch {
      error = t('Network error verifying 2FA code. Please try again.');
    } finally {
      verifying2FA = false;
    }
  }

  let savingAuth = $state(false);

  async function saveAuthMode() {
    if (savingAuth) return;
    error = '';
    if ((authMode === 'local_bypass' || authMode === 'no_auth') && !confirmedRiskModes[authMode]) {
      pendingRiskMode = authMode;
      return;
    }
    const payload = { auth_mode: authMode };
    if (authMode === 'local_bypass' || authMode === 'no_auth') {
      payload.auth_mode_confirm = 'UNDERSTAND';
    }
    savingAuth = true;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        error = t(d.detail || 'Could not save authentication mode.');
        return;
      }
      savedSettings = await res.json().catch(() => savedSettings);
    } catch {
      error = t('Network error saving authentication mode.');
      return;
    } finally {
      savingAuth = false;
    }
    if (step === 3) step = 4;
  }

  async function workspaceSaved(updated) {
    savedSettings = updated;
    error = '';
    step = 5;
    await loadRecoveryKey();
  }

  async function goFinish() {
    error = '';
    step = 6;
    await loadDoctor();
  }

  async function copyText(val, which) {
    const ok = await copyToClipboard(val);
    if (!ok) return;
    if (which === 'secret') {
      copiedSecret = true;
      setTimeout(() => (copiedSecret = false), 1800);
    } else {
      copiedRecovery = true;
      confirmedSaved = true;
      setTimeout(() => (copiedRecovery = false), 2200);
    }
  }
</script>

<svelte:window onresize={() => { isDesktopScreen = window.innerWidth >= 960; isNarrowScreen = window.innerWidth <= 820; }} />

<div class="setup-page" class:desktop-preview-mode={desktopPreviewActive}>
  <RotatingBackdrop />

  {#if desktopPreviewActive}
    <!-- Non-clickable Live Desktop Preview backdrop while Setup runs inside a centered OS window -->
    <div class="oobe-dt-backdrop" aria-hidden="true">
      <div class="oobe-dt-topbar">
        <div class="oobe-dt-pills">
          <span class="oobe-pill accent"><Sparkles size={11} /> Vibarr</span>
          <span class="oobe-pill">{t('Desktop Preview')}</span>
          <span class="oobe-pill">{t('Split')}</span>
        </div>
        <div class="oobe-dt-pills">
          <span class="oobe-pill">{t('Notifications')}</span>
          <span class="oobe-pill emerald">{t('Idle')}</span>
        </div>
        <div class="oobe-dt-pills">
          <span class="oobe-pill">{t('Pulse')}</span>
          <span class="oobe-pill">{t('Drives')}</span>
          <span class="oobe-pill">{t('Lock')}</span>
        </div>
      </div>
      <div class="oobe-dt-dock">
        <span class="oobe-dock-ic active"><Home size={17} /></span>
        <span class="oobe-dock-ic"><Compass size={17} /></span>
        <span class="oobe-dock-ic"><Film size={17} /></span>
        <span class="oobe-dock-ic"><Download size={17} /></span>
        <span class="oobe-dock-ic"><HardDrive size={17} /></span>
        <span class="oobe-dock-ic"><Settings size={17} /></span>
      </div>
    </div>
  {/if}

  <div class="setup-shell-frame" class:os-window={desktopPreviewActive}>
    {#if desktopPreviewActive}
      <div class="oobe-win-bar">
        <div class="oobe-win-dots" aria-hidden="true">
          <span class="dot-indigo"></span>
          <span class="dot-cyan"></span>
          <span class="dot-emerald"></span>
        </div>
        <span class="oobe-win-title"><Monitor size={13} /> {t('Vibarr Setup — Desktop Mode Preview (Alpha · becomes interactive after setup)')}</span>
        <button type="button" class="oobe-win-back" onclick={() => { selectedShell = 'classic'; }}>
          <PanelLeft size={12} /> {t('Use Classic instead')}
        </button>
      </div>
    {/if}

  <div class="setup-layout">
    <!-- Full-Height 100vh Left Frosted Progress Rail -->
    <aside class="setup-rail">
      <div class="rail-brand">
        <div class="rail-logo-ring"><img src="./logo/256.png" alt="Vibarr" /></div>
        <div class="rail-brand-text">
          <h1 class="rail-title">Vibarr</h1>
          <span class="rail-sub">{t('SETUP')}{#if appVersion} · v{appVersion}{/if}</span>
        </div>
        <select id="setup-language" name="setup_language" class="rail-lang" aria-label={t('Interface Language')} title={t('Interface Language')} value={getLang()} onchange={(e) => setLang(e.currentTarget.value)} data-no-i18n>
          {#each LANGUAGES as l (l.code)}
            <option value={l.code}>{l.flag} {isNarrowScreen ? l.short : l.name}</option>
          {/each}
        </select>
        <span class="mobile-step-pill tnum">{currentStepIdx + 1}/{steps.length} · {t(currentStepMeta.title)}</span>
      </div>
      <div class="mobile-progress-track" aria-hidden="true">
        <div class="mobile-progress-fill" style:width={`${progressPct}%`}></div>
      </div>

      <ol class="rail-steps">
        {#each steps as s, i}
          <li class:done={step > s.num} class:current={step === s.num} class:last={i === steps.length - 1} aria-current={step === s.num ? 'step' : undefined}>
            <div class="step-circle">
              {#if step > s.num}<Check size={16} strokeWidth={2.8} />{:else if s.num === 0}<Heart size={15} />{:else if s.num === 0.5}<Monitor size={15} />{:else}{s.num}{/if}
            </div>
            <div class="step-meta">
              <strong>{t(s.title)}</strong>
              <span>{t(s.sub)}</span>
            </div>
          </li>
        {/each}
      </ol>

      <div class="rail-foot">{t('Powered by Vibarr')}{#if appVersion} v{appVersion}{/if} · vibarr.com</div>
    </aside>

    <!-- Right Centered Frosted Glass Card -->
    <main class="setup-main" bind:this={setupMainEl}>
      <div class="glass-card" class:wide={step === 4 || step === 0.5} class:letter={step === 0}>
        {#if error}<div class="err-banner" role="alert">{error}</div>{/if}

        {#if step === 0}
          <article class="step-body welcome-letter" aria-labelledby="setupwizard-welcome-title">
            <p class="letter-kicker"><Heart size={14} /> {t('A note from the founder')}</p>
            <h2 id="setupwizard-welcome-title">{t('Welcome to Vibarr!')}</h2>
            <p>{t("Thanks for giving Vibarr a spot on your server, and a genuine thank you to everyone who supported Huntarr along the way.")}</p>
            <p>{t("Huntarr shut down after my brother passed away. Carrying that loss alongside constant pile-ons over a free project, including heated noise around AI-assisted development (which still takes real know-how and heavy hands-on oversight to build right), was simply too much at the time. Every lesson from those thousands of hours went straight into rebuilding Vibarr from scratch: faster, cleaner, and far more capable.")}</p>
            <div class="letter-sec-box">
              <Shield size={16} />
              <p><strong>{t('Security & Defense in Depth:')}</strong> {t("In the age of AI, software security is an ongoing race for every project. Vibarr is engineered security-first and maintains a proper channel for responsible security reports. Even so, always layer your defenses — if you expose any self-hosted app to the public internet, securing your network, reverse proxy, firewall, and access layers is ultimately your responsibility.")}</p>
            </div>
            <p class="letter-sign">{t('— Admin9705 · “Just Be a Bro”')}</p>

            <div class="step-actions end">
              <button type="button" class="v-btn lg-btn" onclick={() => (step = showInterfaceStep ? 0.5 : 1)}>{t('Get Started →')}</button>
            </div>
          </article>

        {:else if step === 0.5}
          <div class="step-body">
            <h2>{t('Choose Your Interface Style')}</h2>
            <p class="lede">{t('Pick how you want Vibarr to look and feel. You can switch anytime unless Desktop Mode is locked off below.')}</p>

            {#if canOfferDesktop || (!desktopDisabledByEnv && selectedShell === 'desktop')}
              <section class="oobe-mode-box" aria-label={t('Choose your interface style')}>
                <div class="oobe-mode-grid" role="radiogroup" aria-label={t('Interface style')}>
                  <button
                    type="button"
                    role="radio"
                    aria-checked={selectedShell === 'classic'}
                    class="v-tile oobe-tile"
                    class:selected={selectedShell === 'classic'}
                    onclick={() => { selectedShell = 'classic'; }}
                  >
                    <div class="oobe-tile-head">
                      <PanelLeft size={16} />
                      <strong>{t('Classic Interface Mode')}</strong>
                      <span class="v-pill cyan">{t('Standard')}</span>
                    </div>
                    <p>{t('Clean sidebar navigation with focused full-screen workspaces. Works everywhere.')}</p>
                  </button>

                  <button
                    type="button"
                    role="radio"
                    aria-checked={selectedShell === 'desktop'}
                    class="v-tile oobe-tile"
                    class:selected={selectedShell === 'desktop'}
                    onclick={() => { selectedShell = 'desktop'; lockDesktopOff = false; }}
                  >
                    <div class="oobe-tile-head">
                      <Monitor size={16} />
                      <strong>{t('Vibarr Desktop Mode')}</strong>
                      <span class="v-pill amber">{t('Alpha')}</span>
                      <span class="v-pill gold">{t('Owner Only')}</span>
                    </div>
                    <p>{t('Alpha — actively being worked on. OS-style top bar, floating dock, split-screen tiling, widgets, and auto-lock. Click to preview live.')}</p>
                  </button>
                </div>

                {#if selectedShell === 'classic'}
                  <label class="oobe-lock-opt" for="setup-lock-desktop-off">
                    <input
                      id="setup-lock-desktop-off"
                      name="setup_lock_desktop_off"
                      type="checkbox"
                      bind:checked={lockDesktopOff}
                    />
                    <span>
                      <strong>{t('Lock off Desktop Mode for security')}</strong> —
                      {t('If you lock it off here, Desktop Mode cannot be turned on again after setup, not even in Settings. Leave this unticked if you may want it.')}
                    </span>
                  </label>
                {/if}
              </section>
            {:else if desktopDisabledByEnv}
              <p class="oobe-env-note">
                <Shield size={14} /> {t('Desktop Mode is disabled by server environment flag (VIBARR_DISABLE_DESKTOP=ON). Setup will configure Classic Interface Mode.')}
              </p>
            {/if}

            <div class="step-actions">
              <button type="button" class="v-btn-ghost" onclick={() => (step = 0)}><ArrowLeft size={14} /> {t('Back')}</button>
              <button type="button" class="v-btn" onclick={() => (step = 1)}>{t('Continue')} <ArrowRight size={15} /></button>
            </div>
          </div>

        {:else if step === 1}
          <form class="step-body" onsubmit={submitAccount}>
            <h2>{t('Create Your Admin Account')}</h2>
            <p class="lede">{t("Let's create your admin account to get started.")}</p>

            <label class="s-field">
              <span class="s-label"><User size={14} class="ic-gold" /> {t('Username')}</span>
              <input id="setupwizard-input-1" name="setupwizard_input_1"  class="v-input" type="text" bind:value={username} required minlength="3" maxlength="32" placeholder={t('Choose a username')} autocomplete="username" />
            </label>

            <label class="s-field">
              <span class="s-label"><Lock size={14} class="ic-gold" /> {t('Password')}</span>
              <div class="pass-wrap">
                <input id="setupwizard-input-2" name="setupwizard_input_2"  class="v-input" type={showPass ? 'text' : 'password'} bind:value={password} required minlength="8" placeholder={t('At least 8 characters')} autocomplete="new-password" />
                <button type="button" class="v-btn-ghost eye-btn" onclick={() => (showPass = !showPass)} title={t('Toggle visibility')} aria-label={t('Toggle visibility')}>
                  {#if showPass}<EyeOff size={15} />{:else}<Eye size={15} />{/if}
                </button>
              </div>
            </label>

            <label class="s-field">
              <span class="s-label"><ShieldCheck size={14} class="ic-gold" /> {t('Confirm Password')}</span>
              <input id="setupwizard-input-3" name="setupwizard_input_3"  class="v-input" type={showPass ? 'text' : 'password'} bind:value={confirmPass} required minlength="8" placeholder={t('Re-enter your password')} autocomplete="new-password" />
            </label>

            {#if setupTokenRequired}
              <label class="s-field">
                <span class="s-label"><Shield size={14} class="ic-gold" /> {t('One-Time Setup Token')}</span>
                <input id="setupwizard-setup-token" name="setup_token" class="v-input" type="text" bind:value={setupToken} required placeholder={t('Paste token from server startup logs')} autocomplete="off" />
                <span class="s-hint">{t('The one-time token is printed in the Vibarr startup logs. It proves that you run this server.')}</span>
                <span class="s-hint">{t('Where to find it: Docker: run "docker logs vibarr". Unraid: Docker tab, click the Vibarr icon, then Logs. Linux service: run "sudo journalctl -u vibarr". macOS: ~/Library/Application Support/Vibarr/vibarr-app.log. Windows: the "Start Vibarr Server" window. Homebrew: $(brew --prefix)/var/log/vibarr.log.')}</span>
              </label>
            {/if}

            <div class="step-actions">
              <button type="button" class="v-btn-ghost" onclick={() => (step = showInterfaceStep ? 0.5 : 0)}><ArrowLeft size={14} /> {t('Back')}</button>
              <button type="submit" class="v-btn" disabled={busy}>
                {busy ? t('Creating Account…') : t('Continue')} <ArrowRight size={15} />
              </button>
            </div>
          </form>

        {:else if step === 2 && totpVerified}
          <div class="step-body">
            <h2>{t('Two-Factor Authentication')}</h2>
            <p class="lede">{t('Two-factor authentication enabled.')}</p>
            <div class="step-actions end">
              <button type="button" class="v-btn" onclick={() => (step = 3)}>{t('Continue')} <ArrowRight size={15} /></button>
            </div>
          </div>

        {:else if step === 2}
          <form class="step-body" onsubmit={verify2FA}>
            <h2>{t('Two-Factor Authentication')}</h2>
            <p class="lede">{t('Secure your account with an authenticator app. QR code is rendered locally — zero external calls.')}</p>

            {#if qrDataURL}
              <div class="qr-plate">
                <img src={qrDataURL} alt={t('2FA QR Code')} class="qr-img" />
                <div class="qr-right">
                  <span class="qr-kicker">{t('Or enter manually')}</span>
                  <code class="qr-secret">{totpSecret}</code>
                  <button type="button" class="v-btn-ghost sm-copy" onclick={() => copyText(totpSecret, 'secret')}>
                    {#if copiedSecret}<Check size={14} /> {t('Copied!')}{:else}<Copy size={14} /> {t('Copy Secret')}{/if}
                  </button>
                </div>
              </div>
            {:else}
              <label class="s-field">
                <span class="s-label"><Lock size={14} class="ic-gold" /> {t('Enter your account password to display the authenticator QR code.')}</span>
                <div class="step-actions" style="margin-top: 4px;">
                  <input id="setupwizard-2fa-password" name="setupwizard_2fa_password" class="v-input" type="password" autocomplete="current-password" placeholder={t('Current password')} bind:value={recoveryPassword} onkeydown={(e) => { if (e.key === 'Enter') { e.preventDefault(); init2FA(true); } }} />
                  <button type="button" class="v-btn-ghost" disabled={settingUp2FA} onclick={() => init2FA(true)}>{settingUp2FA ? t('Loading…') : t('Show QR Code')}</button>
                </div>
              </label>
            {/if}

            <label class="s-field">
              <span class="s-label"><Shield size={14} class="ic-gold" /> {t('Verification Code')}</span>
              <input id="setupwizard-input-4" name="setupwizard_input_4"  class="v-input tnum" type="text" inputmode="numeric" maxlength="6" placeholder="123456" bind:value={otpCode} required />
            </label>

            <div class="step-actions">
              <button type="button" class="v-btn-ghost" disabled={verifying2FA} onclick={() => { error = ''; recoveryPassword = ''; totpSecret = ''; qrDataURL = ''; otpCode = ''; step = 3; }}>{t('Skip for now')}</button>
              <button type="submit" class="v-btn" disabled={verifying2FA}>{verifying2FA ? t('Verifying…') : t('Verify & Continue')} <ArrowRight size={15} /></button>
            </div>
          </form>

        {:else if step === 3}
          <div class="step-body">
            <h2>{t('Authentication Mode')}</h2>
            <p class="lede">{t('Choose how users will access Vibarr.')}</p>

            <div class="auth-cards" role="radiogroup" aria-label={t('Authentication Mode')}>
              {#each authChoices as c}
                <button
                  type="button"
                  role="radio"
                  aria-checked={authMode === c.id}
                  aria-label={t(c.title)}
                  class="v-tile auth-tile"
                  class:selected={authMode === c.id}
                  onclick={() => selectAuthChoice(c.id)}
                >
                  <div class="auth-tile-top">
                    <strong>{t(c.title)}</strong>
                    <span
                      class="v-pill"
                      class:gold={c.id === 'login'}
                      class:cyan={c.id === 'local_bypass'}
                      class:coral={c.id === 'no_auth'}
                    >{t(c.badge)}</span>
                  </div>
                  <p>{t(c.desc)}</p>
                </button>
              {/each}
            </div>

            <AuthModeRiskModal
              mode={pendingRiskMode}
              onCancel={() => { pendingRiskMode = ''; }}
              onConfirm={confirmAuthRisk}
            />

            <div class="step-actions">
              <button type="button" class="v-btn-ghost" onclick={() => (step = 2)}><ArrowLeft size={14} /> {t('Back')}</button>
              <button type="button" class="v-btn" disabled={savingAuth} onclick={saveAuthMode}>{savingAuth ? t('Saving…') : t('Continue')} <ArrowRight size={15} /></button>
            </div>
          </div>

        {:else if step === 4}
          <WorkspaceModeWizard
            settings={savedSettings}
            noAuth={authMode === 'no_auth'}
            variant="setup"
            onBack={() => (step = 3)}
            onSaved={workspaceSaved}
          />

        {:else if step === 5}
          <div class="step-body">
            <h2>{t('Recovery Key')}</h2>
            {#if totpVerified}
              <p class="lede">{t('If you lose your authenticator device, sign in with your password and this key instead of the 6-digit code.')}</p>
            {:else}
              <p class="lede">{t('A recovery key is only needed when two-factor sign-in is on. You can turn on two-factor sign-in and create a key later in Settings.')}</p>
            {/if}

            <div class="rec-panel">
              <div class="rec-reset-opt">
                <label class="rec-reset-toggle" for="setup-allow-owner-reset-file">
                  <input
                    id="setup-allow-owner-reset-file"
                    name="setup_allow_owner_reset_file"
                    type="checkbox"
                    bind:checked={allowOwnerResetFile}
                  />
                  <span class="rec-reset-copy">
                    <span class="rec-reset-head">
                      <strong>{t('Allow local file password reset')}</strong>
                      <span class="v-pill cyan">{t('Off by default for security')}</span>
                    </span>
                    <span class="rec-reset-desc">
                      {t('Allow resetting the owner password by placing a file named')}
                      <code class="rec-file">reset-owner-password</code>
                      {t('in the config folder and restarting Vibarr. This choice is locked when setup finishes and cannot be changed afterward.')}
                    </span>
                  </span>
                </label>

                {#if allowOwnerResetFile}
                  <div class="rec-reset-danger" role="alert">
                    <AlertTriangle size={17} />
                    <p>
                      <strong>{t('Security warning:')}</strong>
                      {t('Anyone with write access to the Vibarr config folder can replace the owner password and turn off two-factor sign-in by placing a')}
                      <code class="rec-file">reset-owner-password</code>
                      {t('file there and restarting Vibarr. Once setup completes, this setting is permanently locked and cannot be turned off.')}
                    </p>
                  </div>
                {/if}
              </div>

              {#if totpVerified}
                {#if !recoveryKey}
                  <div class="step-actions" style="margin-top: 2px;">
                    <input id="setupwizard-recovery-otp" name="setupwizard_recovery_otp" class="v-input tnum" type="text" inputmode="numeric" autocomplete="one-time-code" maxlength="6" placeholder={t('Fresh 6-digit authenticator code')} aria-label={t('Fresh 6-digit authenticator code')} bind:value={recoveryOtp} />
                    <button type="button" class="v-btn-ghost" disabled={recoveryLoading || recoveryOtp.trim().length !== 6} onclick={loadRecoveryKey}>
                      {recoveryLoading ? t('Generating…') : t('Generate Key')}
                    </button>
                  </div>
                {/if}
                {#if recoveryError}
                  <div class="err-box" role="alert">{recoveryError}</div>
                {/if}
                <div class="rec-plate">
                  <code class:hint={!recoveryKey}>{recoveryKey || (recoveryLoading ? t('Generating…') : t('Enter a fresh 6-digit authenticator code above to generate your recovery key.'))}</code>
                </div>

                <div class="rec-bar">
                  <button type="button" class="copy-emerald" class:copied={copiedRecovery} disabled={!recoveryKey} onclick={() => copyText(recoveryKey, 'recovery')}>
                    {#if copiedRecovery}<Check size={15} /> {t('Copied!')}{:else}<Copy size={15} /> {t('Copy Key')}{/if}
                  </button>
                  <span class="rec-once"><AlertTriangle size={14} /> {t('Will not be shown again')}</span>
                </div>
              {/if}
            </div>

            <div class="step-actions">
              <button type="button" class="v-btn-ghost" onclick={() => (step = 4)}><ArrowLeft size={14} /> {t('Back')}</button>
              {#if totpVerified && !recoveryKey && recoveryRefused}
                <button type="button" class="v-btn-ghost" onclick={goFinish}>{t('Skip for now')}</button>
              {/if}
              <button type="button" class="v-btn" disabled={totpVerified && !recoveryKey} onclick={goFinish}>
                {#if totpVerified}<Check size={15} /> {confirmedSaved ? t("Yes, I've saved it") : t("I've saved my recovery key")}{:else}{t('Continue')}{/if} <ArrowRight size={15} />
              </button>
            </div>
          </div>

        {:else}
          <div class="step-body center">
            <div class="done-ring"><Check size={32} strokeWidth={2.6} /></div>
            <h2>{t("You're All Set")}</h2>
            <p class="lede">
              {t('Your Vibarr account is configured and ready')}{totpVerified ? ` · ${t('2FA Active')}` : ''}.
            </p>

            {#if savedSettings}
              <div class="finish-pills">
                <span class="v-pill indigo">{t(desktopSelected ? 'Vibarr Desktop Mode' : 'Classic Interface Mode')}</span>
                <span class="v-pill indigo">{t(savedSettings.stack_mode === 'mixed' ? 'Mixed Use' : savedSettings.stack_mode === 'apps_only' ? '3rd-Party Apps Only' : 'Vibarr Only')}</span>
                {#if savedSettings.stack_mode !== 'apps_only'}
                  <span class="v-pill cyan">{t(savedSettings.download_mode === 'torrent' ? 'Torrents Only' : savedSettings.download_mode === 'both' ? 'Usenet & Torrents' : 'Usenet Only')}</span>
                {/if}
                {#if savedSettings.module_web_player}
                  <span class="v-pill emerald">{t('Web Player')}</span>
                {/if}
                {#if savedSettings.module_iptv}
                  <span class="v-pill emerald">{t('Live TV (IPTV)')}</span>
                {/if}
              </div>
            {/if}

            {#if cloudCaps?.fuse_mount_ready}
              <div class="oobe-cloud-card">
                <Cloud size={15} />
                <div>
                  <strong>{t('Cloud Drives Ready')}</strong>
                  <p>{t('Native HTTPS cloud storage (S3, Cloudflare R2, Backblaze B2, WebDAV) and FUSE cloud mounts are available.')}</p>
                </div>
              </div>
            {/if}

            {#if doctor}
              <div class="doc-list">
                {#if attentionChecks.length === 0}
                  <p class="doc-summary">{t('All checks passed.')}</p>
                {/if}
                {#each showAllChecks ? wizardChecks : attentionChecks as c}
                  <div class="doc-row">
                    <span><strong>{c.name}</strong> — {c.detail}</span>
                    <span class="v-pill" class:emerald={c.status === 'ok'} class:gold={c.status === 'warn'} class:coral={c.status === 'error'}>{t(c.status)}</span>
                  </div>
                {/each}
                {#if wizardChecks.length > attentionChecks.length}
                  <button type="button" class="v-btn-ghost doc-toggle" aria-expanded={showAllChecks} onclick={() => (showAllChecks = !showAllChecks)}>
                    {showAllChecks ? t('Hide passing checks') : t('Show all checks')}
                  </button>
                {/if}
              </div>
            {/if}

            <div class="step-actions center-act">
              <button type="button" class="v-btn lg-btn" disabled={finishing} onclick={finishSetup}>
                <Home size={16} /> {finishing ? t('Finalizing…') : (desktopSelected ? t('Launch Vibarr Desktop') : t('Go to Dashboard'))}
              </button>
            </div>
          </div>
        {/if}
      </div>
    </main>
  </div>
  </div>
</div>

<style>
  .setup-page {
    position: relative;
    min-height: 100vh;
    background: #0f1219;
    color: #e2e8f0;
    overflow: hidden;
  }
  .glass-card.wide { max-width: 900px; }
  .glass-card.letter { max-width: 920px; padding: 26px 32px; }
  .welcome-letter { gap: 11px; }
  .welcome-letter p { margin: 0; color: #cfdcf0; font-size: 0.9rem; line-height: 1.56; }
  .letter-sec-box {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    padding: 11px 14px;
    border-radius: 11px;
    background: rgba(99, 102, 241, 0.1);
    border: 1px solid rgba(129, 140, 248, 0.3);
    color: #c7d2fe;
  }
  .letter-sec-box :global(svg) { flex-shrink: 0; margin-top: 2px; color: #818cf8; }
  .letter-sec-box p { font-size: 0.84rem; line-height: 1.5; color: #dbeafe; }
  .letter-sec-box strong { color: #f8fafc; }
  .welcome-letter .letter-kicker {
    display: inline-flex; align-items: center; gap: 7px; align-self: flex-start;
    padding: 4px 10px; border-radius: 999px; font-size: 0.72rem; font-weight: 700; letter-spacing: 0.06em;
    text-transform: uppercase; color: #fda4af; background: rgba(244, 63, 94, 0.1); border: 1px solid rgba(244, 63, 94, 0.28);
  }
  .welcome-letter .letter-sign { margin-top: 2px; font-size: 0.98rem; font-weight: 700; font-style: italic; color: #a5b4fc; }
  .setup-layout {
    position: relative;
    z-index: 2;
    display: flex;
    min-height: 100vh;
  }

  /* Compact full-height Frosted Progress Rail — fits all 8 steps on normal laptop screens without scrolling */
  .setup-rail {
    width: 256px;
    flex-shrink: 0;
    position: sticky;
    top: 0;
    height: 100dvh;
    box-sizing: border-box;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    padding: 18px 18px 14px;
    background: rgba(11, 15, 25, 0.85);
    backdrop-filter: blur(24px) saturate(1.2);
    -webkit-backdrop-filter: blur(24px) saturate(1.2);
    border-right: 1px solid rgba(148, 163, 184, 0.06);
  }
  .rail-brand {
    display: flex;
    flex-direction: row;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px 11px;
    margin-bottom: 14px;
    padding-bottom: 12px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.08);
  }
  .rail-logo-ring {
    border-radius: 11px;
    flex-shrink: 0;
    filter: drop-shadow(0 4px 14px rgba(99, 102, 241, 0.3));
  }
  .rail-logo-ring img { width: 40px; height: 40px; border-radius: 11px; display: block; }
  .rail-brand-text { display: flex; flex-direction: column; align-items: flex-start; gap: 1px; }
  .rail-title { margin: 0; font-size: 1.08rem; font-weight: 700; color: #f8fafc; letter-spacing: 0.3px; line-height: 1.15; }
  .rail-sub { font-size: 0.68rem; font-weight: 500; letter-spacing: 1.4px; color: var(--dim); }
  .rail-lang {
    width: 100%;
    margin-top: 2px;
    padding: 4px 8px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1;
    font-size: 0.76rem;
    cursor: pointer;
  }

  .rail-steps {
    list-style: none;
    padding: 0;
    margin: 0;
    display: flex;
    flex-direction: column;
    gap: 3px;
    flex: 1;
    min-height: 0;
  }
  .rail-steps li {
    position: relative;
    display: flex;
    align-items: center;
    gap: 11px;
    padding: 7px 10px;
    border-radius: 10px;
    transition: background 0.2s ease;
  }
  /* Vertical connecting line stopping cleanly between 28px circle rims */
  .rail-steps li:not(.last)::after {
    content: '';
    position: absolute;
    z-index: 0;
    left: 23px;
    top: calc(50% + 15px);
    bottom: calc(-50% + 12px);
    width: 2px;
    border-radius: 1px;
    background: rgba(100, 125, 160, 0.28);
    pointer-events: none;
    transition: background 0.25s ease;
  }
  .rail-steps li.done:not(.last)::after {
    background: rgba(56, 189, 125, 0.55);
  }
  .rail-steps li.current {
    background: rgba(99, 102, 241, 0.1);
  }
  .step-circle {
    position: relative;
    z-index: 2;
    width: 28px;
    height: 28px;
    border-radius: 50%;
    display: grid;
    place-items: center;
    font-size: 0.78rem;
    font-weight: 700;
    flex-shrink: 0;
    border: 2px solid rgba(71, 85, 105, 0.5);
    color: var(--dim);
    background: #0d1324;
    transition: all 0.22s ease;
  }
  .rail-steps li.current .step-circle {
    border-color: #6366f1;
    background: #171d3a;
    color: #a5b4fc;
    box-shadow: 0 0 14px rgba(99, 102, 241, 0.25);
  }
  .rail-steps li.done .step-circle {
    border-color: transparent;
    background: linear-gradient(135deg, #22c55e 0%, #16a34a 100%);
    color: #ffffff;
    box-shadow: 0 0 12px rgba(34, 197, 94, 0.32);
  }
  .step-meta { display: flex; flex-direction: column; min-width: 0; }
  .step-meta strong { font-size: 0.84rem; color: #8da3c2; font-weight: 600; line-height: 1.2; }
  .rail-steps li.current .step-meta strong,
  .rail-steps li.done .step-meta strong { color: #f4f7fb; }
  .step-meta span { font-size: 0.71rem; color: #8197b6; margin-top: 1px; line-height: 1.2; }
  .rail-steps li.current .step-meta span { color: #9cb2d0; }

  .rail-foot {
    margin-top: 10px;
    padding-top: 10px;
    border-top: 1px solid rgba(186, 212, 245, 0.08);
    text-align: center;
    font-size: 0.71rem;
    color: #5f7596;
  }

  /* Centered Frosted Glass Card */
  .setup-main {
    flex: 1;
    display: grid;
    place-items: center;
    padding: 20px 28px;
    min-width: 0;
  }
  .glass-card {
    width: 100%;
    max-width: 540px;
    padding: 36px 32px;
    border-radius: 20px;
    background: rgba(15, 23, 42, 0.78);
    backdrop-filter: blur(20px) saturate(1.1);
    -webkit-backdrop-filter: blur(20px) saturate(1.1);
    border: 1px solid rgba(148, 163, 184, 0.08);
    box-shadow: 0 8px 40px rgba(0, 0, 0, 0.38);
  }
  .step-body { display: flex; flex-direction: column; gap: 18px; animation: vFadeRise 0.3s ease; }
  .step-body.center { text-align: center; align-items: center; }
  h2 { margin: 0; font-size: 1.56rem; font-weight: 800; letter-spacing: -0.02em; }
  .lede { margin: -8px 0 4px; color: #9ab0ce; font-size: 0.9rem; line-height: 1.5; }
  .s-field { display: flex; flex-direction: column; gap: 7px; }
  .s-hint { font-size: 0.78rem; color: #9ab0ce; line-height: 1.45; }
  .s-label { display: inline-flex; align-items: center; gap: 7px; font-size: 0.84rem; font-weight: 600; color: #dce7f5; }
  :global(.ic-gold) { color: #818cf8; flex-shrink: 0; }
  .pass-wrap { display: flex; gap: 8px; }
  .eye-btn { width: 42px; height: 41px; padding: 0; flex-shrink: 0; }
  .err-banner { background: rgba(235, 87, 87, 0.15); border: 1px solid var(--coral); color: #ffb4b4; padding: 10px 14px; border-radius: 10px; font-size: 0.85rem; margin-bottom: 14px; }

  .qr-plate {
    display: flex; gap: 18px; align-items: center; flex-wrap: wrap;
    padding: 16px; border-radius: 14px;
    background: rgba(6, 15, 29, 0.72); border: 1px solid rgba(186, 212, 245, 0.1);
  }
  .qr-img { width: 150px; height: 150px; border-radius: 10px; background: #fff; padding: 6px; border: 2px solid var(--stroke-gold); }
  .qr-right { display: flex; flex-direction: column; gap: 8px; flex: 1; min-width: 170px; }
  .qr-kicker { font-size: 0.74rem; color: #8da3c2; text-transform: uppercase; letter-spacing: 0.08em; font-weight: 700; }
  .qr-secret { color: var(--gold); font-size: 0.85rem; word-break: break-all; font-weight: 700; }
  .sm-copy { height: 34px; align-self: flex-start; font-size: 0.8rem; }

  .auth-cards { display: flex; flex-direction: column; gap: 10px; }
  .auth-tile { padding: 15px 18px; gap: 6px; }
  .auth-tile-top { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 6px 10px; width: 100%; }
  .auth-tile p { margin: 0; font-size: 0.82rem; color: #9cb2d0; line-height: 1.45; }

  .rec-panel {
    padding: 18px;
    border-radius: 14px;
    background: rgba(6, 15, 29, 0.65);
    border: 1px solid rgba(186, 212, 245, 0.1);
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .rec-reset-opt { display: flex; flex-direction: column; gap: 10px; }
  .rec-reset-toggle {
    display: flex; align-items: flex-start; gap: 10px; padding: 11px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(148, 163, 184, 0.22); cursor: pointer;
  }
  .rec-reset-toggle input { width: 17px; height: 17px; margin-top: 2px; flex-shrink: 0; }
  .rec-reset-copy { display: flex; flex-direction: column; gap: 5px; }
  .rec-reset-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.85rem; color: #f8fafc; }
  .rec-reset-desc { font-size: 0.8rem; color: #b7c8e0; line-height: 1.5; }
  .rec-reset-danger {
    display: flex; align-items: flex-start; gap: 10px; padding: 11px 13px; border-radius: 10px;
    background: rgba(239, 68, 68, 0.13); border: 1px solid rgba(248, 113, 113, 0.42);
    color: #fecaca; font-size: 0.81rem; line-height: 1.5;
  }
  .rec-reset-danger :global(svg) { flex-shrink: 0; margin-top: 2px; color: #f87171; }
  .rec-reset-danger p { margin: 0; }
  .rec-reset-danger strong { color: #fee2e2; }
  .rec-file { font-family: ui-monospace, monospace; color: var(--gold); overflow-wrap: anywhere; }
  .rec-plate {
    padding: 16px;
    border-radius: 11px;
    background: #050c18;
    border: 1px solid rgba(229, 185, 85, 0.25);
    text-align: center;
  }
  .rec-plate code {
    font-size: 1.08rem;
    letter-spacing: 0.06em;
    color: var(--gold);
    font-weight: 700;
    overflow-wrap: anywhere;
  }
  .rec-plate code.hint { font-family: inherit; font-size: 0.86rem; letter-spacing: 0; font-weight: 500; color: #8da3c2; }
  .err-box { background: rgba(235, 87, 87, 0.15); border: 1px solid var(--coral); color: #ffb4b4; padding: 10px 14px; border-radius: 10px; font-size: 0.85rem; }
  .rec-bar { display: flex; align-items: center; justify-content: center; gap: 14px; flex-wrap: wrap; }
  .copy-emerald {
    display: inline-flex; align-items: center; gap: 7px;
    height: 36px; padding: 0 15px; border-radius: 9px; border: 1px solid rgba(229, 185, 85, 0.4);
    background: rgba(229, 185, 85, 0.14); color: var(--gold); font-size: 0.84rem; font-weight: 700; cursor: pointer;
    transition: all 0.16s ease;
  }
  .copy-emerald.copied { background: var(--emerald); border-color: var(--emerald); color: #05160e; }
  .rec-once { display: inline-flex; align-items: center; gap: 6px; font-size: 0.8rem; color: #f87171; font-weight: 600; }

  .done-ring {
    width: 68px; height: 68px; border-radius: 50%; display: grid; place-items: center;
    background: linear-gradient(135deg, #38bd7d 0%, #279962 100%);
    color: #fff;
    box-shadow: 0 0 0 8px rgba(56, 189, 125, 0.14), 0 0 28px rgba(56, 189, 125, 0.4);
  }
  .doc-summary { margin: 0; text-align: center; }
  .doc-toggle { align-self: center; }
  .doc-list { width: 100%; display: flex; flex-direction: column; gap: 8px; text-align: left; }
  .finish-pills { display: flex; flex-wrap: wrap; justify-content: center; gap: 7px; margin: 4px 0 8px; }
  .doc-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 10px 13px; border-radius: 10px; background: rgba(6, 15, 29, 0.72);
    border: 1px solid rgba(186, 212, 245, 0.08); font-size: 0.82rem; color: #cfdcf0;
  }

  .step-actions { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-top: 6px; width: 100%; }
  .step-actions.end { justify-content: flex-end; }
  .step-actions.center-act { justify-content: center; margin-top: 10px; }
  .lg-btn { height: 44px; padding: 0 24px; font-size: 0.92rem; }

  .mobile-step-pill, .mobile-progress-track { display: none; }

  @media (max-width: 820px) {
    .setup-layout { flex-direction: column; min-height: 100dvh; }
    .setup-rail {
      width: 100%;
      position: static;
      height: auto;
      overflow: visible;
      box-sizing: border-box;
      padding: 10px 14px 10px;
      border-right: none;
      border-bottom: 1px solid rgba(186, 212, 245, 0.08);
    }
    .rail-brand {
      flex-direction: row;
      align-items: center;
      gap: 10px;
      margin-bottom: 8px;
      padding-bottom: 0;
      border-bottom: none;
      flex-wrap: wrap;
    }
    .rail-logo-ring img { width: 32px; height: 32px; border-radius: 9px; }
    .rail-brand-text { align-items: flex-start; }
    .rail-title { font-size: 0.98rem; margin: 0; }
    .rail-sub { font-size: 0.62rem; }
    .rail-lang { width: auto; margin: 0 0 0 auto; padding: 3px 4px; font-size: 0.72rem; min-height: 40px; }
    .rail-lang + .mobile-step-pill { display: block; margin-left: 0; min-width: 0; overflow: hidden; text-overflow: ellipsis; }
    .mobile-step-pill {
      display: inline-flex;
      align-items: center;
      margin-left: auto;
      padding: 4px 10px;
      border-radius: 999px;
      font-size: 0.72rem;
      font-weight: 700;
      color: #c7d2fe;
      background: rgba(99, 102, 241, 0.18);
      border: 1px solid rgba(129, 140, 248, 0.35);
      white-space: nowrap;
    }
    .mobile-progress-track {
      display: block;
      width: 100%;
      height: 3px;
      border-radius: 999px;
      background: rgba(148, 163, 184, 0.16);
      overflow: hidden;
    }
    .mobile-progress-fill {
      height: 100%;
      border-radius: 999px;
      background: linear-gradient(90deg, #6366f1 0%, #38bdf8 100%);
      transition: width 0.25s ease;
    }
    .rail-steps, .rail-foot { display: none; }
    .setup-main {
      padding: 12px 12px 24px;
      place-items: start center;
      grid-template-columns: minmax(0, 1fr);
    }
    .glass-card, .glass-card.letter, .glass-card.wide {
      padding: 18px 16px;
      border-radius: 14px;
      box-sizing: border-box;
    }
    h2 { font-size: 1.28rem; overflow-wrap: anywhere; hyphens: auto; }
    .step-actions .v-btn { white-space: normal; height: auto; min-height: 40px; padding-block: 8px; text-align: center; }
    .welcome-letter { gap: 10px; }
    .welcome-letter p { font-size: 0.86rem; line-height: 1.52; }
    .letter-sec-box { padding: 10px 11px; gap: 8px; }
    .letter-sec-box p { font-size: 0.8rem; line-height: 1.46; }
    .oobe-mode-grid { grid-template-columns: 1fr; }
    .step-actions { flex-wrap: wrap; }
    .copy-emerald, .sm-copy { height: auto; min-height: 40px; }
  }

  /* Setup Step 0: Live non-clickable Desktop Mode OOBE Preview & OS Setup Window */
  .setup-page.desktop-preview-mode {
    display: grid;
    place-items: center;
    padding: 46px 18px 74px;
  }
  .oobe-dt-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1;
    pointer-events: none;
    user-select: none;
    background:
      radial-gradient(circle at 18% 18%, rgba(99, 102, 241, 0.34), transparent 46%),
      radial-gradient(circle at 82% 24%, rgba(56, 189, 248, 0.24), transparent 44%),
      linear-gradient(145deg, #070c18 0%, #0d152a 52%, #091020 100%);
  }
  .oobe-dt-topbar {
    position: fixed;
    top: 0;
    left: 0;
    right: 0;
    box-sizing: border-box;
    height: 38px;
    padding: 0 12px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    background: rgba(8, 13, 26, 0.88);
    border-bottom: 1px solid rgba(129, 140, 248, 0.28);
    opacity: 0.85;
  }
  .oobe-dt-pills { display: flex; align-items: center; gap: 6px; }
  .oobe-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 24px;
    padding: 0 8px;
    border-radius: 7px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(148, 163, 184, 0.2);
    color: #cbd5e1;
    font-size: 0.72rem;
    font-weight: 600;
  }
  .oobe-pill.accent { background: rgba(99, 102, 241, 0.3); border-color: rgba(129, 140, 248, 0.5); color: #fff; }
  .oobe-pill.emerald { background: rgba(16, 185, 129, 0.18); border-color: rgba(52, 211, 153, 0.4); color: #6ee7b7; }
  .oobe-dt-dock {
    position: fixed;
    bottom: 14px;
    left: 50%;
    transform: translateX(-50%);
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 14px;
    border-radius: 18px;
    background: rgba(11, 18, 34, 0.86);
    border: 1px solid rgba(129, 140, 248, 0.32);
    box-shadow: 0 16px 40px rgba(0, 0, 0, 0.55);
    opacity: 0.82;
  }
  .oobe-dock-ic {
    width: 38px;
    height: 38px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(148, 163, 184, 0.2);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
  }
  .oobe-dock-ic.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.42), rgba(56, 189, 248, 0.28));
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }
  .setup-shell-frame { position: relative; z-index: 2; width: 100%; }
  .setup-shell-frame.os-window {
    width: min(1440px, calc(100vw - 48px));
    max-height: calc(100dvh - 116px);
    overflow: hidden;
    display: flex;
    flex-direction: column;
    border-radius: 18px;
    border: 1px solid rgba(129, 140, 248, 0.42);
    background: rgba(10, 16, 30, 0.94);
    box-shadow: 0 32px 90px rgba(0, 0, 0, 0.74);
  }
  .setup-shell-frame.os-window .setup-layout {
    min-height: 0;
    flex: 1;
    overflow: hidden;
  }
  .setup-shell-frame.os-window .setup-rail {
    width: 222px;
    position: static;
    height: auto;
    flex-shrink: 0;
    padding: 14px 12px 12px;
    overflow-y: auto;
    justify-content: space-between;
  }
  .setup-shell-frame.os-window .rail-brand {
    flex-direction: row;
    align-items: center;
    justify-content: flex-start;
    gap: 10px;
    margin-bottom: 12px;
    padding-bottom: 10px;
    text-align: left;
    flex-wrap: wrap;
  }
  .setup-shell-frame.os-window .rail-lang { margin-top: 0; max-width: 100%; }
  .setup-shell-frame.os-window .rail-logo-ring {
    width: 40px;
    height: 40px;
    padding: 3px;
    margin: 0;
    flex-shrink: 0;
  }
  .setup-shell-frame.os-window .rail-logo-ring img {
    width: 36px;
    height: 36px;
    border-radius: 10px;
  }
  .setup-shell-frame.os-window .rail-brand-text {
    align-items: flex-start;
    gap: 1px;
  }
  .setup-shell-frame.os-window .rail-title {
    font-size: 1.05rem;
    margin: 0;
  }
  .setup-shell-frame.os-window .rail-steps {
    gap: 2px;
  }
  .setup-shell-frame.os-window .rail-steps li {
    padding: 7px 10px;
    gap: 10px;
  }
  .setup-shell-frame.os-window .rail-steps li:not(.last)::after {
    left: 23px;
    top: calc(50% + 15px);
    bottom: calc(-50% + 13px);
  }
  .setup-shell-frame.os-window .step-circle {
    width: 28px;
    height: 28px;
    font-size: 0.78rem;
  }
  .setup-shell-frame.os-window .step-meta strong {
    font-size: 0.82rem;
  }
  .setup-shell-frame.os-window .step-meta span {
    font-size: 0.7rem;
  }
  .setup-shell-frame.os-window .rail-foot {
    margin-top: 10px;
    padding-top: 8px;
    font-size: 0.68rem;
  }
  .setup-shell-frame.os-window .setup-main {
    min-height: 0;
    min-width: 0;
    overflow-y: auto;
    overflow-x: hidden;
    align-items: flex-start;
    padding: 16px 20px 20px;
  }
  .setup-shell-frame.os-window .glass-card {
    max-width: 100%;
    padding: 20px 24px;
    box-sizing: border-box;
  }
  .setup-shell-frame.os-window .glass-card.wide {
    max-width: 100%;
    padding: 18px 22px;
  }
  .oobe-win-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 9px 14px;
    background: rgba(8, 13, 26, 0.96);
    border-bottom: 1px solid rgba(129, 140, 248, 0.24);
  }
  .oobe-win-dots { display: flex; gap: 6px; }
  .oobe-win-dots span { width: 10px; height: 10px; border-radius: 50%; display: block; }
  .dot-indigo { background: #818cf8; }
  .dot-cyan { background: #38bdf8; }
  .dot-emerald { background: #34d399; }
  .oobe-win-title {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.76rem;
    font-weight: 700;
    color: #cbd5e1;
  }
  .oobe-win-back {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 4px 10px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.26);
    background: rgba(15, 23, 42, 0.8);
    color: #e2e8f0;
    font-size: 0.72rem;
    font-weight: 600;
    cursor: pointer;
  }
  .oobe-win-back:hover { border-color: #818cf8; color: #fff; }

  .oobe-mode-box {
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding: 14px;
    border-radius: 13px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px solid rgba(129, 140, 248, 0.28);
  }
  .oobe-mode-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .oobe-tile {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 12px;
    text-align: left;
  }
  .oobe-tile-head { display: flex; align-items: center; gap: 7px; color: #f8fafc; font-size: 0.88rem; flex-wrap: wrap; }
  .oobe-tile p { margin: 0; font-size: 0.77rem; color: #94a3b8; line-height: 1.4; }
  .oobe-lock-opt {
    display: flex;
    align-items: flex-start;
    gap: 9px;
    padding: 9px 10px;
    border-radius: 9px;
    background: rgba(245, 158, 11, 0.09);
    border: 1px solid rgba(251, 191, 36, 0.28);
    color: #fde68a;
    font-size: 0.75rem;
    line-height: 1.4;
    cursor: pointer;
  }
  .oobe-env-note {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 11px;
    border-radius: 10px;
    background: rgba(99, 102, 241, 0.12);
    border: 1px solid rgba(129, 140, 248, 0.3);
    color: #c7d2fe;
    font-size: 0.78rem;
  }
  .oobe-cloud-card {
    width: 100%;
    display: flex;
    align-items: flex-start;
    gap: 10px;
    padding: 11px 13px;
    border-radius: 11px;
    text-align: left;
    background: rgba(16, 185, 129, 0.12);
    border: 1px solid rgba(52, 211, 153, 0.3);
    color: #a7f3d0;
    font-size: 0.78rem;
  }
  .oobe-cloud-card strong { display: block; margin-bottom: 2px; font-size: 0.82rem; }
  .oobe-cloud-card p { margin: 0; line-height: 1.45; }
</style>
