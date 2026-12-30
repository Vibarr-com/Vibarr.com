<script>
  import { onMount } from 'svelte';
  import { Link2, RefreshCw, Trash2 } from '@lucide/svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';

  // companion: the workspace uses other apps, so the card also shows before the first one is connected.
  let { companion = false, onRefresh, onNotice } = $props();

  const kinds = [
    { id: 'radarr', name: 'Radarr', address: 'http://127.0.0.1:7878', connect: 'Connect Radarr' },
    { id: 'sonarr', name: 'Sonarr', address: 'http://127.0.0.1:8989', connect: 'Connect Sonarr' },
  ];

  let apps = $state([]);
  let kind = $state(kinds[0]);
  let address = $state(kinds[0].address);
  let apiKey = $state('');
  let busy = $state('');
  let error = $state('');

  function pick(id) {
    kind = kinds.find((k) => k.id === id) || kinds[0];
    address = kind.address;
    apiKey = '';
    error = '';
  }

  const plainAddress = (a) => a.trim().toLowerCase().replace(/^https?:\/\//, '').replace(/\/+$/, '');

  async function call(method, path, body) {
    const res = await fetch(path, {
      method,
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined,
    });
    const d = await res.json().catch(() => null);
    return { ok: res.ok && d !== null, d };
  }

  async function load() {
    const { ok, d } = await call('GET', '/api/v1/apps');
    if (ok) apps = d;
    else error = d?.detail || t('Could not load the connected apps.');
  }

  async function run(name, work) {
    if (busy) return;
    busy = name;
    error = '';
    try {
      await work();
    } catch {
      error = t('Network error');
    } finally {
      busy = '';
    }
  }

  function connect(event) {
    event?.preventDefault();
    const app = kind;
    const url = address.trim();
    const key = apiKey.trim();
    if (!url || !key) return;
    return run('connect', async () => {
      // Two entries for one app would send it every request twice.
      if (apps.some((a) => a.app_type === app.id && plainAddress(a.base_url) === plainAddress(url))) {
        error = tf('This {app} is already connected.', { app: app.name });
        return;
      }
      const probe = await call('POST', '/api/v1/bridge/test', { app: app.id, base_url: url, api_key: key });
      if (!probe.ok || !probe.d.ok) {
        error = probe.d?.detail || t('Could not connect.');
        return;
      }
      const saved = await call('POST', '/api/v1/apps', { app_type: app.id, name: app.name, base_url: url, api_key: key });
      if (!saved.ok) {
        error = saved.d?.detail || t('Could not connect.');
        return;
      }
      apiKey = '';
      await call('POST', `/api/v1/apps/${saved.d.id}/test`);
      onNotice?.(tf('{app} is connected.', { app: app.name }));
      await load();
      await onRefresh?.();
    });
  }

  function testApp(app) {
    return run(`test-${app.id}`, async () => {
      const { ok, d } = await call('POST', `/api/v1/apps/${app.id}/test`);
      if (ok) apps = apps.map((a) => (a.id === app.id ? d : a));
      else error = d?.detail || t('Could not connect.');
    });
  }

  async function removeApp(app) {
    if (busy) return;
    const yes = await confirmAction({
      title: t('Connected Apps'),
      message: tf('Remove {app}? Vibarr stops sending requests to it. Nothing changes in the app itself.', { app: `${app.name} (${app.base_url})` }),
      confirmLabel: t('Remove'),
      tone: 'warning',
    });
    if (!yes) return;
    return run(`remove-${app.id}`, async () => {
      const { ok, d } = await call('DELETE', `/api/v1/apps/${app.id}`);
      if (!ok) {
        error = d?.detail || t('Could not remove the app.');
        return;
      }
      await load();
      await onRefresh?.();
    });
  }

  onMount(() => load().catch(() => { error = t('Network error'); }));
</script>

{#if companion || apps.length > 0}
  <section class="v-card ca-card">
    <div>
      <h3>{t('Connected Apps')}</h3>
      <p class="ca-sub">{t('Approved movie requests are sent to Radarr and series requests to Sonarr. In Mixed Use this happens only while Vibarr has no indexer and downloader of its own.')}</p>
    </div>

    {#if apps.length === 0}
      <p class="ca-sub">{t('No app is connected yet.')}</p>
    {:else}
      <ul class="ca-list">
        {#each apps as app (app.id)}
          <li>
            <div class="ca-info">
              <strong data-no-i18n>{app.name}</strong>
              <code>{app.base_url}</code>
              {#if app.status === 'error' && app.last_error}<span class="ca-err">{app.last_error}</span>{/if}
            </div>
            {#if app.status === 'connected'}
              <span class="v-pill emerald">{t('Connected')}</span>
            {:else if app.status === 'error'}
              <span class="v-pill amber">{t('Needs attention')}</span>
            {/if}
            <button type="button" class="v-btn-ghost sm" disabled={Boolean(busy)} onclick={() => testApp(app)}>
              <RefreshCw size={13} /> {busy === `test-${app.id}` ? t('Checking…') : t('Test')}
            </button>
            <button type="button" class="v-btn-ghost sm" disabled={Boolean(busy)} onclick={() => removeApp(app)}>
              <Trash2 size={13} /> {t('Remove')}
            </button>
          </li>
        {/each}
      </ul>
    {/if}

    <form class="ca-form" onsubmit={connect}>
      <div class="ca-kinds">
        {#each kinds as k (k.id)}
          <button type="button" class="v-tile" class:selected={kind.id === k.id} aria-pressed={kind.id === k.id} disabled={Boolean(busy)} onclick={() => pick(k.id)}>
            <strong>{k.name}</strong>
          </button>
        {/each}
      </div>
      <div class="ca-fields">
        <label class="v-field">
          <span class="v-field-label">{tf('{app} address', { app: kind.name })}</span>
          <input id="connected-app-address" name="connected_app_address" class="v-input" type="text" inputmode="url" autocapitalize="off" spellcheck="false" bind:value={address} disabled={Boolean(busy)} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('API Key')}</span>
          <input id="connected-app-key" name="connected_app_key" class="v-input" type="password" autocomplete="new-password" placeholder={tf('{app}: Settings → General → API Key', { app: kind.name })} bind:value={apiKey} disabled={Boolean(busy)} required />
        </label>
      </div>
      {#if error}<div class="ca-err" role="alert">{error}</div>{/if}
      <div class="ca-foot">
        <button type="submit" class="v-btn" disabled={Boolean(busy) || !address.trim() || !apiKey.trim()}>
          <Link2 size={15} /> {busy === 'connect' ? t('Connecting…') : t(kind.connect)}
        </button>
      </div>
    </form>
  </section>
{/if}

<style>
  .ca-card { display: flex; flex-direction: column; gap: 14px; margin-bottom: 22px; }
  .ca-card h3 { margin: 0 0 4px; font-size: 1.04rem; }
  .ca-sub { margin: 0; font-size: 0.83rem; color: var(--muted); line-height: 1.45; }
  .ca-list { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 8px; }
  .ca-list li {
    display: flex; flex-wrap: wrap; align-items: center; gap: 10px;
    padding: 10px 12px; border-radius: 10px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .ca-info { flex: 1 1 220px; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
  .ca-info code { font-size: 0.78rem; color: var(--muted); overflow-wrap: anywhere; }
  .ca-err { font-size: 0.82rem; font-weight: 600; color: var(--coral); overflow-wrap: anywhere; }
  .ca-form { display: flex; flex-direction: column; gap: 12px; }
  .ca-kinds, .ca-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .ca-foot { display: flex; justify-content: flex-end; }
  @media (max-width: 720px) {
    .ca-fields { grid-template-columns: 1fr; }
  }
</style>
