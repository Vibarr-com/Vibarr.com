<script>
  import { tick } from 'svelte';
  import { AlertTriangle, ShieldAlert, CheckCircle2, X } from '@lucide/svelte';
  import { portal } from '../lib/portal.js';
  import { t } from '../lib/i18n.svelte.js';
  import { confirmState, resolveConfirm } from '../lib/stores/confirm.svelte.js';

  /** @type {HTMLButtonElement | null} */
  let cancelBtn = $state(null);
  /** @type {HTMLButtonElement | null} */
  let confirmBtn = $state(null);

  $effect(() => {
    if (!confirmState.open) return;
    const tone = confirmState.tone;
    tick().then(() => {
      if (!confirmState.open) return;
      if (tone === 'primary') confirmBtn?.focus();
      else cancelBtn?.focus();
    });
  });

  function onKeyDown(e) {
    if (!confirmState.open) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      resolveConfirm(false);
    }
  }
</script>

<svelte:window onkeydown={onKeyDown} />

{#if confirmState.open}
  <div
    class="cf-bg"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) resolveConfirm(false); }}
  >
    <div
      class="v-card cf-box"
      class:tone-danger={confirmState.tone === 'danger'}
      class:tone-warning={confirmState.tone === 'warning'}
      class:tone-primary={confirmState.tone === 'primary'}
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="confirm-modal-title"
      aria-describedby="confirm-modal-msg"
    >
      <div class="cf-head">
        <span class="cf-ic" class:danger={confirmState.tone === 'danger'} class:warning={confirmState.tone === 'warning'} class:primary={confirmState.tone === 'primary'}>
          {#if confirmState.tone === 'danger'}
            <ShieldAlert size={18} />
          {:else if confirmState.tone === 'warning'}
            <AlertTriangle size={18} />
          {:else}
            <CheckCircle2 size={18} />
          {/if}
        </span>
        <h3 id="confirm-modal-title">{confirmState.title || t('Confirm Action')}</h3>
        <button type="button" class="cf-close" aria-label={t('Close')} onclick={() => resolveConfirm(false)}>
          <X size={15} />
        </button>
      </div>

      <p id="confirm-modal-msg" class="cf-msg">{confirmState.message}</p>

      <div class="cf-foot">
        <button
          type="button"
          class="v-btn-ghost"
          bind:this={cancelBtn}
          onclick={() => resolveConfirm(false)}
        >
          {confirmState.cancelLabel || t('Cancel')}
        </button>
        <button
          type="button"
          class={confirmState.tone === 'danger' ? 'v-btn-danger' : confirmState.tone === 'warning' ? 'cf-btn-warn' : 'v-btn'}
          bind:this={confirmBtn}
          onclick={() => resolveConfirm(true)}
        >
          {confirmState.confirmLabel || t('Confirm')}
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .cf-bg {
    position: fixed;
    inset: 0;
    z-index: 1400;
    display: grid;
    place-items: center;
    padding: 16px;
    background: rgba(2, 6, 23, 0.74);
    backdrop-filter: blur(4px);
    overflow-y: auto;
  }
  .cf-box {
    width: min(440px, 100%);
    padding: 20px;
    display: flex;
    flex-direction: column;
    gap: 14px;
    border-radius: 14px;
  }
  .cf-box.tone-danger { border-color: rgba(239, 68, 68, 0.35); }
  .cf-box.tone-warning { border-color: rgba(245, 158, 11, 0.35); }
  .cf-box.tone-primary { border-color: rgba(99, 102, 241, 0.35); }
  .cf-head {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .cf-head h3 {
    margin: 0;
    flex: 1;
    font-size: 1.04rem;
    font-weight: 700;
    color: #f8fafc;
    overflow-wrap: anywhere;
  }
  .cf-ic {
    display: grid;
    place-items: center;
    width: 34px;
    height: 34px;
    border-radius: 10px;
    flex-shrink: 0;
  }
  .cf-ic.danger { background: rgba(239, 68, 68, 0.16); color: #fca5a5; }
  .cf-ic.warning { background: rgba(245, 158, 11, 0.16); color: #fcd34d; }
  .cf-ic.primary { background: rgba(99, 102, 241, 0.16); color: #a5b4fc; }
  .cf-close {
    display: grid;
    place-items: center;
    width: 36px;
    height: 36px;
    flex-shrink: 0;
    border-radius: 9px;
    cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.6);
    color: #cbd5e1;
  }
  .cf-close:hover { color: #fff; border-color: rgba(148, 163, 184, 0.45); }
  .cf-msg {
    margin: 0;
    font-size: 0.88rem;
    line-height: 1.5;
    color: #cbd5e1;
    overflow-wrap: anywhere;
  }
  .cf-foot {
    display: flex;
    justify-content: flex-end;
    gap: 10px;
    flex-wrap: wrap;
    margin-top: 4px;
  }
  .cf-btn-warn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 7px;
    height: 38px;
    padding: 0 16px;
    border-radius: 10px;
    border: 1px solid rgba(245, 158, 11, 0.55);
    background: rgba(245, 158, 11, 0.2);
    color: #fde68a;
    font-size: 0.86rem;
    font-weight: 700;
    cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease;
  }
  .cf-btn-warn:hover {
    background: rgba(245, 158, 11, 0.32);
    border-color: rgba(245, 158, 11, 0.8);
    color: #fff;
  }
  @media (pointer: coarse) {
    .cf-close { min-width: 44px; min-height: 44px; }
    .cf-foot button { min-height: 44px; }
  }
</style>
