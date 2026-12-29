<script>
  import { onMount } from 'svelte';
  import { Info, AlertTriangle, Wrench, ShieldAlert, Unlock, X } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';

  let { isOwner = false, authenticated = false, onNotice = null } = $props();

  let announcement = $state(null);
  let dismissedId = $state('');
  let lockdownActive = $state(false);
  let unlocking = $state(false);

  function readSessionDismissed(id) {
    if (!id) return false;
    try {
      return window.sessionStorage?.getItem(`vibarr_ann_dismissed_${id}`) === '1';
    } catch {
      return false;
    }
  }

  function dismissCurrent() {
    if (!announcement?.id) return;
    dismissedId = announcement.id;
    try {
      window.sessionStorage?.setItem(`vibarr_ann_dismissed_${announcement.id}`, '1');
    } catch {}
  }

  async function pollStatus() {
    if (!authenticated) return;
    try {
      const res = await fetch('/api/v1/system/announcement', { cache: 'no-store' });
      if (res.ok) {
        const d = await res.json().catch(() => null);
        if (d && typeof d === 'object') {
          const ann = d.announcement && typeof d.announcement === 'object' ? d.announcement : d;
          const msg = String(ann.message ?? ann.text ?? '').trim();
          const enabled = ann.enabled !== false && Boolean(msg);
          if (enabled) {
            const rawLevel = String(ann.level ?? ann.severity ?? ann.tone ?? ann.type ?? 'info').toLowerCase();
            const level = rawLevel === 'maintenance' || rawLevel === 'critical' || rawLevel === 'danger'
              ? 'maintenance'
              : rawLevel === 'warn' || rawLevel === 'warning'
                ? 'warn'
                : 'info';
            const id = String(ann.id || ann.updated_at || msg);
            announcement = {
              id,
              message: msg,
              title: String(ann.title || '').trim(),
              level,
              dismissible: ann.dismissible !== false,
            };
            if (readSessionDismissed(id)) {
              dismissedId = id;
            }
          } else {
            announcement = null;
          }

          if (typeof d.lockdown_active === 'boolean') {
            lockdownActive = d.lockdown_active;
          } else if (d.lockdown && typeof d.lockdown.enabled === 'boolean') {
            lockdownActive = d.lockdown.enabled;
          }
        }
      }
    } catch {}

    if (isOwner) {
      try {
        const lRes = await fetch('/api/v1/security/lockdown', { cache: 'no-store' });
        if (lRes.ok) {
          const ld = await lRes.json().catch(() => null);
          if (ld && typeof ld === 'object') {
            lockdownActive = Boolean(ld.enabled ?? ld.active ?? ld.lockdown_active);
          }
        }
      } catch {}
    }
  }

  async function liftLockdown() {
    if (unlocking) return;
    unlocking = true;
    try {
      const res = await fetch('/api/v1/security/lockdown', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: false }),
      });
      if (res.ok) {
        lockdownActive = false;
        onNotice?.(t('Server lockdown lifted. Member access and downloads resumed.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:lockdown-updated', { detail: { enabled: false } }));
        }
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not lift server lockdown.'));
      }
    } catch {
      onNotice?.(t('Network error lifting server lockdown.'));
    } finally {
      unlocking = false;
    }
  }

  onMount(() => {
    pollStatus();
    const timer = setInterval(() => {
      if (!document.hidden) pollStatus();
    }, 60000);
    const onVis = () => {
      if (!document.hidden) pollStatus();
    };
    const onRefresh = () => pollStatus();
    document.addEventListener('visibilitychange', onVis);
    window.addEventListener('vibarr:announcement-updated', onRefresh);
    window.addEventListener('vibarr:lockdown-updated', onRefresh);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', onVis);
      window.removeEventListener('vibarr:announcement-updated', onRefresh);
      window.removeEventListener('vibarr:lockdown-updated', onRefresh);
    };
  });

  const showAnnouncement = $derived(
    Boolean(announcement && announcement.message && (!announcement.dismissible || dismissedId !== announcement.id))
  );
</script>

{#if isOwner && lockdownActive}
  <div class="sab-lockdown" role="alert">
    <div class="sab-ld-text">
      <ShieldAlert size={17} />
      <strong>{t('Server Lockdown Active — Non-owner access & downloads frozen')}</strong>
    </div>
    <button
      type="button"
      class="sab-unlock-btn"
      disabled={unlocking}
      onclick={liftLockdown}
    >
      <Unlock size={14} />
      <span>{unlocking ? t('Unlocking…') : t('Unlock Server')}</span>
    </button>
  </div>
{/if}

{#if showAnnouncement && announcement}
  <div class="sab-bar tone-{announcement.level}" role="status">
    <span class="sab-ic" aria-hidden="true">
      {#if announcement.level === 'maintenance'}
        <Wrench size={15} />
      {:else if announcement.level === 'warn'}
        <AlertTriangle size={15} />
      {:else}
        <Info size={15} />
      {/if}
    </span>
    <div class="sab-body">
      {#if announcement.title}
        <strong class="sab-title">{announcement.title}:</strong>
      {/if}
      <span class="sab-msg">{announcement.message}</span>
    </div>
    {#if announcement.dismissible}
      <button
        type="button"
        class="sab-dismiss"
        aria-label={t('Dismiss announcement')}
        onclick={dismissCurrent}
      >
        <X size={15} />
      </button>
    {/if}
  </div>
{/if}

<style>
  .sab-lockdown {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 10px 14px;
    margin-bottom: 12px;
    border-radius: 11px;
    background: linear-gradient(90deg, rgba(153, 27, 27, 0.36), rgba(220, 38, 38, 0.22));
    border: 1px solid rgba(248, 113, 113, 0.65);
    color: #fee2e2;
    font-size: 0.83rem;
    box-shadow: 0 8px 24px rgba(153, 27, 27, 0.25);
  }
  .sab-ld-text {
    display: flex;
    align-items: center;
    gap: 9px;
    min-width: 0;
  }
  .sab-ld-text :global(svg) {
    flex-shrink: 0;
    color: #fca5a5;
  }
  .sab-unlock-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
    padding: 0 13px;
    border-radius: 8px;
    border: 1px solid rgba(254, 202, 202, 0.6);
    background: #dc2626;
    color: #ffffff;
    font-size: 0.78rem;
    font-weight: 700;
    cursor: pointer;
    flex-shrink: 0;
    transition: background 0.14s ease;
  }
  .sab-unlock-btn:hover:not(:disabled) {
    background: #b91c1c;
  }
  .sab-unlock-btn:disabled {
    opacity: 0.65;
    cursor: not-allowed;
  }

  .sab-bar {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 10px 14px;
    margin-bottom: 12px;
    border-radius: 11px;
    font-size: 0.84rem;
    line-height: 1.45;
  }
  .sab-bar.tone-info {
    background: rgba(99, 102, 241, 0.15);
    border: 1px solid rgba(129, 140, 248, 0.38);
    color: #e0e7ff;
  }
  .sab-bar.tone-warn {
    background: rgba(245, 158, 11, 0.14);
    border: 1px solid rgba(251, 191, 36, 0.42);
    color: #fef3c7;
  }
  .sab-bar.tone-maintenance {
    background: rgba(239, 68, 68, 0.15);
    border: 1px solid rgba(248, 113, 113, 0.45);
    color: #fecaca;
  }
  .sab-ic {
    display: grid;
    place-items: center;
    flex-shrink: 0;
  }
  .sab-body {
    flex: 1;
    min-width: 0;
    word-break: break-word;
  }
  .sab-title {
    margin-right: 5px;
  }
  .sab-msg {
    white-space: pre-wrap;
  }
  .sab-dismiss {
    width: 28px;
    height: 28px;
    border-radius: 7px;
    border: none;
    background: transparent;
    color: inherit;
    opacity: 0.78;
    display: grid;
    place-items: center;
    cursor: pointer;
    flex-shrink: 0;
  }
  .sab-dismiss:hover {
    opacity: 1;
    background: rgba(255, 255, 255, 0.08);
  }
</style>
