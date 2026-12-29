<script>
  import QRCode from 'qrcode';
  import { Heart, ExternalLink, Copy, Check, X, Send, Clock, Sparkles, Coins, QrCode } from '@lucide/svelte';
  import { t, tf } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';

  let {
    open = false,
    initialSupporter = null,
    expiredCredentials = null,
    user = null,
    onClose,
    onNotice,
  } = $props();

  const SUPPORTED_COINS = ['BTC', 'ETH', 'SOL', 'USDC', 'USDT', 'LTC', 'XMR', 'DOGE'];

  const PAYMENT_PROVIDERS = [
    { key: 'paypal', aliases: ['paypal', 'paypal_url', 'paypal_me'], label: 'PayPal', tone: 'indigo' },
    { key: 'stripe', aliases: ['stripe', 'stripe_url'], label: 'Stripe', tone: 'violet' },
    { key: 'kofi', aliases: ['kofi', 'ko_fi', 'ko-fi', 'kofi_url'], label: 'Ko-fi', tone: 'rose' },
    { key: 'cashapp', aliases: ['cashapp', 'cash_app', 'cashapp_url'], label: 'Cash App', tone: 'emerald' },
    { key: 'venmo', aliases: ['venmo', 'venmo_url'], label: 'Venmo', tone: 'sky' },
    { key: 'btcpay', aliases: ['btcpay', 'btcpay_url'], label: 'BTCPay', tone: 'amber' },
    { key: 'custom', aliases: ['custom', 'custom_url', 'custom_link', 'support_link_url'], label: 'Custom Link', tone: 'slate' },
  ];

  let loading = $state(false);
  let supporterData = $state(null);
  let selectedWalletIdx = $state(0);
  let qrDataUrl = $state('');
  let copiedAddress = $state(false);
  let copyTimer;

  let renewalNote = $state('');
  let sendingRenewal = $state(false);
  let renewalSent = $state(false);
  let renewalError = $state('');

  function isHttpsUrl(val) {
    return typeof val === 'string' && val.trim().startsWith('https://');
  }

  function fallbackTextareaCopy(text) {
    if (typeof document === 'undefined' || !document.body) return false;
    const ta = document.createElement('textarea');
    ta.value = String(text ?? '');
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '-9999px';
    ta.style.left = '-9999px';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    try {
      ta.focus({ preventScroll: true });
      ta.select();
      ta.setSelectionRange(0, ta.value.length);
      return document.execCommand('copy');
    } catch {
      return false;
    } finally {
      ta.remove();
    }
  }

  async function copyWalletAddress(address) {
    if (!address) return;
    let ok = false;
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText && typeof window !== 'undefined' && window.isSecureContext) {
      try {
        await navigator.clipboard.writeText(address);
        ok = true;
      } catch {}
    }
    if (!ok) {
      ok = fallbackTextareaCopy(address);
    }
    if (!ok && typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      try {
        await navigator.clipboard.writeText(address);
        ok = true;
      } catch {}
    }
    if (ok) {
      copiedAddress = true;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => { copiedAddress = false; }, 2000);
      onNotice?.(t('Wallet address copied to clipboard.'));
    } else {
      onNotice?.(t('Copy blocked by browser — select and copy the address manually.'));
    }
  }

  function normalizeTiers(raw) {
    const src = raw?.tiers ?? raw?.suggested_tiers;
    const list = [];
    const tierDefaults = [
      { key: '30d', label: '30 Days', days: 30 },
      { key: '90d', label: '90 Days', days: 90 },
      { key: '1yr', label: '1 Year', days: 365 },
    ];
    if (Array.isArray(src)) {
      for (const item of src) {
        if (!item || item.enabled === false) continue;
        const amount = String(item.amount ?? item.price ?? item.suggested ?? '').trim();
        const label = String(item.label ?? item.name ?? item.key ?? item.id ?? '').trim();
        if (!amount && !label) continue;
        list.push({
          key: String(item.key || item.id || label),
          label: label || 'Access Tier',
          amount,
          note: String(item.note ?? item.description ?? '').trim(),
          days: Number(item.days) || 0,
        });
      }
    } else if (src && typeof src === 'object') {
      for (const def of tierDefaults) {
        const entry = src[def.key];
        if (!entry) continue;
        if (typeof entry === 'string' || typeof entry === 'number') {
          const val = String(entry).trim();
          if (val) list.push({ key: def.key, label: def.label, amount: val, note: '', days: def.days });
        } else if (typeof entry === 'object' && entry.enabled !== false) {
          const amount = String(entry.amount ?? entry.price ?? entry.value ?? '').trim();
          const label = String(entry.label ?? def.label).trim();
          if (amount || entry.note) {
            list.push({
              key: def.key,
              label,
              amount,
              note: String(entry.note ?? entry.description ?? '').trim(),
              days: Number(entry.days) || def.days,
            });
          }
        }
      }
    }
    return list;
  }

  function normalizePaymentLinks(raw) {
    if (!raw || typeof raw !== 'object') return [];
    const out = [];
    const seenUrls = new Set();
    const linksObj = (raw.links && typeof raw.links === 'object' && !Array.isArray(raw.links))
      ? raw.links
      : (raw.payment_links && typeof raw.payment_links === 'object' && !Array.isArray(raw.payment_links))
        ? raw.payment_links
        : (raw.methods && typeof raw.methods === 'object' && !Array.isArray(raw.methods))
          ? raw.methods
          : {};

    for (const p of PAYMENT_PROVIDERS) {
      let url = '';
      let customLabel = '';
      for (const alias of p.aliases) {
        const candidate = linksObj[alias] ?? raw[alias];
        if (typeof candidate === 'string' && candidate.trim()) {
          url = candidate.trim();
          break;
        }
        if (candidate && typeof candidate === 'object' && typeof candidate.url === 'string' && candidate.url.trim()) {
          url = candidate.url.trim();
          customLabel = String(candidate.label || '').trim();
          break;
        }
      }
      if (p.key === 'custom' && !customLabel) {
        customLabel = String(linksObj.custom_label ?? raw.custom_label ?? raw.support_link_label ?? '').trim();
      }
      if (isHttpsUrl(url) && !seenUrls.has(url)) {
        seenUrls.add(url);
        out.push({
          key: p.key,
          label: customLabel || p.label,
          url,
          tone: p.tone,
        });
      }
    }

    const arrCandidates = Array.isArray(raw.links)
      ? raw.links
      : Array.isArray(raw.payment_links)
        ? raw.payment_links
        : Array.isArray(raw.methods)
          ? raw.methods
          : [];
    for (const item of arrCandidates) {
      if (!item || typeof item !== 'object' || item.enabled === false) continue;
      const url = typeof item.url === 'string' ? item.url.trim() : '';
      if (!isHttpsUrl(url) || seenUrls.has(url)) continue;
      seenUrls.add(url);
      const kind = String(item.key || item.provider || item.type || 'custom').toLowerCase();
      const matched = PAYMENT_PROVIDERS.find((p) => p.key === kind || p.aliases.includes(kind));
      out.push({
        key: matched?.key || kind,
        label: String(item.label || matched?.label || 'Support Link').trim(),
        url,
        tone: matched?.tone || 'slate',
      });
    }
    return out;
  }

  function normalizeWallets(raw) {
    if (!raw || typeof raw !== 'object') return [];
    const src = raw.crypto_wallets ?? raw.wallets ?? raw.crypto;
    const out = [];
    if (Array.isArray(src)) {
      for (const w of src) {
        if (!w || typeof w !== 'object' || w.enabled === false) continue;
        const coin = String(w.coin ?? w.symbol ?? w.currency ?? '').trim().toUpperCase();
        const address = String(w.address ?? '').trim();
        if (!coin || !address) continue;
        out.push({
          coin,
          address,
          network: String(w.network ?? w.chain ?? '').trim(),
          note: String(w.label ?? w.note ?? '').trim(),
        });
      }
    } else if (src && typeof src === 'object') {
      for (const coin of SUPPORTED_COINS) {
        const entry = src[coin] ?? src[coin.toLowerCase()];
        if (!entry) continue;
        if (typeof entry === 'string' && entry.trim()) {
          out.push({ coin, address: entry.trim(), network: '', note: '' });
        } else if (typeof entry === 'object' && entry.enabled !== false && typeof entry.address === 'string' && entry.address.trim()) {
          out.push({
            coin,
            address: entry.address.trim(),
            network: String(entry.network ?? entry.chain ?? '').trim(),
            note: String(entry.label ?? entry.note ?? '').trim(),
          });
        }
      }
    }
    return out;
  }

  const normalized = $derived.by(() => {
    const raw = supporterData || initialSupporter || {};
    return {
      headline: String(raw.headline || raw.title || 'Support & Renew Server Access').trim(),
      message: String(raw.message || raw.description || '').trim(),
      tiers: normalizeTiers(raw),
      links: normalizePaymentLinks(raw),
      wallets: normalizeWallets(raw),
    };
  });

  const activeWallet = $derived(normalized.wallets[selectedWalletIdx] || normalized.wallets[0] || null);

  $effect(() => {
    if (!open) return;
    renewalError = '';
    renewalSent = false;
    copiedAddress = false;
    selectedWalletIdx = 0;
    if (initialSupporter) {
      supporterData = initialSupporter;
    }
    let cancelled = false;
    loading = !initialSupporter;
    fetch('/api/v1/supporter/public')
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (cancelled || !d) return;
        supporterData = d.supporter && typeof d.supporter === 'object' ? { ...d, ...d.supporter } : d;
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) loading = false;
      });
    return () => {
      cancelled = true;
      clearTimeout(copyTimer);
    };
  });

  $effect(() => {
    if (!open || !activeWallet?.address) {
      qrDataUrl = '';
      return;
    }
    let cancelled = false;
    QRCode.toDataURL(activeWallet.address, { margin: 1, width: 180 })
      .then((url) => {
        if (!cancelled) qrDataUrl = url;
      })
      .catch(() => {
        if (!cancelled) qrDataUrl = '';
      });
    return () => {
      cancelled = true;
    };
  });

  async function submitRenewalNotification(e) {
    e.preventDefault();
    if (sendingRenewal) return;
    sendingRenewal = true;
    renewalError = '';
    try {
      const isExpiredLogin = Boolean(expiredCredentials?.username && expiredCredentials?.password);
      const endpoint = isExpiredLogin ? '/api/v1/auth/renewal-notify' : '/api/v1/supporter/renewal-request';
      const payload = isExpiredLogin
        ? {
            username: expiredCredentials.username,
            password: expiredCredentials.password,
            note: renewalNote.trim(),
          }
        : { note: renewalNote.trim() };

      const res = await fetch(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        renewalError = t(data.detail || 'Could not send renewal notice right now.');
        return;
      }
      renewalSent = true;
      renewalNote = '';
      onNotice?.(t('Server owner notified of your renewal.'));
    } catch {
      renewalError = t('Network error sending renewal notification.');
    } finally {
      sendingRenewal = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => { if (open && e.key === 'Escape' && !sendingRenewal) onClose?.(); }} />

{#if open}
  <div
    class="sup-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget && !sendingRenewal) onClose?.(); }}
  >
    <div class="v-card sup-modal" role="dialog" aria-modal="true" aria-labelledby="supporter-modal-title">
      <header class="sup-head">
        <div class="sup-head-ic"><Heart size={18} /></div>
        <div class="sup-head-txt">
          <p class="v-kicker" style="margin:0;">
            {expiredCredentials ? t('ACCOUNT ACCESS EXPIRED') : user?.in_grace ? t('GRACE PERIOD RENEWAL') : t('SERVER SUPPORTER PORTAL')}
          </p>
          <h3 id="supporter-modal-title">{t(normalized.headline)}</h3>
        </div>
        <button type="button" class="sup-close" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={16} />
        </button>
      </header>

      {#if expiredCredentials}
        <div class="sup-alert coral" role="status">
          <Clock size={15} />
          <span>{tf('Signed-in access for {name} has expired. Complete a renewal option below and notify the server owner to restore access.', { name: expiredCredentials.username })}</span>
        </div>
      {:else if user?.in_grace}
        <div class="sup-alert amber" role="status">
          <Clock size={15} />
          <span>{t('Your account is currently in its grace window. Renew below to avoid any interruption.')}</span>
        </div>
      {/if}

      {#if normalized.message}
        <p class="sup-message">{normalized.message}</p>
      {/if}

      {#if loading && normalized.links.length === 0 && normalized.wallets.length === 0}
        <p class="sup-loading">{t('Loading support options…')}</p>
      {/if}

      <!-- Suggested Access Tiers -->
      {#if normalized.tiers.length > 0}
        <section class="sup-section" aria-label={t('Suggested Tiers')}>
          <span class="sup-sec-label"><Sparkles size={13} /> {t('Suggested Access Tiers')}</span>
          <div class="sup-tiers">
            {#each normalized.tiers as tier (tier.key)}
              <div class="sup-tier-card">
                <span class="sup-tier-name">{tier.label}</span>
                {#if tier.amount}
                  <strong class="sup-tier-amt tnum">{tier.amount}</strong>
                {/if}
                {#if tier.note}
                  <span class="sup-tier-note">{tier.note}</span>
                {/if}
              </div>
            {/each}
          </div>
        </section>
      {/if}

      <!-- 1-Click HTTPS-Validated Payment Links -->
      {#if normalized.links.length > 0}
        <section class="sup-section" aria-label={t('Payment Methods')}>
          <span class="sup-sec-label">{t('1-Click Support & Payment Links')}</span>
          <div class="sup-links-grid">
            {#each normalized.links as method (method.key + method.url)}
              {#if method.url && method.url.startsWith('https://')}
                <a
                  href={method.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  class="sup-pay-btn tone-{method.tone}"
                >
                  <span>{method.label}</span>
                  <ExternalLink size={14} />
                </a>
              {/if}
            {/each}
          </div>
        </section>
      {/if}

      <!-- Crypto Wallets with Live QR Code -->
      {#if normalized.wallets.length > 0}
        <section class="sup-section" aria-label={t('Crypto Wallets')}>
          <span class="sup-sec-label"><Coins size={13} /> {t('Crypto Wallets')}</span>
          <div class="sup-coin-pills" role="group" aria-label={t('Select cryptocurrency')}>
            {#each normalized.wallets as w, idx (w.coin + ':' + idx)}
              <button
                type="button"
                class="sup-coin-pill"
                class:active={selectedWalletIdx === idx}
                aria-pressed={selectedWalletIdx === idx}
                onclick={() => { selectedWalletIdx = idx; copiedAddress = false; }}
              >
                <span>{w.coin}</span>
                {#if w.network}
                  <em class="sup-net-mini">{w.network}</em>
                {/if}
              </button>
            {/each}
          </div>

          {#if activeWallet}
            <div class="sup-wallet-card">
              <div class="sup-qr-frame">
                {#if qrDataUrl}
                  <img src={qrDataUrl} alt="{activeWallet.coin} QR" width="148" height="148" />
                {:else}
                  <div class="sup-qr-placeholder"><QrCode size={28} /></div>
                {/if}
              </div>
              <div class="sup-wallet-body">
                <div class="sup-wallet-top">
                  <strong class="sup-coin-title">{activeWallet.coin}</strong>
                  <span class="v-pill indigo">{activeWallet.network || t('Mainnet')}</span>
                  {#if activeWallet.note}
                    <span class="sup-wallet-note">{activeWallet.note}</span>
                  {/if}
                </div>
                <code class="sup-wallet-addr mono">{activeWallet.address}</code>
                <button
                  type="button"
                  class="v-btn sm-b sup-copy-btn"
                  onclick={() => copyWalletAddress(activeWallet.address)}
                >
                  {#if copiedAddress}
                    <Check size={14} /> {t('Copied Address')}
                  {:else}
                    <Copy size={14} /> {t('Copy Wallet Address')}
                  {/if}
                </button>
              </div>
            </div>
          {/if}
        </section>
      {/if}

      <!-- Notify Server Owner Renewal Form -->
      <form class="sup-renew-form" onsubmit={submitRenewalNotification}>
        <label class="sup-renew-lbl" for="supporter-renewal-note">
          <Send size={13} />
          <span>{t('Notify Server Owner I Sent a Renewal')}</span>
        </label>
        {#if renewalSent}
          <div class="sup-alert emerald" role="status">
            <Check size={15} />
            <span>{t('Your renewal notification has been sent to the server owner.')}</span>
          </div>
        {:else}
          {#if renewalError}
            <div class="sup-alert coral" role="alert">{renewalError}</div>
          {/if}
          <div class="sup-renew-row">
            <input
              id="supporter-renewal-note"
              name="supporter_renewal_note"
              class="v-input"
              type="text"
              maxlength="240"
              placeholder={t('Optional note (method, tier, or reference ID)…')}
              bind:value={renewalNote}
            />
            <button type="submit" class="v-btn sup-send-btn" disabled={sendingRenewal}>
              <Send size={14} />
              <span>{sendingRenewal ? t('Sending…') : t('Notify Owner')}</span>
            </button>
          </div>
        {/if}
      </form>
    </div>
  </div>
{/if}

<style>
  .sup-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1250;
    background: rgba(2, 6, 23, 0.76);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 16px;
    overflow-y: auto;
  }
  .sup-modal {
    width: min(580px, 100%);
    max-height: calc(100vh - 32px);
    overflow-y: auto;
    padding: 22px;
    display: flex;
    flex-direction: column;
    gap: 16px;
    background: rgba(13, 20, 36, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.3);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.7);
  }
  .sup-head {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .sup-head-ic {
    width: 40px;
    height: 40px;
    border-radius: 12px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    background: linear-gradient(135deg, rgba(236, 72, 153, 0.22), rgba(99, 102, 241, 0.28));
    border: 1px solid rgba(244, 114, 182, 0.45);
    color: #fbcfe8;
  }
  .sup-head-txt {
    flex: 1;
    min-width: 0;
  }
  .sup-head-txt h3 {
    margin: 2px 0 0;
    font-size: 1.12rem;
    color: #f8fafc;
  }
  .sup-close {
    width: 36px;
    height: 36px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    flex-shrink: 0;
  }
  .sup-close:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #ffffff;
  }
  .sup-message {
    margin: 0;
    font-size: 0.88rem;
    line-height: 1.55;
    color: #cbd5e1;
    white-space: pre-wrap;
  }
  .sup-loading {
    margin: 0;
    font-size: 0.84rem;
    color: #94a3b8;
  }
  .sup-alert {
    display: flex;
    align-items: center;
    gap: 9px;
    padding: 10px 13px;
    border-radius: 10px;
    font-size: 0.82rem;
    line-height: 1.45;
  }
  .sup-alert.amber {
    background: rgba(245, 158, 11, 0.14);
    border: 1px solid rgba(245, 158, 11, 0.4);
    color: #fde68a;
  }
  .sup-alert.coral {
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(239, 68, 68, 0.45);
    color: #fecaca;
  }
  .sup-alert.emerald {
    background: rgba(34, 197, 94, 0.14);
    border: 1px solid rgba(34, 197, 94, 0.4);
    color: #bbf7d0;
  }
  .sup-section {
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .sup-sec-label {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.74rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: #94a3b8;
  }
  .sup-tiers {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 9px;
  }
  .sup-tier-card {
    padding: 11px 12px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(129, 140, 248, 0.24);
    display: flex;
    flex-direction: column;
    gap: 3px;
  }
  .sup-tier-name {
    font-size: 0.75rem;
    font-weight: 700;
    color: #a5b4fc;
  }
  .sup-tier-amt {
    font-size: 1.05rem;
    color: #f8fafc;
  }
  .sup-tier-note {
    font-size: 0.72rem;
    color: #94a3b8;
  }
  .sup-links-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
    gap: 8px;
  }
  .sup-pay-btn {
    display: inline-flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 40px;
    padding: 0 14px;
    border-radius: 10px;
    font-size: 0.84rem;
    font-weight: 700;
    text-decoration: none;
    border: 1px solid rgba(129, 140, 248, 0.35);
    background: rgba(30, 41, 59, 0.75);
    color: #f8fafc;
    transition: transform 0.12s ease, border-color 0.14s ease, background 0.14s ease;
  }
  .sup-pay-btn:hover {
    transform: translateY(-1px);
    border-color: rgba(165, 180, 252, 0.75);
    background: rgba(99, 102, 241, 0.25);
  }
  .sup-pay-btn.tone-emerald { border-color: rgba(52, 211, 153, 0.4); background: rgba(16, 185, 129, 0.14); color: #d1fae5; }
  .sup-pay-btn.tone-amber { border-color: rgba(251, 191, 36, 0.4); background: rgba(245, 158, 11, 0.14); color: #fef3c7; }
  .sup-pay-btn.tone-rose { border-color: rgba(244, 114, 182, 0.42); background: rgba(236, 72, 153, 0.14); color: #fce7f3; }
  .sup-pay-btn.tone-sky { border-color: rgba(56, 189, 248, 0.4); background: rgba(14, 165, 233, 0.14); color: #e0f2fe; }
  .sup-pay-btn.tone-violet { border-color: rgba(167, 139, 250, 0.42); background: rgba(139, 92, 246, 0.16); color: #ede9fe; }

  .sup-coin-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .sup-coin-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 32px;
    padding: 0 12px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    font-size: 0.77rem;
    font-weight: 700;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .sup-coin-pill:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #ffffff;
  }
  .sup-coin-pill.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.8);
    color: #e0e7ff;
  }
  .sup-net-mini {
    font-style: normal;
    font-size: 0.66rem;
    opacity: 0.75;
  }
  .sup-wallet-card {
    display: flex;
    align-items: center;
    gap: 14px;
    padding: 13px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .sup-qr-frame {
    width: 156px;
    height: 156px;
    border-radius: 10px;
    background: #ffffff;
    padding: 4px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
  }
  .sup-qr-frame img {
    display: block;
    width: 148px;
    height: 148px;
    border-radius: 6px;
  }
  .sup-qr-placeholder {
    color: #0f172a;
    display: grid;
    place-items: center;
  }
  .sup-wallet-body {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .sup-wallet-top {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .sup-coin-title {
    font-size: 0.96rem;
    color: #f8fafc;
  }
  .sup-wallet-note {
    font-size: 0.75rem;
    color: #94a3b8;
  }
  .sup-wallet-addr {
    display: block;
    padding: 9px 10px;
    border-radius: 8px;
    background: rgba(2, 6, 23, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.16);
    color: #e2e8f0;
    font-size: 0.77rem;
    word-break: break-all;
    line-height: 1.4;
  }
  .sup-copy-btn {
    align-self: flex-start;
    height: 34px;
    font-size: 0.79rem;
  }
  .sup-renew-form {
    padding-top: 13px;
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .sup-renew-lbl {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.81rem;
    font-weight: 700;
    color: #e2e8f0;
  }
  .sup-renew-row {
    display: flex;
    gap: 8px;
  }
  .sup-renew-row .v-input {
    flex: 1;
    min-width: 0;
  }
  .sup-send-btn {
    flex-shrink: 0;
    height: 38px;
    padding: 0 14px;
    font-size: 0.81rem;
  }

  @media (max-width: 560px) {
    .sup-tiers {
      grid-template-columns: 1fr;
    }
    .sup-wallet-card {
      flex-direction: column;
      align-items: stretch;
    }
    .sup-qr-frame {
      align-self: center;
    }
    .sup-copy-btn {
      width: 100%;
      justify-content: center;
    }
    .sup-renew-row {
      flex-direction: column;
    }
    .sup-send-btn {
      width: 100%;
      justify-content: center;
      min-height: 42px;
    }
  }
</style>
