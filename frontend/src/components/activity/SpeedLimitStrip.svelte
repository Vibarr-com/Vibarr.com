<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Gauge } from '@lucide/svelte';
  import { formatSpeed } from './format.js';

  let { liveSpeedLimits = [], confirmBulkAction = '', speedInBits = false } = $props();

  const capped = $derived(liveSpeedLimits.filter((c) => !c.error && c.limit_kbps > 0));
  const alt = $derived(liveSpeedLimits.filter((c) => !c.error && c.alt_mode_active));
</script>

{#if capped.length > 0 || alt.length > 0 || confirmBulkAction}
  <div class="dl-sub-strip">
    {#if confirmBulkAction === 'pause_all'}
      <span class="v-pill amber">{t('Click the Pause ring again to confirm pausing all downloads')}</span>
    {:else if confirmBulkAction === 'resume_all'}
      <span class="v-pill emerald">{t('Click the Play ring again to confirm resuming all downloads')}</span>
    {/if}
    {#each capped as cl (cl.client_id)}
      <span class="v-pill indigo"><Gauge size={11} /> {cl.client_name}: {formatSpeed(cl.limit_kbps, speedInBits)}</span>
    {/each}
    {#each alt as cl (cl.client_id)}
      <span class="v-pill amber">{cl.client_name}: {t('Alt speed active')}</span>
    {/each}
  </div>
{/if}

<style>
  .dl-sub-strip {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    padding: 7px 20px;
    background: rgba(99, 102, 241, 0.1);
    border-bottom: 1px solid rgba(129, 140, 248, 0.22);
    font-size: 0.84rem;
  }
</style>
