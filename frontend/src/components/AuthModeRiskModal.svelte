<script>
  import { portal } from '../lib/portal.js';
  import { t } from '../lib/i18n.svelte.js';
  import { ShieldAlert, AlertTriangle, X, Lock } from '@lucide/svelte';

  let { mode = '', onCancel, onConfirm } = $props();

  let typed = $state('');
  let inputEl = $state(null);

  const isNoAuth = $derived(mode === 'no_auth');
  const isConfirmed = $derived(typed === 'UNDERSTAND');
  const wrongCase = $derived(typed.length > 0 && typed !== 'UNDERSTAND' && typed.toUpperCase() === 'UNDERSTAND');

  $effect(() => {
    const m = mode;
    typed = '';
    if (m === 'local_bypass' || m === 'no_auth') {
      requestAnimationFrame(() => inputEl?.focus());
    }
  });

  function handleSubmit(e) {
    e.preventDefault();
    if (!isConfirmed) return;
    onConfirm?.('UNDERSTAND');
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && mode) onCancel?.(); }} />

{#if mode === 'local_bypass' || mode === 'no_auth'}
  <div class="arm-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onCancel?.(); }}>
    <div
      class="arm-modal"
      class:danger={isNoAuth}
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="arm-title"
    >
      <form onsubmit={handleSubmit}>
      <div class="arm-head">
        <div class="arm-ic" class:danger={isNoAuth}>
          {#if isNoAuth}<ShieldAlert size={22} />{:else}<AlertTriangle size={22} />{/if}
        </div>
        <div class="arm-head-copy">
          <span class="arm-kicker" class:danger={isNoAuth}>
            {isNoAuth ? t('CRITICAL SECURITY WARNING') : t('SECURITY WARNING')}
          </span>
          <h3 id="arm-title">
            {isNoAuth ? t('Disable Login Completely?') : t('Enable Local Network Bypass?')}
          </h3>
        </div>
        <button type="button" class="arm-close" onclick={() => onCancel?.()} aria-label={t('Close')}>
          <X size={17} />
        </button>
      </div>

      <div class="arm-body">
        {#if isNoAuth}
          <p class="arm-lead danger">
            {t('Removing login disables all authentication on Vibarr. Anyone who can reach this server receives immediate, unrestricted Owner / Admin control.')}
          </p>
          <ul class="arm-list danger">
            <li>
              <strong>{t('Zero protection if exposed:')}</strong>
              {t('If this port is ever forwarded, placed behind a proxy without its own auth, or reached over a misconfigured tunnel, anyone on the internet can take over your server, read credentials, and delete files. Vibarr cannot protect you once login is removed.')}
            </li>
            <li>
              <strong>{t('External accounts & member requests disabled:')}</strong>
              {t('Without login, multi-user accounts, invite links, Child-Safe profiles, and requests from external users cannot operate and will be automatically disabled. This mode is strictly for a single solo user.')}
            </li>
            <li>
              <strong>{t('Desktop Mode password lock disabled:')}</strong>
              {t('Desktop lock screen and inactivity auto-lock cannot require a password while login is removed.')}
            </li>
          </ul>
        {:else}
          <p class="arm-lead">
            {t('Local Network Bypass always signs direct LAN connections straight into the full Owner account without a password or 2FA.')}
          </p>
          <ul class="arm-list">
            <li>
              <strong>{t('Full Owner access on your LAN:')}</strong>
              {t('Every device on your local network — including guests, shared family devices, or a compromised machine on Wi-Fi — gets full admin access to settings, indexers, downloaders, and media deletion.')}
            </li>
            <li>
              <strong>{t('Child and member accounts do not protect your home network:')}</strong>
              {t('A new browser or device at home opens as the owner without a password, so a child can reach every owner setting. A browser where a child or member has signed in asks for a password again after they sign out.')}
            </li>
            <li>
              <strong>{t('Desktop Mode password lock disabled:')}</strong>
              {t('Desktop lock screen and inactivity auto-lock are disabled while bypass is active because any browser reload skips login.')}
            </li>
            <li>
              <strong>{t('What Vibarr cannot protect you from:')}</strong>
              {t('Direct LAN bypass blocks external IPs and forwarded proxy headers, but a misconfigured proxy, NAT loopback, or VPN that rewrites remote traffic as a local IP can bypass login. Securing your network boundary is your responsibility.')}
            </li>
          </ul>
        {/if}

        <label class="arm-confirm-field" for="auth-mode-risk-confirm">
          <span>
            <Lock size={13} />
            {t('To accept these risks, type this word in capital letters:')} <code>UNDERSTAND</code>
          </span>
          <input
            bind:this={inputEl}
            id="auth-mode-risk-confirm"
            name="auth_mode_risk_confirm"
            type="text"
            class="v-input arm-input"
            autocomplete="off"
            spellcheck="false"
            placeholder="UNDERSTAND"
            bind:value={typed}
          />
          {#if wrongCase}
            <span class="arm-hint">{t('Must be typed in ALL CAPS: UNDERSTAND')}</span>
          {/if}
        </label>
      </div>

      <div class="arm-foot">
        <button type="button" class="v-btn-ghost" onclick={() => onCancel?.()}>{t('Cancel (Keep Safe Mode)')}</button>
        <button type="submit" class="arm-confirm-btn" class:danger={isNoAuth} disabled={!isConfirmed}>
          {isNoAuth ? t('I Understand — Disable Login') : t('I Understand — Enable Local Bypass')}
        </button>
      </div>
      </form>
    </div>
  </div>
{/if}

<style>
  .arm-backdrop {
    position: fixed;
    inset: 0;
    z-index: 300;
    background: rgba(4, 7, 15, 0.84);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 18px;
    animation: vFadeRise 0.16s ease;
  }
  .arm-modal {
    width: 100%;
    max-width: 560px;
    max-height: calc(100dvh - 36px);
    overflow-y: auto;
    border-radius: 16px;
    background: #101727;
    border: 1px solid rgba(245, 158, 11, 0.45);
    box-shadow: 0 28px 70px rgba(0, 0, 0, 0.72);
  }
  .arm-modal.danger {
    border-color: rgba(244, 63, 94, 0.62);
    box-shadow: 0 28px 72px rgba(127, 29, 29, 0.42);
  }
  .arm-head {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 18px 20px 14px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .arm-ic {
    width: 42px;
    height: 42px;
    border-radius: 11px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    background: rgba(245, 158, 11, 0.16);
    border: 1px solid rgba(245, 158, 11, 0.42);
    color: #fbbf24;
  }
  .arm-ic.danger {
    background: rgba(244, 63, 94, 0.18);
    border-color: rgba(244, 63, 94, 0.52);
    color: #fb7185;
  }
  .arm-head-copy { flex: 1; min-width: 0; }
  .arm-kicker {
    display: block;
    font-size: 0.68rem;
    font-weight: 800;
    letter-spacing: 0.1em;
    color: #fbbf24;
    margin-bottom: 3px;
  }
  .arm-kicker.danger { color: #fb7185; }
  .arm-head h3 { margin: 0; font-size: 1.12rem; font-weight: 800; color: #f8fafc; }
  .arm-close {
    width: 32px;
    height: 32px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    flex-shrink: 0;
  }
  .arm-close:hover { border-color: #818cf8; color: #fff; }

  .arm-body {
    padding: 16px 20px;
    display: flex;
    flex-direction: column;
    gap: 13px;
  }
  .arm-lead {
    margin: 0;
    padding: 10px 12px;
    border-radius: 10px;
    font-size: 0.84rem;
    line-height: 1.5;
    color: #fde68a;
    background: rgba(245, 158, 11, 0.1);
    border: 1px solid rgba(245, 158, 11, 0.3);
  }
  .arm-lead.danger {
    color: #fecdd3;
    background: rgba(244, 63, 94, 0.14);
    border-color: rgba(244, 63, 94, 0.42);
  }
  .arm-list {
    margin: 0;
    padding-left: 18px;
    display: flex;
    flex-direction: column;
    gap: 9px;
    font-size: 0.82rem;
    line-height: 1.5;
    color: #cbd5e1;
  }
  .arm-list strong { color: #f8fafc; }
  .arm-list.danger strong { color: #fda4af; }

  .arm-confirm-field {
    display: flex;
    flex-direction: column;
    gap: 7px;
    margin-top: 2px;
  }
  .arm-confirm-field span {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    font-size: 0.8rem;
    font-weight: 600;
    color: #e2e8f0;
  }
  .arm-confirm-field code {
    padding: 1px 6px;
    border-radius: 5px;
    background: rgba(244, 63, 94, 0.16);
    border: 1px solid rgba(244, 63, 94, 0.36);
    color: #fda4af;
    font-weight: 800;
    letter-spacing: 0.06em;
  }
  .arm-input {
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-weight: 700;
    letter-spacing: 0.08em;
  }
  .arm-hint {
    font-size: 0.74rem !important;
    color: #fbbf24 !important;
  }

  .arm-foot {
    padding: 14px 20px 18px;
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    justify-content: flex-end;
    gap: 10px;
    flex-wrap: wrap;
  }
  .arm-confirm-btn {
    height: 38px;
    padding: 0 16px;
    border-radius: 10px;
    border: none;
    background: linear-gradient(135deg, #f59e0b 0%, #d97706 100%);
    color: #0f172a;
    font-size: 0.83rem;
    font-weight: 800;
    cursor: pointer;
    transition: opacity 0.15s ease, filter 0.15s ease;
  }
  .arm-confirm-btn.danger {
    background: linear-gradient(135deg, #f43f5e 0%, #be123c 100%);
    color: #fff;
  }
  .arm-confirm-btn:disabled {
    opacity: 0.38;
    cursor: not-allowed;
  }
  .arm-confirm-btn:hover:not(:disabled) {
    filter: brightness(1.08);
  }
</style>
