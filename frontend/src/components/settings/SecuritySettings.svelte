<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { CheckCircle2, KeyRound } from '@lucide/svelte';
  import { session } from '../../lib/stores/workspace.svelte.js';
  import { ui } from '../../lib/stores/ui.svelte.js';
  import PasskeyPanel from '../PasskeyPanel.svelte';
  import CloudflareGuide from '../CloudflareGuide.svelte';
  import RemoteAccessCard from '../RemoteAccessCard.svelte';
  import TwoFactorCard from './TwoFactorCard.svelte';
  import ReverseProxyCard from './ReverseProxyCard.svelte';
  import ExternalCoolOffCard from './ExternalCoolOffCard.svelte';

  let {
    isOwner = true, compactMobile = false, onShowDesktopAdmin = null, ledger = [],
    totpEnabled = $bindable(false), onNotice,
  } = $props();

  const isKid = $derived(session.user?.role === 'kid');
</script>

{#if isOwner}
<div class="v-page-head">
  <div>
    <h2>{t('2FA & Privacy')}</h2>
    <p>{t('Two-step sign-in, a recovery key, passkeys, and a list of every outside service Vibarr contacts.')}</p>
  </div>
</div>
{:else}
<div class="v-page-head">
  <div>
    <p class="v-kicker">{t('MY ACCOUNT')}</p>
    <h2>{t('Account & sign-in')}</h2>
    <p>{session.user?.username}</p>
  </div>
</div>
{/if}

<div class="s-stack">
  {#if !isOwner}
    <section class="v-card pw-card">
      <div>
        <h3>{t('Password')}</h3>
        {#if isKid}<p class="sub">{t('Ask the owner to change this password.')}</p>{/if}
      </div>
      {#if !isKid}
        <button type="button" class="v-btn-ghost" onclick={() => (ui.showAccountSecurity = true)}><KeyRound size={14} /> {t('Change password')}</button>
      {/if}
    </section>
  {/if}

  {#if !isKid}
    <TwoFactorCard bind:totpEnabled {onNotice} />

    <PasskeyPanel {isOwner} {onNotice} />
  {/if}
  {#if isOwner}
    <ExternalCoolOffCard {onNotice} />
    <RemoteAccessCard showProxySettings={!compactMobile} />
    <div id="secure-tunnel-settings"><CloudflareGuide {onNotice} /></div>
  {/if}

  <!-- Reverse Proxy & Self-Hosted Networking (Owner Only; collapsed in Mobile Companion Mode) -->
  {#if isOwner && compactMobile}
    <section class="v-card mobile-compact-note">
      <div>
        <strong>Desktop Networking Tools Hidden on Phone</strong>
        <p class="sub" style="margin:3px 0 0;">Reverse Proxy configuration and the Network Ledger stay hidden in Mobile Companion mode to keep phone screens clean.</p>
      </div>
      {#if onShowDesktopAdmin}
        <button type="button" class="v-btn-ghost xs-act" onclick={onShowDesktopAdmin}>Show All Desktop Settings</button>
      {/if}
    </section>
  {:else if isOwner}
  <ReverseProxyCard {onNotice} />

  <section class="v-card">
    <div class="card-top">
      <div>
        <h3>Network Ledger</h3>
        <p class="sub">Every outside host Vibarr contacts is listed below. Vibarr sends no analytics or crash reports. Without any setup it contacts TMDB (api.themoviedb.org) for movie and TV details, Apple iTunes Search (itunes.apple.com) for theme previews, and vibarr.com or github.com to check for updates, which you can switch off under Settings → General. Browsers load posters from image.tmdb.org. Everything else only happens after you set it up or ask for it.</p>
      </div>
      <span class="v-pill emerald tnum">{ledger.length} {t('External Hosts')}</span>
    </div>
    {#if ledger.length === 0}
      <div class="probe-banner ok">
        <CheckCircle2 size={16} />
        <span>No outside hosts contacted yet.</span>
      </div>
    {:else}
      <div class="inst-list">
        {#each ledger as item}
          <div class="inst-row">
            <div class="inst-left">
              <span class="status-dot ok"></span>
              <div>
                <strong>{item.host}</strong>
                <span class="inst-meta">{item.purpose}</span>
              </div>
            </div>
            <span class="v-pill tnum">{item.call_count} {t('calls')}</span>
          </div>
        {/each}
      </div>
    {/if}
  </section>
  {/if}
</div>

<style>
  .xs-act {
    height: 28px;
    padding: 0 10px;
    font-size: 0.75rem;
  }
  .s-stack { display: flex; flex-direction: column; gap: 18px; }
  .card-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    margin-bottom: 16px;
  }
  .card-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .sub { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.45; }
  .inst-list { display: flex; flex-direction: column; gap: 9px; }
  .inst-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    padding: 12px 14px;
    border-radius: 11px;
    background: var(--canvas);
    border: 1px solid var(--stroke);
  }
  .inst-left { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .inst-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 2px; word-break: break-all; }
  .status-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; background: var(--dim); }
  .status-dot.ok { background: var(--emerald); box-shadow: 0 0 8px rgba(56, 189, 125, 0.7); }
  .probe-banner {
    margin-top: 12px;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 11px 14px;
    border-radius: 10px;
    font-size: 0.85rem;
    font-weight: 600;
    background: var(--coral-soft);
    border: 1px solid rgba(235, 87, 87, 0.35);
    color: var(--coral);
  }
  .probe-banner.ok {
    background: var(--emerald-soft);
    border-color: rgba(56, 189, 125, 0.35);
    color: var(--emerald-text);
  }
  @media (max-width: 640px) {
    .card-top { flex-wrap: wrap; }
  }
  @media (max-width: 480px) {
    .inst-row { flex-wrap: wrap; }
  }
  @media (pointer: coarse) {
    .xs-act { min-height: 44px; min-width: 44px; }
  }
  .pw-card { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .pw-card h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .mobile-compact-note { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; border-style: dashed; }
</style>
