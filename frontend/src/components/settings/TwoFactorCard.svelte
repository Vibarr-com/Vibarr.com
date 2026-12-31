<script>
  import { onMount, onDestroy } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { Lock, CheckCircle2, Copy, Check } from '@lucide/svelte';
  import QRCode from 'qrcode';
  import { copyText } from './clipboard.js';

  let { totpEnabled = $bindable(false), onNotice } = $props();

  let totpSecret = $state('');
  let qrDataURL = $state('');
  let otpCode = $state('');
  let totpBusy = $state(false);
  let recoveryKey = $state('');
  let recoveryPassword = $state('');
  let recoveryCode = $state('');
  let recoveryBusy = $state(false);
  let copiedRecovery = $state(false);
  let requiresPasswordSession = $state(false);
  let copyTimer = null;

  onMount(async () => {
    try {
      const res = await fetch('/api/v1/auth/status');
      if (res.ok) {
        const st = await res.json().catch(() => ({}));
        requiresPasswordSession = Boolean(st.bypass_active || st.no_auth_active);
      }
    } catch {}
  });
  onDestroy(() => {
    if (copyTimer) clearTimeout(copyTimer);
  });

  async function start2FASetup() {
    if (totpBusy) return;
    const payload = totpEnabled
      ? { current_code: recoveryCode.trim() }
      : { password: recoveryPassword };
    if (totpEnabled && !payload.current_code) {
      onNotice?.(t('Enter a fresh 6-digit code from your current authenticator first.'));
      return;
    }
    if (!totpEnabled && !payload.password) {
      onNotice?.(t('Enter your current password first.'));
      return;
    }
    totpBusy = true;
    try {
      const res = await fetch('/api/v1/auth/2fa/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(t(data.detail || 'Could not start 2FA setup.'));
        return;
      }
      recoveryPassword = '';
      recoveryCode = '';
      totpSecret = data.secret;
      qrDataURL = await QRCode.toDataURL(data.otpauth_uri, {
        width: 180, margin: 2, color: { dark: '#060f1d', light: '#ffffff' }
      });
    } catch (err) {
      onNotice?.(`${t('Could not start 2FA setup.')} ${err?.message || t('Network error')}`);
    } finally {
      totpBusy = false;
    }
  }

  function cancel2FASetup() {
    qrDataURL = '';
    totpSecret = '';
    otpCode = '';
  }

  let disabling2FA = $state(false);
  async function disable2FA() {
    if (disabling2FA || totpBusy) return;
    if (!recoveryPassword || !recoveryCode.trim()) {
      onNotice?.(t('Enter both your current password and a 6-digit authenticator code to disable 2FA.'));
      return;
    }
    const ok = await confirmAction({
      title: t('Disable Two-Factor Authentication'),
      message: t('Disable two-factor authentication? Your authenticator app and recovery key will be removed.'),
      confirmLabel: t('Disable'),
      tone: 'danger',
    });
    if (!ok) return;
    disabling2FA = true;
    try {
      const res = await fetch('/api/v1/auth/2fa/disable', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password: recoveryPassword, current_code: recoveryCode.trim() }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        totpEnabled = false;
        qrDataURL = '';
        totpSecret = '';
        otpCode = '';
        recoveryKey = '';
        recoveryPassword = '';
        recoveryCode = '';
        onNotice?.(t('Two-factor authentication disabled.'));
      } else {
        onNotice?.(t(data.detail || 'Enter both your current password and a 6-digit authenticator code to disable 2FA.'));
      }
    } catch (err) {
      onNotice?.(`${t('Could not disable 2FA.')} ${err?.message || t('Network error')}`);
    } finally {
      disabling2FA = false;
    }
  }

  async function confirm2FA(e) {
    e.preventDefault();
    if (totpBusy) return;
    totpBusy = true;
    try {
      const res = await fetch('/api/v1/auth/2fa/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: otpCode.trim() }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        totpEnabled = true; qrDataURL = ''; totpSecret = ''; otpCode = '';
        recoveryKey = ''; copiedRecovery = false;
        onNotice?.(t('Two-factor authentication enabled. Generate a new recovery key below — any previous key is no longer valid.'));
      } else {
        onNotice?.(t(data.detail || 'Invalid 6-digit authenticator code.'));
      }
    } catch (err) {
      onNotice?.(t('Network error verifying 2FA code. Please try again.'));
    } finally {
      totpBusy = false;
    }
  }

  async function genRecovery() {
    if (recoveryBusy) return;
    const trimmedCode = recoveryCode.trim();
    if (totpEnabled) {
      if (trimmedCode.length !== 6) {
        onNotice?.(t('Enter a fresh 6-digit authenticator code first.'));
        return;
      }
    } else if (!recoveryPassword) {
      onNotice?.(t('Enter your current password first.'));
      return;
    }
    const ok = await confirmAction({
      title: t('Generate New Recovery Key'),
      message: t('Generating a new recovery key immediately invalidates any previously saved recovery key. Continue?'),
      confirmLabel: t('Generate'),
      tone: 'warning',
    });
    if (!ok) return;
    recoveryBusy = true;
    try {
      const res = await fetch('/api/v1/auth/recovery-key/generate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password: recoveryPassword, totp_code: trimmedCode }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        recoveryPassword = '';
        recoveryCode = '';
        recoveryKey = data.recovery_key;
        onNotice?.(t('New emergency recovery key generated. Store it offline.'));
      } else {
        onNotice?.(t(data.detail || 'Could not generate recovery key.'));
      }
    } catch (err) {
      onNotice?.(`${t('Could not generate recovery key.')} ${err?.message || t('Network error')}`);
    } finally {
      recoveryBusy = false;
    }
  }

  async function copyVal(val, which) {
    if (!(await copyText(val, onNotice))) return;
    if (which === 'rec') {
      copiedRecovery = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => { copiedRecovery = false; copyTimer = null; }, 1500);
    }
  }
</script>

<section class="v-card">
  <div class="card-top">
    <div>
      <h3>Two-Factor Authentication (TOTP)</h3>
      <p class="sub">Use an authenticator app (like Google Authenticator or 1Password) for a 6-digit code at sign-in.</p>
    </div>
    <span class="v-pill" class:emerald={totpEnabled} class:gold={!totpEnabled}>{totpEnabled ? 'Active' : 'Not Enabled'}</span>
  </div>

  {#if requiresPasswordSession}
    <p class="sub" role="status">{t('Sign in with your password session to enable, disable, or rotate 2FA and emergency recovery keys.')}</p>
  {:else if qrDataURL}
    <div class="qr-panel">
      <img src={qrDataURL} alt="2FA QR Code" class="qr-img" />
      <form class="qr-form" onsubmit={confirm2FA}>
        <div class="v-field">
          <span class="v-field-label">Manual Setup Secret</span>
          <code class="mono-gold">{totpSecret}</code>
        </div>
        <div class="v-field">
          <label class="v-field-label" for="totp-verify-code" id="otp-hint">Verify 6-Digit Code</label>
          <div class="btn-row">
            <input id="totp-verify-code" name="totp_verify_code" class="v-input tnum" type="text" inputmode="numeric" autocomplete="one-time-code" pattern="\d{6}" maxlength="6" placeholder="123456" bind:value={otpCode} required style="max-width: 160px;" />
            <button type="submit" class="v-btn" disabled={totpBusy}>{totpBusy ? 'Verifying…' : 'Verify & Enable'}</button>
            <button type="button" class="v-btn-ghost" onclick={cancel2FASetup} disabled={totpBusy}>Cancel</button>
          </div>
        </div>
      </form>
    </div>
  {:else}
    <form class="tfa-stack" onsubmit={(e) => { e.preventDefault(); if (!totpEnabled) start2FASetup(); }}>
      {#if totpEnabled}
        <span class="ok-inline"><CheckCircle2 size={16} /> {t('Authenticator active on this account.')}</span>
        <p class="sub">Replace needs a code. Rotate and Disable need your password and a code.</p>
      {/if}
      <div class="btn-row">
        <label class="v-field tfa-field">
          <span class="v-field-label">{t('Current password')}</span>
          <input id="recovery-confirm-password" name="recovery_confirm_password" class="v-input" type="password" autocomplete="current-password" placeholder={t('Current password')} bind:value={recoveryPassword} />
        </label>
        {#if totpEnabled}
          <label class="v-field tfa-field">
            <span class="v-field-label">{t('Fresh 6-digit authenticator code')}</span>
            <input id="recovery-confirm-code" name="recovery_confirm_code" class="v-input tnum" type="text" inputmode="numeric" autocomplete="one-time-code" maxlength="6" placeholder="123456" bind:value={recoveryCode} />
          </label>
        {/if}
      </div>
      <div class="btn-row">
        {#if !totpEnabled}
          <button type="submit" class="v-btn" disabled={totpBusy}><Lock size={15} /> {totpBusy ? 'Preparing…' : 'Enable 2FA Authenticator'}</button>
        {:else}
          <button type="button" class="v-btn-ghost" onclick={start2FASetup} disabled={totpBusy || disabling2FA}><Lock size={15} /> {totpBusy ? t('Preparing…') : t('Replace Authenticator')}</button>
          <button type="button" class="v-btn-ghost" onclick={genRecovery} disabled={recoveryBusy || disabling2FA}>{recoveryBusy ? 'Rotating…' : 'Rotate Recovery Key'}</button>
        {/if}
      </div>
      {#if totpEnabled}
        <div class="tfa-danger-row">
          <button type="button" class="v-btn-danger" onclick={disable2FA} disabled={disabling2FA || totpBusy}>{disabling2FA ? t('Disabling…') : t('Disable 2FA')}</button>
        </div>
      {/if}
    </form>
  {/if}

  {#if recoveryKey}
    <div class="secret-plate" aria-live="polite">
      <div>
        <span class="v-kicker">EMERGENCY RECOVERY KEY</span>
        <code>{recoveryKey}</code>
      </div>
      <button type="button" class="v-btn" onclick={() => copyVal(recoveryKey, 'rec')}>
        {#if copiedRecovery}<Check size={14} /> Copied{:else}<Copy size={14} /> Copy Key{/if}
      </button>
    </div>
  {/if}
</section>

<style>
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .tfa-stack { display: flex; flex-direction: column; gap: 12px; }
  .tfa-field { flex: 1 1 200px; max-width: 240px; }
  .tfa-danger-row {
    display: flex;
    align-items: center;
    padding-top: 8px;
    margin-top: 2px;
    border-top: 1px solid var(--stroke);
  }
  .secret-plate {
    margin-top: 16px;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 14px;
    flex-wrap: wrap;
    padding: 14px 16px;
    border-radius: 12px;
    background: var(--canvas);
    border: 1px solid var(--stroke-gold);
  }
  .secret-plate code { display: block; color: var(--gold-text); font-weight: 700; font-size: 0.9rem; word-break: break-all; }
  .qr-panel { display: flex; gap: 20px; align-items: center; flex-wrap: wrap; }
  .qr-img { width: 152px; height: 152px; border-radius: 12px; background: #fff; padding: 6px; border: 2px solid var(--stroke-gold); }
  .qr-form { display: flex; flex-direction: column; gap: 12px; flex: 1; min-width: 220px; }
  .mono-gold { color: var(--gold-text); font-weight: 700; font-size: 0.86rem; word-break: break-all; }
  .btn-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .ok-inline { display: inline-flex; align-items: center; gap: 7px; color: var(--emerald-text); font-size: 0.88rem; font-weight: 600; }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (max-width: 480px) {
    .btn-row > .v-btn { flex: 1 1 100%; }
    .qr-img { margin-inline: auto; }
  }
  @media (pointer: coarse) {
    .v-btn-danger { min-height: 44px; min-width: 44px; }
  }
</style>
