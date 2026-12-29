<script>
  import { onMount } from 'svelte';
  import { portal } from '../lib/portal.js';
  import { t } from '../lib/i18n.svelte.js';
  import { Trash2, X } from '@lucide/svelte';

  let { item, onCancel, onConfirm } = $props();

  let alsoFiles = $state(false);
  let cancelEl = $state(null);

  onMount(() => cancelEl?.focus());

  function submit(e) {
    e.preventDefault();
    onConfirm?.(alsoFiles);
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape') onCancel?.(); }} />

<div class="rt-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onCancel?.(); }}>
  <div class="rt-dialog" role="alertdialog" aria-modal="true" aria-labelledby="rt-title" aria-describedby="rt-body">
  <form class="rt-form" onsubmit={submit}>
    <div class="rt-head">
      <h3 id="rt-title">{t('Remove from your library:')} {item.title}{item.year ? ` (${item.year})` : ''}</h3>
      <button type="button" class="rt-close" aria-label={t('Close')} onclick={() => onCancel?.()}><X size={16} /></button>
    </div>
    <div class="rt-body" id="rt-body">
      {#if !alsoFiles}<p>{t('Vibarr stops tracking it and stops searching for it. Files already on disk are kept.')}</p>{/if}
      {#if item.pinned}<p>{t('This title is pinned.')}</p>{/if}
      <label class="rt-check" class:on={alsoFiles}>
        <input type="checkbox" id="rt-also-files" name="rt_also_files" bind:checked={alsoFiles} />
        <span>
          <strong>{t('Also delete its files')}</strong>
          <small>{t("Video files move to the library's recycle bin and are deleted for good after 7 days. Until then you can restore them there.")}</small>
        </span>
      </label>
    </div>
    <div class="rt-foot">
      <button type="button" class="v-btn-ghost" bind:this={cancelEl} onclick={() => onCancel?.()}>{t('Cancel')}</button>
      <button type="submit" class="v-btn-danger">
        <Trash2 size={14} /> {alsoFiles ? t('Remove and delete files') : t('Remove')}
      </button>
    </div>
  </form>
  </div>
</div>

<style>
  .rt-form { display: contents; }
  .rt-backdrop {
    position: fixed;
    inset: 0;
    z-index: 200;
    background: rgba(6, 10, 19, 0.78);
    display: grid;
    place-items: center;
    padding: 20px;
  }
  .rt-dialog {
    width: min(480px, 96vw);
    border-radius: 16px;
    background: linear-gradient(180deg, rgba(18, 28, 48, 0.98) 0%, rgba(12, 19, 34, 0.99) 100%);
    border: 1px solid rgba(248, 113, 113, 0.34);
    box-shadow: 0 28px 70px rgba(0, 0, 0, 0.65);
    overflow: hidden;
  }
  .rt-head {
    padding: 16px 18px 12px;
    border-bottom: 1px solid var(--stroke);
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
  }
  .rt-head h3 { margin: 0; font-size: 1rem; font-weight: 700; color: #f8fafc; overflow-wrap: anywhere; }
  .rt-close {
    width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.65);
    color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .rt-body { padding: 14px 18px; display: grid; gap: 10px; color: var(--text); font-size: 0.9rem; }
  .rt-body p { margin: 0; }
  .rt-check {
    display: flex; gap: 10px; align-items: flex-start; padding: 10px 12px; border-radius: 10px;
    border: 1px solid var(--stroke); background: var(--canvas); cursor: pointer;
  }
  .rt-check.on { border-color: rgba(248, 113, 113, 0.55); }
  .rt-check input { margin-top: 3px; }
  .rt-check span { display: grid; gap: 3px; }
  .rt-check small { color: var(--muted); font-size: 0.8rem; }
  .rt-foot {
    padding: 12px 18px 16px; display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap;
  }
</style>
