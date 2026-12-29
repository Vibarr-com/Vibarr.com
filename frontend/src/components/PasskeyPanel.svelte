<script>
  import { onMount } from 'svelte';
  import { t, uiLocale } from '../lib/i18n.svelte.js';
  import { passkeyBlocker, passkeyBlockerMessage, listPasskeys, addPasskey, renamePasskey, removePasskey } from '../lib/passkeys.js';

  let { isOwner = false, onNotice } = $props();

  let loaded = $state(false);
  let refused = $state('');
  let items = $state([]);
  let limit = $state(20);
  let serverAvailable = $state(false);
  let blocker = $state('');
  let newName = $state('');
  let password = $state('');
  let code = $state('');
  let busy = $state(false);
  let error = $state('');
  let renamingId = $state(0);
  let renameText = $state('');
  let removingId = $state(0);

  const canAdd = $derived(!blocker && serverAvailable && items.length < limit);

  async function refresh() {
    try {
      const data = await listPasskeys();
      refused = data.refused || '';
      items = data.items || [];
      limit = data.limit || 20;
      serverAvailable = !!data.available;
    } catch (err) {
      error = err?.message || t('Could not load passkeys.');
    } finally {
      loaded = true;
    }
  }

  onMount(() => {
    blocker = passkeyBlocker();
    refresh();
  });

  function when(stamp) {
    return stamp ? new Date(stamp).toLocaleDateString(uiLocale()) : '';
  }

  async function add(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    try {
      await addPasskey({ password, totpCode: code, name: newName.trim() });
      newName = ''; password = ''; code = '';
      onNotice?.(t('Passkey added.'));
      await refresh();
    } catch (err) {
      error = err.message;
    } finally {
      busy = false;
    }
  }

  let renamingBusy = $state(false);

  async function saveName(pk) {
    const trimmed = renameText.trim();
    if (!trimmed || renamingBusy) return;
    renamingBusy = true;
    error = '';
    try {
      await renamePasskey(pk.id, trimmed);
      renamingId = 0;
      await refresh();
    } catch (err) {
      error = err.message;
    } finally {
      renamingBusy = false;
    }
  }

  async function remove(pk) {
    if (removingId !== pk.id) {
      removingId = pk.id;
      return;
    }
    removingId = 0;
    error = '';
    try {
      const data = await removePasskey(pk.id);
      const signedOut = Number(data?.other_sessions_signed_out) || 0;
      onNotice?.(signedOut > 0
        ? t('Passkey removed.') + ' ' + t('Signed out {n} other device(s). This one stays signed in.').replace('{n}', String(signedOut))
        : t('Passkey removed.'));
      await refresh();
    } catch (err) {
      error = err.message;
    }
  }
</script>

<section class="v-card">
  <div class="pk-top">
    <div>
      <h3>{t('Passkeys')}</h3>
      <p class="pk-sub">{t('Sign in with your fingerprint, face, screen lock or a security key instead of typing a password and code. Your password keeps working.')}</p>
    </div>
    {#if loaded && !refused}<span class="v-pill" class:emerald={items.length > 0}>{items.length} / {limit}</span>{/if}
  </div>

  {#if !loaded}
    <p class="pk-sub">{t('Loading…')}</p>
  {:else if refused}
    <p class="pk-sub">{refused}</p>
  {:else}
    {#if items.length === 0}
      <p class="pk-sub">{t('No passkeys yet.')}</p>
    {/if}
    <ul class="pk-list">
      {#each items as pk (pk.id)}
        <li class="pk-item">
          <div class="pk-main">
            {#if renamingId === pk.id}
              <div class="pk-row">
                <input id={'passkey-rename-' + pk.id} name={'passkey_rename_' + pk.id} class="v-input" type="text" maxlength="64" aria-label={t('Passkey name')} bind:value={renameText} />
                <button type="button" class="v-btn" disabled={renamingBusy || !renameText.trim()} onclick={() => saveName(pk)}>{renamingBusy ? t('Saving…') : t('Save')}</button>
                <button type="button" class="v-btn-ghost" disabled={renamingBusy} onclick={() => (renamingId = 0)}>{t('Cancel')}</button>
              </div>
            {:else}
              <strong class="pk-name">{pk.name}</strong>
            {/if}
            <span class="pk-meta">{t('Works at')} {pk.origin} · {pk.algorithm}</span>
            <span class="pk-meta">{t('Added')} {when(pk.created_at)} · {pk.last_used_at ? t('Last used') + ' ' + when(pk.last_used_at) : t('Never used')}</span>
            {#if pk.clone_warning}
              <span class="pk-warn">{t('Blocked: this passkey may have been copied. Remove it and add a new one.')}</span>
            {:else if !pk.address_trusted}
              <span class="pk-warn">{t('This address is no longer trusted, so this passkey does not work until it is trusted again.')}</span>
            {:else if !pk.usable_here}
              <span class="pk-meta">{t('Not usable at the address you are on now.')}</span>
            {/if}
          </div>
          {#if renamingId !== pk.id}
            <div class="pk-row">
              <button type="button" class="v-btn-ghost" onclick={() => { renamingId = pk.id; renameText = pk.name; }}>{t('Rename')}</button>
              <button type="button" class="v-btn-ghost" class:pk-danger={removingId === pk.id} onclick={() => remove(pk)}>{removingId === pk.id ? t('Click again to remove') : t('Remove')}</button>
            </div>
          {/if}
        </li>
      {/each}
    </ul>

    {#if error}<p class="pk-warn" role="alert">{error}</p>{/if}

    {#if blocker}
      <p class="pk-sub">{passkeyBlockerMessage(blocker)}</p>
    {:else if !serverAvailable}
      <p class="pk-sub">
        {isOwner
          ? t('Passkeys are not set up for this address. Add this https address to Trusted Origins under Reverse Proxy & Self-Hosted Networking below, then open Vibarr there.')
          : t('Passkeys are not set up for this address. Ask the owner for the https address of this server.')}
      </p>
    {:else if items.length >= limit}
      <p class="pk-sub">{t('This account has the most passkeys it can hold. Remove one to add another.')}</p>
    {:else if canAdd}
      <form class="pk-add" onsubmit={add}>
        <label class="v-field" for="passkey-new-name">
          <span class="v-field-label">{t('Passkey name')}</span>
          <input id="passkey-new-name" name="passkey_new_name" class="v-input" type="text" maxlength="64" placeholder={t('For example: Laptop')} bind:value={newName} />
        </label>
        <label class="v-field" for="passkey-confirm-password">
          <span class="v-field-label">{t('Current password')}</span>
          <input id="passkey-confirm-password" name="passkey_confirm_password" class="v-input" type="password" autocomplete="current-password" bind:value={password} />
        </label>
        <label class="v-field" for="passkey-confirm-code">
          <span class="v-field-label">{t('Fresh authenticator code (required when 2FA is on)')}</span>
          <input id="passkey-confirm-code" name="passkey_confirm_code" class="v-input tnum" type="text" inputmode="numeric" autocomplete="one-time-code" maxlength="6" bind:value={code} />
        </label>
        <button type="submit" class="v-btn" disabled={busy || (!password && code.length !== 6)}>{busy ? t('Waiting for your device…') : t('Add a passkey')}</button>
      </form>
    {/if}
  {/if}
</section>

<style>
  .pk-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; margin-bottom: 12px; }
  .pk-top h3 { margin: 0; }
  .pk-sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .pk-list { list-style: none; margin: 10px 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
  .pk-item { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; padding: 10px 12px; border: 1px solid var(--border); border-radius: 10px; }
  .pk-main { display: flex; flex-direction: column; gap: 3px; min-width: 0; flex: 1 1 220px; }
  .pk-name, .pk-meta, .pk-warn { overflow-wrap: anywhere; }
  .pk-meta { font-size: 0.8rem; color: var(--muted); }
  .pk-warn { margin: 0; font-size: 0.82rem; color: #fca5a5; }
  .pk-row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  .pk-danger { border-color: #ef4444; color: #fca5a5; }
  .pk-add { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 10px; align-items: end; margin-top: 12px; }
</style>
