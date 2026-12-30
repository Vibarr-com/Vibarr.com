<script>
  import { onMount } from 'svelte';
  import { t } from '../lib/i18n.svelte.js';

  let { kind = 'movie', id, name, value = $bindable('') } = $props();

  let options = $state([]);
  let defaultId = $state('');

  onMount(async () => {
    try {
      const res = await fetch('/api/v1/library/roots');
      if (!res.ok) return;
      const d = await res.json();
      const roots = Array.isArray(d.roots) ? d.roots : [];
      options = roots.filter((r) => r.media_kind === 'any' || r.media_kind === kind);
      defaultId = (kind === 'tv' ? d.default_tv_id : d.default_movie_id) || '';
      if (!value || !options.some((r) => r.id === value)) value = defaultId;
    } catch {
      options = [];
    }
  });
</script>

{#if options.length > 1}
  <div class="v-field">
    <label class="v-field-label" for={id}>Library folder</label>
    <select id={id} name={name} class="v-input" bind:value>
      {#each options as r (r.id)}
        <option value={r.id}>{r.label}{r.id === defaultId ? ` (${t('default')})` : ''}{r.online === false ? ` · ${t('Offline')}` : ''}</option>
      {/each}
    </select>
  </div>
{/if}
