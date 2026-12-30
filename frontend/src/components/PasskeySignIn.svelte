<script>
  import { onMount } from 'svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { passkeyBlocker, passkeyBlockerMessage, passkeyStatus, signInWithPasskey } from '../lib/passkeys.js';

  let { onSignedIn, onError } = $props();

  let usable = $state(false);
  let elsewhere = $state(false);
  let unsupportedNote = $state('');
  let busy = $state(false);

  onMount(async () => {
    const status = await passkeyStatus().catch(() => null);
    if (!status) return;
    const blocker = passkeyBlocker();
    usable = !blocker && status.available && status.enrolled_here;
    if (!usable && status.enrolled) {
      if (blocker) {
        unsupportedNote = blocker;
      } else {
        elsewhere = true;
      }
    }
  });

  async function signIn() {
    if (busy) return;
    busy = true;
    onError?.('');
    try {
      await signInWithPasskey();
      await onSignedIn?.();
    } catch (err) {
      onError?.(err.message);
    } finally {
      busy = false;
    }
  }
</script>

{#if usable}
  <button type="button" class="v-btn-ghost passkey-btn" onclick={signIn} disabled={busy}>
    {busy ? t('Waiting for your device…') : t('Sign in with a passkey')}
  </button>
{:else if unsupportedNote}
  <p class="passkey-note">{t(passkeyBlockerMessage(unsupportedNote))}</p>
{:else if elsewhere}
  <p class="passkey-note">{t('Passkey sign-in works at this server\'s https address or at http://localhost, not at this address. Use your password here.')}</p>
{/if}

<style>
  .passkey-btn { width: 100%; height: 42px; justify-content: center; }
  .passkey-note { margin: 0; font-size: 0.8rem; line-height: 1.4; color: var(--muted); text-align: center; }
</style>
