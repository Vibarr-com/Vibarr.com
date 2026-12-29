<script>
  import { onMount } from 'svelte';
  import { ShieldAlert, ShieldCheck, Save } from '@lucide/svelte';
  import { t } from '../../lib/i18n.svelte.js';

  let { onNotice = null } = $props();

  let enabled = $state(true);
  let maxPerMin = $state(20);
  let coolOffSec = $state(60);
  let activeBlocked = $state(0);
  let loading = $state(true);
  let loaded = $state(false);
  let saving = $state(false);
  let err = $state('');

  async function load() {
    loading = true;
    err = '';
    try {
      const res = await fetch('/api/v1/security/external-cooloff');
      if (res.ok) {
        const d = await res.json();
        const p = d.policy || {};
        enabled = p.enabled !== false;
        maxPerMin = Number(p.max_requests_per_min) || 20;
        coolOffSec = Number(p.cooloff_seconds) || 60;
        activeBlocked = Number(d.active_blocked) || 0;
        loaded = true;
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || `${t('Could not load external cool-off policy.')} (HTTP ${res.status})`;
      }
    } catch {
      err = t('Could not load external cool-off policy.');
    } finally {
      loading = false;
    }
  }

  async function save(e) {
    e.preventDefault();
    if (saving || !loaded) return;
    saving = true;
    err = '';
    try {
      const res = await fetch('/api/v1/security/external-cooloff', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          enabled,
          max_requests_per_min: Number(maxPerMin) || 20,
          cooloff_seconds: Number(coolOffSec) || 60,
        }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not save cool-off settings.');
        return;
      }
      const d = await res.json();
      if (d.policy) {
        enabled = d.policy.enabled !== false;
        maxPerMin = Number(d.policy.max_requests_per_min) || maxPerMin;
        coolOffSec = Number(d.policy.cooloff_seconds) || coolOffSec;
      }
      activeBlocked = Number(d.active_blocked) || 0;
      onNotice?.(t('External IP cool-off policy saved.'));
    } catch {
      err = t('Network error. Please try again.');
    } finally {
      saving = false;
    }
  }

  onMount(load);
</script>

<section class="v-card ec-card">
  <div class="ec-head">
    <div>
      <h3>{t('External IP Cool-Off & Edge Defense')}</h3>
      <p class="ec-sub">
        {t('Automatically applies progressive cool-off timeouts (1× → 5× → 15×) to non-private internet IPs that probe, brute-force, or hammer stream endpoints, while keeping local LAN devices uninterrupted.')}
      </p>
    </div>
    <span class="v-pill" class:emerald={enabled} class:amber={!enabled}>
      <ShieldCheck size={12} /> {enabled ? t('Active') : t('Paused')} · {activeBlocked} {t('cooled off')}
    </span>
  </div>

  <div class="ec-notice" role="note">
    <ShieldAlert size={16} />
    <div>
      <strong>{t('Defense-in-Depth Responsibility:')}</strong>
      {t('Built-in cool-off timeouts are one layer of protection — they do not replace network-level security. If you expose Vibarr outside your home network, you are responsible for adding layers of defense: HTTPS via a reverse proxy, Cloudflare Tunnel / Tailscale / WireGuard VPN, strong passwords with 2FA or Passkeys, and strict firewall rules.')}
    </div>
  </div>

  {#if err}<div class="ec-err" role="alert">{err}</div>{/if}

  <form class="ec-form" onsubmit={save}>
    <div class="ec-toggle">
      <div>
        <strong>{t('Enable Non-Private IP Cool-Off')}</strong>
        <p class="ec-sub">{t('Enforce automatic cooldown penalties on external public IPs while allowing RFC1918 private LAN addresses.')}</p>
      </div>
      <label class="v-switch">
        <input id="sec-cooloff-enabled" name="sec_cooloff_enabled" type="checkbox" aria-label={t('Enable Non-Private IP Cool-Off')} bind:checked={enabled} disabled={loading || !loaded} />
        <span class="v-switch-track"></span>
      </label>
    </div>

    <div class="ec-grid">
      <label class="v-field">
        <span class="v-field-label">{t('Max Requests / Minute (External IP)')}</span>
        <input id="sec-cooloff-max" name="sec_cooloff_max" class="v-input" type="number" min="5" max="120" bind:value={maxPerMin} disabled={loading || !loaded || !enabled} />
      </label>
      <label class="v-field">
        <span class="v-field-label">{t('Initial Cool-Off Timeout (Seconds)')}</span>
        <input id="sec-cooloff-sec" name="sec_cooloff_sec" class="v-input" type="number" min="30" max="1800" step="10" bind:value={coolOffSec} disabled={loading || !loaded || !enabled} />
      </label>
    </div>

    <div class="ec-acts">
      <button type="submit" class="v-btn sm-b" disabled={loading || !loaded || saving}>
        <Save size={14} /> {saving ? t('Saving…') : t('Save Cool-Off Policy')}
      </button>
    </div>
  </form>
</section>

<style>
  .ec-card { display: flex; flex-direction: column; gap: 14px; }
  .ec-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .ec-head h3 { margin: 2px 0 4px; font-size: 1.04rem; font-weight: 700; }
  .ec-sub { margin: 0; font-size: 0.83rem; color: var(--muted); line-height: 1.45; }
  .ec-notice {
    display: flex; align-items: flex-start; gap: 10px; padding: 12px 14px;
    border-radius: 11px; background: rgba(245, 165, 36, 0.10);
    border: 1px solid rgba(245, 165, 36, 0.32); color: #fde68a;
    font-size: 0.82rem; line-height: 1.48;
  }
  .ec-notice :global(svg) { flex-shrink: 0; margin-top: 2px; color: #f5a524; }
  .ec-err {
    padding: 9px 12px; border-radius: 9px; font-size: 0.82rem; font-weight: 600;
    background: var(--coral-soft); border: 1px solid rgba(235, 87, 87, 0.35); color: var(--coral);
  }
  .ec-form { display: flex; flex-direction: column; gap: 12px; }
  .ec-toggle {
    display: flex; justify-content: space-between; align-items: center; gap: 14px;
    padding: 12px 14px; border-radius: 11px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .ec-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .ec-acts { display: flex; justify-content: flex-end; }
</style>
