<script>
  import { onMount } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { Lock, LogOut } from '@lucide/svelte';

  let {
    username = 'admin',
    reason = '',
    onUnlock,
    onSignOut,
  } = $props();

  let password = $state('');
  let otp = $state('');
  let needs2FA = $state(false);
  let busy = $state(false);
  let err = $state('');
  let recovered = $state(false);
  let passwordEl = $state(null);
  let continueEl = $state(null);

  onMount(() => {
    passwordEl?.focus();
  });

  $effect(() => {
    if (recovered) continueEl?.focus();
  });

  async function handleUnlock(e) {
    e.preventDefault();
    if (!password || busy) return;
    busy = true;
    err = '';
    try {
      const res = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password, totp_code: otp }),
      });
      if (res.ok) {
        const data = await res.json().catch(() => ({}));
        password = '';
        otp = '';
        needs2FA = false;
        // The recovery key works once and turns two-factor off, so say so before the desktop opens.
        if (data?.recovered_with_key) {
          recovered = true;
          return;
        }
        onUnlock?.();
        return;
      }
      const d = await res.json().catch(() => ({}));
      if (d.code === 'totp_required' || /2fa|authenticator|totp/i.test(d.detail || '')) {
        needs2FA = true;
      }
      err = d.detail || t('Incorrect password.');
    } catch {
      err = t('Network error. Please try again.');
    } finally {
      busy = false;
    }
  }
</script>

<div class="dlock-screen" role="dialog" aria-modal="true" aria-labelledby="dlock-title">
  <form class="dlock-card" onsubmit={handleUnlock}>
    <div class="dlock-ic"><Lock size={24} /></div>
    <h2 id="dlock-title">{t('Desktop Locked')}</h2>
    {#if recovered}
      <p class="dlock-sub" role="status">
        {t('Signed in with your one-time recovery key. Two-factor authentication has been turned off — re-enable it under System → 2FA & Privacy.')}
      </p>
      <button bind:this={continueEl} type="button" class="v-btn dlock-btn" onclick={() => onUnlock?.()}>
        {t('Continue')}
      </button>
    {:else}
      <p class="dlock-sub">
        {reason || t('Enter your owner password to resume your Vibarr Desktop session.')}
      </p>
      <div class="dlock-user">{username}</div>

      {#if err}<div class="dlock-err" role="alert">{err}</div>{/if}

      <label class="dlock-field" for="desktop-lock-password">
        <span>{t('Password')}</span>
        <input
          bind:this={passwordEl}
          id="desktop-lock-password"
          name="desktop_lock_password"
          type="password"
          class="v-input"
          autocomplete="current-password"
          placeholder="••••••••"
          bind:value={password}
          required
        />
      </label>

      {#if needs2FA}
        <label class="dlock-field" for="desktop-lock-otp">
          <span>{t('Authenticator code or recovery key')}</span>
          <input
            id="desktop-lock-otp"
            name="desktop_lock_otp"
            type="text"
            class="v-input tnum"
            autocomplete="one-time-code"
            autocapitalize="none"
            spellcheck="false"
            bind:value={otp}
            required
          />
        </label>
      {/if}

      <button type="submit" class="v-btn dlock-btn" disabled={busy}>
        {busy ? t('Unlocking…') : t('Unlock Desktop')}
      </button>
    {/if}

    <button type="button" class="dlock-signout" onclick={() => onSignOut?.()}>
      <LogOut size={13} /> {t('Sign out')}
    </button>
  </form>
</div>

<style>
  .dlock-screen {
    position: fixed;
    inset: 0;
    z-index: 1300;
    display: grid;
    place-items: center;
    padding: 24px;
    background: rgba(6, 10, 20, 0.78);
    backdrop-filter: blur(28px) saturate(1.2);
    -webkit-backdrop-filter: blur(28px) saturate(1.2);
  }
  .dlock-card {
    width: 100%;
    max-width: 380px;
    padding: 30px 28px 24px;
    border-radius: 20px;
    background: rgba(13, 20, 38, 0.92);
    border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.65);
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 12px;
    text-align: center;
  }
  .dlock-ic {
    width: 52px;
    height: 52px;
    border-radius: 15px;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.32), rgba(56, 189, 248, 0.22));
    border: 1px solid rgba(129, 140, 248, 0.45);
    color: #c7d2fe;
    display: grid;
    place-items: center;
  }
  .dlock-card h2 { margin: 2px 0 0; font-size: 1.25rem; color: #f8fafc; }
  .dlock-sub { margin: 0; font-size: 0.82rem; color: #94a3b8; line-height: 1.45; }
  .dlock-user {
    padding: 4px 12px;
    border-radius: 999px;
    background: rgba(99, 102, 241, 0.16);
    border: 1px solid rgba(129, 140, 248, 0.32);
    color: #c7d2fe;
    font-size: 0.78rem;
    font-weight: 700;
  }
  .dlock-err {
    width: 100%;
    padding: 9px 12px;
    border-radius: 9px;
    background: rgba(239, 68, 68, 0.15);
    border: 1px solid rgba(248, 113, 113, 0.45);
    color: #fca5a5;
    font-size: 0.8rem;
    text-align: left;
  }
  .dlock-field {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: 5px;
    text-align: left;
    font-size: 0.78rem;
    font-weight: 600;
    color: #cbd5e1;
  }
  .dlock-btn { width: 100%; height: 40px; margin-top: 4px; }
  .dlock-signout {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin-top: 4px;
    border: none;
    background: transparent;
    color: #94a3b8;
    font-size: 0.78rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dlock-signout:hover { color: #fda4af; }
</style>
