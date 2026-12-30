<script module>
  const prompt = $state({ held: false });

  /** Hold back the "signed out" dialog while another sign-in screen (the desktop lock) owns the page. */
  export function holdSignInPrompt(on) {
    prompt.held = Boolean(on);
  }

  /** True when the account that signed in is the one this page was built for, with the same role and limits. */
  export function sameAccount(before, now) {
    if (!before?.id || !now?.id || before.id !== now.id) return false;
    return (
      String(before.role ?? '') === String(now.role ?? '') &&
      String(before.max_rating ?? '') === String(now.max_rating ?? '') &&
      Boolean(before.can_stream_ondemand) === Boolean(now.can_stream_ondemand) &&
      Boolean(before.can_download) === Boolean(now.can_download)
    );
  }
</script>

<script>
  import { tick, untrack } from 'svelte';
  import { WifiOff, RefreshCw, CheckCircle2, LogIn, Sparkles } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { connection } from '../lib/connection.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';
  import { ui } from '../lib/stores/ui.svelte.js';
  import { refreshAuth, forgetAccount } from '../lib/stores/bootstrap.js';

  // A blip shorter than this (a quick server restart) does not flash a warning.
  const SHOW_AFTER_MS = 1500;

  let showOffline = $state(false);
  let showBack = $state(false);
  /** @type {ReturnType<typeof setTimeout> | undefined} */
  let offlineTimer;
  /** @type {ReturnType<typeof setTimeout> | undefined} */
  let backTimer;

  $effect(() => {
    if (!connection.online) {
      clearTimeout(backTimer);
      showBack = false;
      offlineTimer = setTimeout(() => { showOffline = true; }, SHOW_AFTER_MS);
      return () => clearTimeout(offlineTimer);
    }
    if (showOffline) {
      showOffline = false;
      showBack = true;
      backTimer = setTimeout(() => { showBack = false; }, 3000);
    }
  });

  const signedOut = $derived(connection.signedOut && session.authenticated && !prompt.held);

  let username = $state('');
  let password = $state('');
  let otp = $state('');
  let needsOtp = $state(false);
  let busy = $state(false);
  let error = $state('');

  function resetForm() {
    username = '';
    password = '';
    otp = '';
    needsOtp = false;
    error = '';
  }

  $effect(() => {
    if (!signedOut) {
      untrack(() => resetForm());
      return;
    }
    untrack(() => {
      username = session.user?.username || '';
      const field = username ? 'cs-signin-password' : 'cs-signin-username';
      tick().then(() => document.getElementById(field)?.focus());
    });
  });

  async function signIn(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    const before = session.user;
    try {
      const res = await session.login({ username, password, totp_code: otp.trim() });
      if (!res.ok) {
        if (res.requires2FA) needsOtp = true;
        error = t(res.error || 'Invalid credentials');
        return;
      }
      password = '';
      otp = '';
      needsOtp = false;
      const st = await fetch('/api/v1/auth/status', { cache: 'no-store' }).then((r) => r.json()).catch(() => null);
      if (sameAccount(before, st?.user)) {
        connection.signedIn();
        if (res.recoveredWithKey) {
          ui.notice = t('Signed in with your one-time recovery key. Two-factor authentication has been turned off — re-enable it under System → 2FA & Privacy.');
        }
      } else {
        // Another account, or new rights for this one: nothing from the old page may stay on screen.
        window.location.reload();
      }
    } finally {
      busy = false;
    }
  }

  function toSignInPage() {
    resetForm();
    forgetAccount();
    connection.resetSession();
    refreshAuth();
  }
</script>

{#if signedOut}
  <div class="cs-scrim">
    <div class="cs-dialog v-card" role="dialog" aria-modal="true" aria-labelledby="cs-signin-title">
    <form class="cs-form" onsubmit={signIn}>
      <h2 id="cs-signin-title"><LogIn size={18} /> {t('You were signed out')}</h2>
      <p>{t('Sign in again to carry on. This page stays open, so nothing you typed is lost.')}</p>
      <label class="cs-field"><span>{t('Username')}</span>
        <input id="cs-signin-username" name="cs_signin_username" class="v-input" type="text" autocomplete="username" bind:value={username} required />
      </label>
      <label class="cs-field"><span>{t('Password')}</span>
        <input id="cs-signin-password" name="cs_signin_password" class="v-input" type="password" autocomplete="current-password" bind:value={password} required />
      </label>
      {#if needsOtp}
        <label class="cs-field"><span>{t('Authenticator code or recovery key')}</span>
          <input id="cs-signin-otp" name="cs_signin_otp" class="v-input tnum" type="text" maxlength="120" autocomplete="one-time-code" autocapitalize="none" spellcheck="false" bind:value={otp} required />
        </label>
      {/if}
      {#if error}<p class="cs-err" role="alert">{error}</p>{/if}
      <div class="cs-acts">
        <button type="button" class="v-btn-ghost" onclick={toSignInPage}>{t('Go to the sign-in page')}</button>
        <button type="submit" class="v-btn" disabled={busy}>{busy ? t('Signing in…') : t('Sign In')}</button>
      </div>
    </form>
    </div>
  </div>
{/if}

{#if showOffline && !connection.online}
  <div class="cs-bar warn" role="status" aria-live="polite">
    <WifiOff size={16} />
    <span>{t('Cannot reach the Vibarr server. Reconnecting…')}</span>
    <button type="button" class="cs-btn" onclick={() => connection.retryNow()}><RefreshCw size={13} /> {t('Try now')}</button>
  </div>
{:else if connection.updateReady}
  <div class="cs-bar info" role="status" aria-live="polite">
    <Sparkles size={16} />
    <span>{t('Vibarr was updated. Reload to use the new version.')}</span>
    <button type="button" class="cs-btn" onclick={() => window.location.reload()}><RefreshCw size={13} /> {t('Reload')}</button>
  </div>
{:else if showBack}
  <div class="cs-bar ok" role="status" aria-live="polite">
    <CheckCircle2 size={16} />
    <span>{t('Connected again.')}</span>
  </div>
{/if}

<style>
  .cs-form { display: contents; }
  .cs-bar {
    position: fixed;
    bottom: calc(20px + env(safe-area-inset-bottom, 0px));
    left: 50%;
    transform: translateX(-50%);
    z-index: 1000;
    display: flex;
    align-items: center;
    gap: 10px;
    max-width: calc(100vw - 24px);
    padding: 8px 10px 8px 14px;
    border-radius: 999px;
    font-size: 13px;
    color: var(--text);
    background: rgba(17, 24, 39, 0.96);
    border: 1px solid var(--stroke-strong);
    box-shadow: 0 10px 30px rgba(0, 0, 0, 0.45);
  }
  .cs-bar.warn { border-color: rgba(245, 158, 11, 0.55); }
  .cs-bar.warn :global(svg) { color: var(--gold-text); flex: none; }
  .cs-bar.info { border-color: var(--stroke-gold); }
  .cs-bar.info :global(svg) { color: var(--indigo-text); flex: none; }
  .cs-bar.ok { border-color: rgba(34, 197, 94, 0.5); padding-right: 14px; }
  .cs-bar.ok :global(svg) { color: #4ade80; flex: none; }
  .cs-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    flex: none;
    padding: 4px 10px;
    border-radius: 999px;
    border: 1px solid var(--stroke-strong);
    background: var(--indigo-soft);
    color: var(--indigo-text);
    font: inherit;
    font-size: 12px;
    cursor: pointer;
  }
  .cs-btn:hover { background: rgba(99, 102, 241, 0.22); }
  .cs-scrim {
    position: fixed;
    inset: 0;
    z-index: 1001;
    display: grid;
    place-items: center;
    padding: 16px;
    background: rgba(2, 6, 23, 0.6);
    backdrop-filter: blur(3px);
  }
  .cs-dialog {
    width: min(400px, 100%);
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 22px;
    background: var(--surface-solid);
  }
  .cs-dialog h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
    font-size: 17px;
  }
  .cs-dialog p { margin: 0; color: var(--muted); font-size: 13px; line-height: 1.45; }
  .cs-field { display: flex; flex-direction: column; gap: 5px; font-size: 12px; color: var(--muted); }
  .cs-err { color: #fca5a5 !important; }
  .cs-acts { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 8px; margin-top: 4px; }
  @media (max-width: 600px) {
    .cs-bar {
      bottom: calc(76px + env(safe-area-inset-bottom, 0px));
      left: 12px;
      right: 12px;
      transform: none;
      max-width: none;
      border-radius: 14px;
    }
  }
</style>
