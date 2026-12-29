<script>
  import { onMount } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { registerUnsaved } from '../../lib/unsavedGuard.js';

  let { dirty = false, saving = false, onSave, onDiscard } = $props();

  onMount(() => registerUnsaved(() => dirty));

  // A card with a blur or transform would trap a fixed bar inside itself, so the bar lives at the page level.
  function atPageLevel(node) {
    (node.closest('.osw-body') || document.body).appendChild(node);
    return { destroy() { node.remove(); } };
  }
</script>

<svelte:window onbeforeunload={(e) => { if (dirty) { e.preventDefault(); e.returnValue = ''; } }} />

<div class="save-host" use:atPageLevel>
{#if dirty}
  <div class="save-bar" role="region" aria-label={t('Unsaved changes')}>
    <span class="save-msg"><span class="dirty-dot"></span> {t('Unsaved changes')}</span>
    <div class="btn-row">
      <button type="button" class="v-btn-ghost" onclick={() => onDiscard?.()} disabled={saving}>{t('Discard')}</button>
      <button type="button" class="v-btn" onclick={() => onSave?.()} disabled={saving}>{saving ? t('Saving…') : t('Save Changes')}</button>
    </div>
  </div>
{/if}
</div>

<style>
  .save-host { display: contents; }
  .btn-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .dirty-dot { width: 9px; height: 9px; border-radius: 50%; background: var(--gold); display: inline-block; box-shadow: 0 0 8px var(--gold-glow); }
  .save-bar {
    position: fixed;
    left: 50%;
    bottom: 22px;
    transform: translateX(-50%);
    z-index: 50;
    display: flex;
    align-items: center;
    gap: 18px;
    padding: 11px 16px 11px 20px;
    border-radius: 14px;
    background: rgba(11, 24, 44, 0.95);
    backdrop-filter: blur(18px);
    border: 1px solid var(--gold);
    box-shadow: 0 18px 46px rgba(0, 0, 0, 0.65), 0 0 28px var(--gold-glow);
    color: #f3f7fc;
  }
  .save-msg { display: inline-flex; align-items: center; gap: 9px; font-size: 0.86rem; font-weight: 600; }
  /* Up to 900 px the bottom tab bar is shown: sit above it, clear of the notch side. */
  @media (max-width: 900px) {
    .save-bar {
      left: max(12px, env(safe-area-inset-left, 0px)); right: max(12px, env(safe-area-inset-right, 0px));
      transform: none; gap: 10px; padding: 9px 10px 9px 14px;
      justify-content: space-between; flex-wrap: wrap;
      bottom: calc(var(--mobile-tabbar-h, 56px) + 12px + env(safe-area-inset-bottom, 0px));
    }
    /* Long translations: the message wraps first, then the buttons drop below it, then their text wraps. */
    .save-msg { flex: 1 1 min-content; }
    .save-bar .btn-row { flex-wrap: nowrap; gap: 8px; min-width: 0; margin-left: auto; }
    .save-bar .btn-row > button { height: auto; min-height: 36px; min-width: 0; padding: 4px 12px; white-space: normal; }
  }
</style>
