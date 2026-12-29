<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Zap } from '@lucide/svelte';
  import { fmtSize } from './convert.js';

  let { totalSavedBytes = 0, hwLabel = '', hwReady = false, onOpenGpus } = $props();
</script>

{#if totalSavedBytes > 0}
  <span class="cv-saved-chip tnum" title={t('Space saved so far')}>
    ↓ {fmtSize(totalSavedBytes)}
  </span>
{/if}
{#if hwLabel}
  <button
    type="button"
    class="cv-hw-chip"
    class:hw-ok={hwReady}
    onclick={() => onOpenGpus?.()}
    title={t('GPUs & Workers')}
  >
    <span class="cv-hw-dot" aria-hidden="true"></span>
    <Zap size={12} />
    <span>{hwLabel}</span>
  </button>
{/if}

<style>
  .cv-saved-chip {
    display: inline-flex;
    align-items: center;
    height: 26px;
    padding: 0 9px;
    border-radius: 999px;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(16, 185, 129, 0.34);
    color: #6ee7b7;
    font-size: 0.72rem;
    font-weight: 700;
    white-space: nowrap;
  }
  .cv-hw-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 28px;
    padding: 0 10px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.76);
    color: #cbd5e1;
    font-size: 0.73rem;
    font-weight: 700;
    white-space: nowrap;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .cv-hw-chip:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #f8fafc;
  }
  .cv-hw-chip.hw-ok {
    border-color: rgba(16, 185, 129, 0.35);
    background: rgba(16, 185, 129, 0.1);
    color: #a7f3d0;
  }
  .cv-hw-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: #f59e0b;
    flex-shrink: 0;
  }
  .cv-hw-chip.hw-ok .cv-hw-dot {
    background: #10b981;
    box-shadow: 0 0 8px rgba(16, 185, 129, 0.7);
  }
  @media (max-width: 520px) {
    .cv-saved-chip { display: none; }
  }
  @media (pointer: coarse) {
    .cv-hw-chip { height: 40px; padding: 0 12px; }
  }
</style>
