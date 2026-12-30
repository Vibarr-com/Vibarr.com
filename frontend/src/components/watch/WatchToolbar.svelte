<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { FolderOpen, RefreshCw } from '@lucide/svelte';

  let { isOwner = false, loading = false, onRescan, onOpenRoots } = $props();
</script>

{#if isOwner && onOpenRoots}
  <button
    type="button"
    class="wa-act-btn"
    onclick={() => onOpenRoots?.()}
    title={t('Root Folders & Paths')}
    aria-label={t('Root Folder')}
  >
    <FolderOpen size={14} />
    <span class="wa-act-lbl">{t('Root Folder')}</span>
  </button>
{/if}
<button
  type="button"
  class="wa-icon-btn"
  disabled={loading}
  onclick={() => onRescan?.()}
  title={t('Rescan')}
  aria-label={t('Rescan')}
>
  <RefreshCw size={14} class={loading ? 'wa-spin' : ''} />
</button>

<style>
  .wa-act-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
    padding: 0 11px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .wa-act-btn:hover {
    border-color: rgba(129, 140, 248, 0.4);
    color: #f8fafc;
  }
  .wa-icon-btn {
    width: 32px;
    height: 32px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .wa-icon-btn:hover:not(:disabled) {
    border-color: rgba(129, 140, 248, 0.4);
    color: #f8fafc;
  }
  .wa-icon-btn:disabled {
    opacity: 0.5;
    cursor: default;
  }
  :global(.wa-spin) {
    animation: wa-rot 0.85s linear infinite;
  }
  @keyframes wa-rot {
    to { transform: rotate(360deg); }
  }
  @media (max-width: 720px) {
    .wa-act-lbl { display: none; }
    .wa-act-btn { width: 34px; padding: 0; justify-content: center; }
  }
  @media (pointer: coarse) {
    .wa-act-btn, .wa-icon-btn { height: 40px; min-width: 40px; }
  }
</style>
