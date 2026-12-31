<script>
  import { KeyRound, LogOut, X, Check, LifeBuoy, AlertTriangle } from '@lucide/svelte';
  import { portal } from '../lib/portal.js';
  import { t } from '../lib/i18n.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  // Password and session controls. With no targetUser it manages the signed-in account; with a
  // targetUser the owner gives that household account a new password.
  let { user = null, targetUser = null, onClose, onNotice } = $props();

  let currentPassword = $state('');
  let newPassword = $state('');
  let confirmPassword = $state('');
  let showPasswords = $state(false);
  let busy = $state(false);
  let error = $state('');
  let done = $state('');
  let credReminder = $state('');

  const own = $derived(!targetUser);
  const isKid = $derived(own && user?.role === 'kid');
  const passwordSession = $derived(!own || !user?.auth_method || user.auth_method === 'session');

  async function submit(e) {
    e.preventDefault();
    error = '';
    done = '';
    credReminder = '';
    if (newPassword !== confirmPassword) {
      error = t('The two new passwords do not match.');
      return;
    }
    busy = true;
    try {
      const res = own
        ? await fetch('/api/v1/auth/password', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
          })
        : await fetch(`/api/v1/users/${targetUser.id}/password`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ new_password: newPassword }),
          });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = t(data.detail || 'Could not change the password.');
        return;
      }
      currentPassword = '';
      newPassword = '';
      confirmPassword = '';
      if (own) {
        done = t('Password changed. Other devices were signed out.');
        const paired = Number(data.paired_devices_signed_out || 0);
        if (paired > 0) {
          done += ' ' + t('{n} paired TV or phone app(s) were signed out too; pair them again under Watch → Devices.').replace('{n}', String(paired));
        }
        const keys = Number(data.api_keys_still_active || 0);
        const passkeys = Number(data.passkeys_still_registered || 0);
        if (keys > 0 && passkeys > 0) {
          credReminder = t('Still active: {keys} API key(s) and {passkeys} passkey(s). Review or revoke them under Settings → Security & Keys if your password was exposed.')
            .replace('{keys}', String(keys))
            .replace('{passkeys}', String(passkeys));
        } else if (keys > 0) {
          credReminder = t('Still active: {keys} API key(s). Review or revoke them under Settings → Security & Keys if your password was exposed.')
            .replace('{keys}', String(keys));
        } else if (passkeys > 0) {
          credReminder = t('Still active: {passkeys} passkey(s). Review or revoke them under Settings → Security & Keys if your password was exposed.')
            .replace('{passkeys}', String(passkeys));
        }
      } else {
        onNotice?.(t('New password saved for {name}. They were signed out everywhere.').replace('{name}', targetUser.username));
        onClose?.();
      }
    } catch {
      error = t('Network error changing the password.');
    } finally {
      busy = false;
    }
  }

  async function signOutOthers() {
    error = '';
    done = '';
    credReminder = '';
    busy = true;
    try {
      const res = await fetch('/api/v1/auth/sessions/revoke-others', { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = t(data.detail || 'Could not sign out the other devices.');
        return;
      }
      done = data.signed_out > 0
        ? t('Signed out {n} other device(s). This one stays signed in.').replace('{n}', String(data.signed_out))
        : t('No other device was signed in.');
    } catch {
      error = t('Network error signing out the other devices.');
    } finally {
      busy = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && !busy) onClose?.(); }} />

<div class="acct-bg" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !busy) onClose?.(); }}>
  <div class="v-card acct-box" role="dialog" aria-modal="true" aria-labelledby="acct-title">
    <div class="acct-head">
      <span class="acct-ic"><KeyRound size={17} /></span>
      <h3 id="acct-title">{own ? t('Password & sign-in') : t('Set a new password for {name}').replace('{name}', targetUser.username)}</h3>
      <button type="button" class="acct-close" aria-label={t('Close')} onclick={() => onClose?.()} disabled={busy}><X size={15} /></button>
    </div>

    {#if error}<div class="acct-msg err" role="alert">{error}</div>{/if}
    {#if done}<div class="acct-msg ok" role="status"><Check size={14} /> {done}</div>{/if}
    {#if credReminder}<div class="acct-msg warn" role="status"><AlertTriangle size={14} /> {credReminder}</div>{/if}

    {#if !passwordSession}
      <p class="acct-note">{t('You are signed in without a password on this device, so the password and other sessions cannot be changed from here.')}</p>
    {:else if isKid}
      <p class="acct-note">{t('Ask the owner to change this password.')}</p>
    {:else}
      <form class="acct-form" onsubmit={submit}>
        {#if own}
          <label class="v-field" for="acct-current">
            <span class="v-field-label">{t('Current password')}</span>
            <input id="acct-current" name="current_password" class="v-input" type={showPasswords ? 'text' : 'password'} autocomplete="current-password" spellcheck="false" autocapitalize="off" bind:value={currentPassword} required />
          </label>
        {:else}
          <p class="acct-note">{t('Use this when someone forgot their password. They are signed out everywhere and sign in again with the new one.')}</p>
          {#if targetUser?.totp_enabled}
            <p class="acct-note">{t('Their two-factor sign-in is switched off too; they can set it up again after signing in.')}</p>
          {/if}
        {/if}
        <label class="v-field" for="acct-new">
          <span class="v-field-label">{t('New password (8 characters or more)')}</span>
          <input id="acct-new" name="new_password" class="v-input" type={showPasswords ? 'text' : 'password'} autocomplete="new-password" spellcheck="false" autocapitalize="off" minlength="8" maxlength="72" bind:value={newPassword} required />
        </label>
        <label class="v-field" for="acct-confirm">
          <span class="v-field-label">{t('New password again')}</span>
          <input id="acct-confirm" name="confirm_password" class="v-input" type={showPasswords ? 'text' : 'password'} autocomplete="new-password" spellcheck="false" autocapitalize="off" minlength="8" maxlength="72" bind:value={confirmPassword} required />
        </label>
        <label class="acct-show" for="acct-show">
          <input id="acct-show" name="show_passwords" type="checkbox" bind:checked={showPasswords} />
          <span>{t('Show passwords')}</span>
        </label>
        <div class="acct-foot">
          <button type="button" class="v-btn-ghost" onclick={() => onClose?.()} disabled={busy}>{t(own ? 'Close' : 'Cancel')}</button>
          <button type="submit" class="v-btn" disabled={busy}>{busy ? t('Saving…') : t(own ? 'Change password' : 'Save new password')}</button>
        </div>
      </form>
    {/if}

    {#if own && passwordSession}
      <div class="acct-section">
        <div>
          <strong>{t('Signed in somewhere you no longer use?')}</strong>
          <span>{t('Sign out every other browser and device. This one stays signed in.')}</span>
        </div>
        <button type="button" class="v-btn-ghost" onclick={signOutOthers} disabled={busy}><LogOut size={14} /> {t('Sign out other devices')}</button>
      </div>
    {/if}

    {#if own && user?.role === 'owner'}
      <div class="acct-help">
        <LifeBuoy size={15} />
        {#if session.profile.owner_reset_file_enabled}
          <p>
            {t('Locked out later? On the machine that runs Vibarr, put a text file named')}
            <code>reset-owner-password</code>
            {t('in the config folder with the new password on its first line, then restart Vibarr. The file is deleted after use and two-factor sign-in is switched off until you set it up again.')}
          </p>
        {:else}
          <p>{t('Local file password reset was permanently disabled during setup for security.')}</p>
        {/if}
      </div>
    {/if}
  </div>
</div>

<style>
  .acct-bg {
    position: fixed; inset: 0; z-index: 1200; display: grid; place-items: center; padding: 16px;
    background: rgba(2, 6, 23, 0.72); backdrop-filter: blur(4px); overflow-y: auto;
  }
  .acct-box { width: min(460px, 100%); padding: 20px; display: flex; flex-direction: column; gap: 14px; }
  .acct-head { display: flex; align-items: center; gap: 10px; }
  .acct-head h3 { margin: 0; flex: 1; font-size: 1.05rem; color: #f8fafc; overflow-wrap: anywhere; }
  .acct-ic {
    display: grid; place-items: center; width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.16); color: #a5b4fc;
  }
  .acct-close {
    display: grid; place-items: center; width: 40px; height: 40px; flex-shrink: 0; border-radius: 9px; cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.6); color: #cbd5e1;
  }
  .acct-msg { display: flex; align-items: center; gap: 7px; padding: 9px 12px; border-radius: 9px; font-size: 0.84rem; line-height: 1.4; }
  .acct-msg.err { color: #fecaca; background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.35); }
  .acct-msg.ok { color: #a7f3d0; background: rgba(34, 197, 94, 0.1); border: 1px solid rgba(34, 197, 94, 0.3); }
  .acct-msg.warn { color: #fde68a; background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35); align-items: flex-start; }
  .acct-msg.warn :global(svg) { flex-shrink: 0; margin-top: 2px; }
  .acct-form { display: flex; flex-direction: column; gap: 12px; }
  .acct-note { margin: 0; font-size: 0.84rem; color: #cbd5e1; line-height: 1.45; }
  .acct-show { display: inline-flex; align-items: center; gap: 8px; font-size: 0.82rem; color: #cbd5e1; cursor: pointer; min-height: 40px; }
  .acct-show input { width: 18px; height: 18px; }
  .acct-foot { display: flex; justify-content: flex-end; gap: 10px; flex-wrap: wrap; }
  .acct-section {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding-top: 14px; border-top: 1px solid rgba(148, 163, 184, 0.16);
  }
  .acct-section div { display: flex; flex-direction: column; gap: 3px; flex: 1 1 220px; }
  .acct-section strong { font-size: 0.88rem; color: #f1f5f9; }
  .acct-section span { font-size: 0.8rem; color: #9ab0ce; line-height: 1.4; }
  .acct-help {
    display: flex; gap: 9px; padding: 10px 12px; border-radius: 10px; color: #cbd5e1;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .acct-help :global(svg) { flex-shrink: 0; margin-top: 2px; color: #a5b4fc; }
  .acct-help p { margin: 0; font-size: 0.8rem; line-height: 1.5; }
  .acct-help code { padding: 1px 5px; border-radius: 5px; background: rgba(99, 102, 241, 0.16); color: #e0e7ff; font-size: 0.78rem; }
</style>
