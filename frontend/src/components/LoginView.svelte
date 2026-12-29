<script>
  import { onMount } from 'svelte';
  import { RotateCcw, Heart, Clock, Users } from '@lucide/svelte';
  import RotatingBackdrop from './RotatingBackdrop.svelte';
  import PasskeySignIn from './PasskeySignIn.svelte';
  import SupporterModal from './SupporterModal.svelte';
  import HouseholdSwitcherModal from './HouseholdSwitcherModal.svelte';
  import { session } from '../lib/stores/workspace.svelte.js';
  import { t, LANGUAGES, getLang, setLang } from '../lib/i18n.svelte.js';

  let { devResetEnabled = false, onSignedIn, onNotice = null } = $props();

  let username = $state('');
  let password = $state('');
  let loginOtp = $state('');
  let needs2FA = $state(false);
  let submitting = $state(false);
  let authError = $state('');

  // Hard-expired login renewal state (HTTP 403 code === "account_expired")
  let expiredState = $state(null);
  let supporterOpen = $state(false);

  // Household Quick-Switch state on enrolled browsers
  let householdEnrolled = $state(false);
  let switcherOpen = $state(false);

  // Dev Reset state
  let confirmReset = $state(false);
  let resetting = $state(false);

  function clearSecrets() {
    password = '';
    loginOtp = '';
    needs2FA = false;
    expiredState = null;
  }

  async function checkHouseholdEnrollment() {
    try {
      const res = await fetch('/api/v1/auth/household/profiles', { cache: 'no-store' });
      if (res.ok) {
        const d = await res.json().catch(() => ({}));
        householdEnrolled = Boolean(d?.enrolled);
      }
    } catch {}
  }

  onMount(() => {
    checkHouseholdEnrollment();
  });

  async function handleLogin(e) {
    e.preventDefault();
    if (submitting) return;
    authError = '';
    expiredState = null;
    submitting = true;
    try {
      if (session.signOutPending) {
        await session.logout();
      }
      const res = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          username: username.trim(),
          password,
          totp_code: loginOtp.trim(),
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        const recovered = Boolean(data?.recovered_with_key);
        clearSecrets();
        await onSignedIn?.({ recoveredWithKey: recovered });
        return;
      }
      if (res.status === 403 && (data?.code === 'account_expired' || data?.account_expired)) {
        expiredState = {
          username: username.trim(),
          password,
          detail: data?.detail || 'Your access has expired.',
          supporter: data?.supporter || null,
        };
        supporterOpen = true;
        return;
      }
      if (data?.requires_2fa || data?.code === 'totp_required') {
        needs2FA = true;
      }
      authError = data?.detail || data?.error || 'Invalid credentials';
    } catch {
      authError = 'Cannot reach the Vibarr server.';
    } finally {
      submitting = false;
    }
  }

  async function handleDevReset() {
    if (!confirmReset) {
      confirmReset = true;
      setTimeout(() => { confirmReset = false; }, 5000);
      return;
    }
    resetting = true;
    authError = '';
    try {
      const res = await session.devReset();
      if (!res.ok) {
        authError = res.error;
        return;
      }
      confirmReset = false;
      username = '';
      clearSecrets();
      window.location.hash = '#home';
      await onSignedIn?.({ recoveredWithKey: false });
    } finally {
      resetting = false;
    }
  }
</script>

<main class="auth-page">
  <RotatingBackdrop />
  <form class="login-glass" onsubmit={handleLogin}>
    <div class="auth-lang-bar">
      <select
        id="login-interface-lang"
        name="login_interface_lang"
        class="auth-lang-select"
        aria-label={t('Interface Language')}
        title={t('Interface Language')}
        value={getLang()}
        onchange={(e) => setLang(e.currentTarget.value)}
        data-no-i18n
      >
        {#each LANGUAGES as l (l.code)}
          <option value={l.code}>{l.flag} {l.name}</option>
        {/each}
      </select>
    </div>
    <div class="login-brand">
      <div class="logo-ring"><img src="./logo/256.png" alt="" /></div>
      <h1>Vibarr</h1>
      <p>{t('Sign in to your Command Center')}</p>
    </div>

    <div class="err-live" role="alert">
      {#if authError}
        <div class="err-box">{t(authError)}</div>
      {/if}
    </div>

    {#if expiredState}
      <div class="exp-box" role="alert">
        <div class="exp-head">
          <Clock size={15} />
          <strong>{t('Account Access Expired')}</strong>
        </div>
        <p>{t(expiredState.detail)}</p>
        <button
          type="button"
          class="v-btn auth-wide-btn exp-renew-btn"
          onclick={() => (supporterOpen = true)}
        >
          <Heart size={14} />
          <span>{t('Renew / Support Access & Notify Owner')}</span>
        </button>
      </div>
    {/if}

    <label class="f-col">
      <span>{t('Username')}</span>
      <input
        id="app-input-1"
        name="app_input_1"
        class="v-input"
        type="text"
        bind:value={username}
        required
        minlength="3"
        placeholder="admin"
        autocomplete="username"
      />
    </label>

    <label class="f-col">
      <span>{t('Password')}</span>
      <input
        id="app-input-2"
        name="app_input_2"
        class="v-input"
        type="password"
        bind:value={password}
        required
        placeholder="••••••••"
        autocomplete="current-password"
      />
    </label>

    {#if needs2FA}
      <label class="f-col">
        <span>{t('Authenticator code or recovery key')}</span>
        <input
          id="app-input-3"
          name="app_input_3"
          class="v-input tnum"
          type="text"
          maxlength="120"
          autocomplete="one-time-code"
          autocapitalize="none"
          spellcheck="false"
          bind:value={loginOtp}
          required
        />
      </label>
    {/if}

    <button type="submit" class="v-btn auth-wide-btn auth-submit" disabled={submitting}>
      {submitting ? t('Signing In…') : t('Sign In')}
    </button>

    <PasskeySignIn
      onSignedIn={async () => { clearSecrets(); await onSignedIn?.({ recoveredWithKey: false }); }}
      onError={(msg) => (authError = msg)}
    />

    {#if householdEnrolled}
      <button
        type="button"
        class="v-btn-ghost auth-wide-btn hh-switch-btn"
        onclick={() => (switcherOpen = true)}
      >
        <Users size={15} />
        <span>{t('Switch Profile')}</span>
      </button>
    {/if}

    {#if devResetEnabled}
      <div class="dev-reset-box">
        <button type="button" class="auth-wide-btn dev-reset-btn" class:armed={confirmReset} onclick={handleDevReset} disabled={resetting}>
          <RotateCcw size={14} />
          {#if resetting}
            {t('Wiping Data…')}
          {:else if confirmReset}
            {t('Click Again to Confirm Wipe & Restart Setup')}
          {:else}
            {t('Reset Data (Testing)')}
          {/if}
        </button>
      </div>
    {/if}
  </form>
</main>

<SupporterModal
  open={supporterOpen}
  initialSupporter={expiredState?.supporter || null}
  expiredCredentials={expiredState ? { username: expiredState.username, password: expiredState.password } : null}
  onClose={() => (supporterOpen = false)}
  {onNotice}
/>

<HouseholdSwitcherModal
  open={switcherOpen}
  currentUser={null}
  isOwner={false}
  onSwitched={async () => { clearSecrets(); await onSignedIn?.({ recoveredWithKey: false }); }}
  onClose={() => (switcherOpen = false)}
  {onNotice}
/>

<style>
  .auth-page {
    position: relative;
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: 24px;
    background: #0f1219;
    overflow: hidden;
  }
  .login-glass {
    position: relative;
    z-index: 2;
    width: 100%;
    max-width: 420px;
    padding: 36px 32px;
    border-radius: 20px;
    background: rgba(15, 23, 42, 0.78);
    backdrop-filter: blur(20px) saturate(1.1);
    -webkit-backdrop-filter: blur(20px) saturate(1.1);
    border: 1px solid rgba(148, 163, 184, 0.08);
    box-shadow: 0 8px 40px rgba(0, 0, 0, 0.42);
    color: #e2e8f0;
    display: flex;
    flex-direction: column;
    gap: 15px;
  }
  .login-brand {
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 6px;
    margin-bottom: 6px;
  }
  .auth-lang-bar {
    display: flex;
    justify-content: flex-end;
    margin: -14px -8px -12px;
  }
  .auth-lang-select {
    height: 28px;
    max-width: 152px;
    padding: 0 8px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.75);
    color: #cbd5e1;
    font-size: 0.76rem;
    font-weight: 600;
    cursor: pointer;
    transition: border-color 0.15s ease, color 0.15s ease;
  }
  .auth-lang-select:hover,
  .auth-lang-select:focus-visible {
    border-color: rgba(129, 140, 248, 0.55);
    color: #f8fafc;
    outline: none;
  }
  @media (pointer: coarse) {
    .auth-lang-select {
      height: 40px;
      max-width: 190px;
    }
  }
  .login-brand h1 {
    margin: 4px 0 0;
    font-size: 1.5rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .login-brand p {
    margin: 0;
    font-size: 0.86rem;
    color: #94a3b8;
  }
  .logo-ring img {
    width: 54px;
    height: 54px;
    border-radius: 14px;
    display: block;
    filter: drop-shadow(0 4px 14px rgba(99, 102, 241, 0.3));
  }
  .f-col {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 0.84rem;
    font-weight: 600;
    color: #cbd5e1;
  }
  .err-live:empty {
    display: none;
  }
  .err-box {
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid #ef4444;
    color: #fca5a5;
    padding: 10px 12px;
    border-radius: 9px;
    font-size: 0.85rem;
  }
  .exp-box {
    display: flex;
    flex-direction: column;
    gap: 9px;
    padding: 12px 13px;
    border-radius: 11px;
    background: rgba(245, 158, 11, 0.13);
    border: 1px solid rgba(251, 191, 36, 0.45);
    color: #fde68a;
    font-size: 0.83rem;
  }
  .exp-head {
    display: flex;
    align-items: center;
    gap: 7px;
    color: #fef3c7;
  }
  .exp-box p {
    margin: 0;
    line-height: 1.45;
  }
  .auth-wide-btn {
    width: 100%;
    height: auto;
    min-height: 40px;
    padding-top: 8px;
    padding-bottom: 8px;
    white-space: normal;
    text-align: center;
    line-height: 1.25;
    overflow-wrap: anywhere;
  }
  .auth-submit {
    margin-top: 4px;
    min-height: 42px;
  }
  .exp-renew-btn {
    font-size: 0.81rem;
  }
  .hh-switch-btn {
    border-color: rgba(129, 140, 248, 0.35);
    color: #c7d2fe;
  }
  .dev-reset-box {
    margin-top: 6px;
    padding-top: 12px;
    border-top: 1px solid rgba(148, 163, 184, 0.1);
  }
  .dev-reset-btn {
    padding-left: 12px;
    padding-right: 12px;
    border-radius: 9px;
    border: 1px dashed rgba(239, 68, 68, 0.45);
    background: rgba(239, 68, 68, 0.07);
    color: #fca5a5;
    font-size: 0.8rem;
    font-weight: 600;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 7px;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .dev-reset-btn:hover {
    background: rgba(239, 68, 68, 0.16);
    color: #ef4444;
    border-style: solid;
  }
  .dev-reset-btn.armed {
    background: #ef4444;
    color: #fff;
    border-color: #ef4444;
    border-style: solid;
  }
  @media (max-width: 480px) {
    .login-glass {
      padding: 28px 20px;
    }
  }
</style>
