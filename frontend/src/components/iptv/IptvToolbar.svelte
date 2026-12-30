<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Radio, RefreshCw } from '@lucide/svelte';

  let { liveChannelName = '', loading = false, onRefresh } = $props();
</script>

{#if liveChannelName}
  <div class="tv-live-pill" title={liveChannelName}>
    <span class="tv-live-dot" aria-hidden="true"></span>
    <Radio size={12} />
    <span class="tv-live-name">{liveChannelName}</span>
  </div>
{/if}

<button
  type="button"
  class="tv-icon-btn"
  disabled={loading}
  onclick={() => onRefresh?.()}
  title={t('Refresh')}
  aria-label={t('Refresh')}
>
  <RefreshCw size={14} class={loading ? 'tv-spin' : ''} />
</button>

<style>
  .tv-live-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 30px;
    padding: 0 10px;
    border-radius: 999px;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.32);
    color: #6ee7b7;
    font-size: 0.78rem;
    font-weight: 600;
    max-width: 220px;
  }
  .tv-live-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: #34d399;
    box-shadow: 0 0 8px rgba(52, 211, 153, 0.85);
    flex-shrink: 0;
  }
  .tv-live-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .tv-icon-btn {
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
  .tv-icon-btn:hover:not(:disabled) {
    border-color: rgba(52, 211, 153, 0.45);
    color: #f8fafc;
  }
  .tv-icon-btn:disabled {
    opacity: 0.5;
    cursor: default;
  }
  :global(.tv-spin) {
    animation: tv-rot 0.85s linear infinite;
  }
  @keyframes tv-rot {
    to { transform: rotate(360deg); }
  }
  @media (max-width: 900px) {
    .tv-live-pill { max-width: 140px; }
  }
  @media (max-width: 420px) {
    .tv-live-pill { display: none; }
  }
  @media (pointer: coarse) {
    .tv-icon-btn { width: 40px; height: 40px; }
  }
</style>
