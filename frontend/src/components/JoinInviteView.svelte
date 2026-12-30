<script>
  import { ShieldCheck, UserPlus, AlertTriangle, CheckCircle2, ArrowLeft, Sparkles } from '@lucide/svelte';
  import RotatingBackdrop from './RotatingBackdrop.svelte';
  import WelcomeOnboardingModal from './WelcomeOnboardingModal.svelte';
  import { t, roleLabel, LANGUAGES, getLang, setLang } from '../lib/i18n.svelte.js';

  let { code = '', currentUser = null, onJoined, onBackToLogin } = $props();

  let previewGuideOpen = $state(false);

  let loading = $state(true);
  let invite = $state(null);
  let lookupError = $state('');

  let username = $state('');
  let email = $state('');
  let password = $state('');
  let confirmPassword = $state('');
  let submitting = $state(false);
  let formError = $state('');

  let lookupSeq = 0;

  async function loadInvite(rawCode) {
    const seq = ++lookupSeq;
    loading = true;
    lookupError = '';
    invite = null;
    try {
      const res = await fetch('/api/v1/auth/invite/lookup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: (rawCode || '').trim() }),
      });
      if (seq !== lookupSeq) return;
      const data = await res.json().catch(() => ({}));
      if (seq !== lookupSeq) return;
      if (res.ok && data.valid) {
        invite = data;
      } else {
        lookupError = data.detail || 'This invite link is invalid, expired, or has already been used.';
      }
    } catch {
      if (seq === lookupSeq) lookupError = 'Unable to reach server to validate invite link.';
    } finally {
      if (seq === lookupSeq) loading = false;
    }
  }

  async function acceptInvite(e) {
    e.preventDefault();
    formError = '';
    if (submitting) return;
    if (password !== confirmPassword) {
      formError = 'Passwords do not match.';
      return;
    }
    if (password.length < 8) {
      formError = 'Password must be at least 8 characters.';
      return;
    }
    submitting = true;
    try {
      const payload = {
        code: (code || '').trim(),
        username: username.trim(),
        password,
      };
      if (email.trim()) payload.email = email.trim();
      const res = await fetch('/api/v1/auth/invite/accept', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        formError = data.detail || 'Could not complete signup.';
        return;
      }
      const joinedUser = username.trim();
      if (typeof window !== 'undefined') {
        try {
          if (joinedUser && !window.localStorage?.getItem(`vibarr_welcomed_${joinedUser}`)) {
            window.localStorage?.setItem('vibarr_pending_welcome_user', joinedUser);
          }
        } catch {}
        window.history.replaceState(null, '', '#requests-discover');
        window.location.hash = '#requests-discover';
      }
      await onJoined?.(joinedUser);
    } catch {
      formError = 'Network error creating your account.';
    } finally {
      submitting = false;
    }
  }

  $effect(() => {
    loadInvite(code);
  });
</script>

<div class="auth-page">
  <RotatingBackdrop />
  <div class="login-glass join-glass">
    <div class="auth-lang-bar">
      <select
        id="join-interface-lang"
        name="join_interface_lang"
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
      <div class="logo-ring"><img src="./logo/256.png" alt="Vibarr" /></div>
      <h1 data-no-i18n>{invite?.instance_name || 'Vibarr'}</h1>
      <p>{t('Request Portal Invitation')}</p>
    </div>

    {#if loading}
      <p class="join-sub">{t('Verifying your invite link…')}</p>
    {:else if lookupError}
      <div class="err-box" role="alert">{t(lookupError)}</div>
      <button type="button" class="v-btn-ghost auth-wide-btn" onclick={onBackToLogin}>
        <ArrowLeft size={14} /> {t('Return to Sign In')}
      </button>
    {:else if invite}
      <div class="inv-badges">
        {#if invite.role === 'kid'}
          <span class="v-pill emerald"><ShieldCheck size={12} /> {t('Child-Safe Portal')}</span>
        {:else}
          <span class="v-pill gold"><CheckCircle2 size={12} /> {t('External Request Portal')}</span>
        {/if}
        {#if invite.label}
          <span class="v-pill" data-no-i18n>{invite.label}</span>
        {/if}
      </div>

      {#if currentUser && currentUser.auth_method !== 'local_bypass'}
        <div class="warn-box" role="status">
          <AlertTriangle size={15} />
          <span>{t('You are currently signed in as')} <strong data-no-i18n>{currentUser.username}</strong> ({t(roleLabel(currentUser.role))}). {t('Accepting this invite will replace your current browser session.')}</span>
        </div>
      {/if}

      <form class="join-form" onsubmit={acceptInvite}>
        {#if formError}
          <div class="err-box" role="alert">{t(formError)}</div>
        {/if}
        <label class="f-col">
          <span>{t('Choose Username')}</span>
          <input id="join-username" name="join_username" class="v-input" type="text" minlength="3" maxlength="32" autocomplete="username" placeholder={t('e.g. alex')} bind:value={username} required />
        </label>
        <label class="f-col">
          <span>{t('Email Address (Optional)')}</span>
          <input id="join-email" name="join_email" class="v-input" type="email" maxlength="254" autocomplete="email" placeholder="you@example.com" bind:value={email} />
        </label>
        <label class="f-col">
          <span>{t('Password (min 8 chars)')}</span>
          <input id="join-password" name="join_password" class="v-input" type="password" minlength="8" maxlength="72" autocomplete="new-password" placeholder="••••••••" bind:value={password} required />
        </label>
        <label class="f-col">
          <span>{t('Confirm Password')}</span>
          <input id="join-password-confirm" name="join_password_confirm" class="v-input" type="password" minlength="8" maxlength="72" autocomplete="new-password" placeholder="••••••••" bind:value={confirmPassword} required />
        </label>
        <button type="submit" class="v-btn auth-wide-btn auth-submit" disabled={submitting}>
          <UserPlus size={15} /> {submitting ? t('Creating Account…') : t('Create Account & Enter Portal')}
        </button>
        <button type="button" class="v-btn-ghost auth-wide-btn" onclick={() => (previewGuideOpen = true)}>
          <Sparkles size={14} /> {t('Getting Started')}
        </button>
      </form>
    {/if}
  </div>
</div>

<WelcomeOnboardingModal
  open={previewGuideOpen}
  username=""
  onClose={() => (previewGuideOpen = false)}
/>

<style>
  .auth-page {
    position: relative; min-height: 100vh; display: grid; place-items: center;
    padding: 24px; background: #0f1219; overflow: hidden;
  }
  .login-glass {
    position: relative; z-index: 2; padding: 36px 32px;
    border-radius: 20px; background: rgba(15, 23, 42, 0.78);
    backdrop-filter: blur(20px) saturate(1.1); -webkit-backdrop-filter: blur(20px) saturate(1.1);
    border: 1px solid rgba(148, 163, 184, 0.08); box-shadow: 0 8px 40px rgba(0, 0, 0, 0.42);
    color: #e2e8f0;
  }
  .login-brand { display: flex; flex-direction: column; align-items: center; text-align: center; gap: 6px; margin-bottom: 6px; }
  .auth-lang-bar { display: flex; justify-content: flex-end; margin: -14px -8px -12px; }
  .auth-lang-select {
    height: 28px; max-width: 152px; padding: 0 8px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22); background: rgba(15, 23, 42, 0.75);
    color: #cbd5e1; font-size: 0.76rem; font-weight: 600; cursor: pointer;
    transition: border-color 0.15s ease, color 0.15s ease;
  }
  .auth-lang-select:hover, .auth-lang-select:focus-visible {
    border-color: rgba(129, 140, 248, 0.55); color: #f8fafc; outline: none;
  }
  @media (pointer: coarse) {
    .auth-lang-select { height: 40px; max-width: 190px; }
  }
  .login-brand h1 { margin: 4px 0 0; font-size: 1.5rem; font-weight: 700; color: #f8fafc; }
  .login-brand p { margin: 0; font-size: 0.86rem; color: #94a3b8; }
  .logo-ring img { width: 54px; height: 54px; border-radius: 14px; display: block; filter: drop-shadow(0 4px 14px rgba(99, 102, 241, 0.3)); }
  .f-col { display: flex; flex-direction: column; gap: 6px; font-size: 0.84rem; font-weight: 600; color: #cbd5e1; }
  .err-box { background: rgba(239, 68, 68, 0.14); border: 1px solid #ef4444; color: #fca5a5; padding: 10px 12px; border-radius: 9px; font-size: 0.85rem; }
  @media (max-width: 480px) {
    .login-glass { padding: 28px 20px; }
  }
  .auth-wide-btn {
    width: 100%; height: auto; min-height: 40px; padding-top: 8px; padding-bottom: 8px;
    white-space: normal; text-align: center; line-height: 1.25; overflow-wrap: anywhere;
  }
  .auth-submit { margin-top: 4px; min-height: 42px; }
  .join-glass { max-width: 440px; width: 100%; display: flex; flex-direction: column; gap: 14px; }
  .join-sub { text-align: center; color: var(--muted); margin: 8px 0; font-size: 0.88rem; }
  .inv-badges { display: flex; justify-content: center; gap: 8px; flex-wrap: wrap; }
  .join-form { display: flex; flex-direction: column; gap: 12px; }
  .warn-box {
    display: flex; align-items: flex-start; gap: 9px; padding: 10px 12px; border-radius: 9px;
    background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fcd34d; font-size: 0.8rem; line-height: 1.4;
  }
</style>
