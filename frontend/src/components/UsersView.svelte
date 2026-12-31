<script>
  import { onDestroy, onMount } from 'svelte';
  import QRCode from 'qrcode';
  import { getLang, t, roleLabel, tf } from '../lib/i18n.svelte.js';
  import { copyText } from './settings/clipboard.js';
  import {
    Users, Plus, Trash2, ShieldCheck, Search, X, Check, Link2, Copy, Mail, KeyRound,
    Pause, Play, SlidersHorizontal, Clock, Zap, Download, Home, UserCheck, CalendarClock,
    Baby, LogOut, Film, Tv, Heart, QrCode, Bell, ShieldAlert, Unlock, Moon, RotateCw, Coins, Sparkles, Image,
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';
  import AccountSecurityModal from './AccountSecurityModal.svelte';
  import { session } from '../lib/stores/workspace.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { portal } from '../lib/portal.js';

  const quotaOptions = [
    { value: 0, label: 'Unlimited' },
    { value: 3, label: '3 requests / week' },
    { value: 5, label: '5 requests / week (Recommended)' },
    { value: 10, label: '10 requests / week' },
    { value: 25, label: '25 requests / week' },
  ];

  const inviteExpiryOptions = [
    { value: 24, label: '24 hours' },
    { value: 72, label: '3 days (Recommended)' },
    { value: 168, label: '7 days' },
    { value: 336, label: '14 days' },
    { value: 720, label: '30 days' },
  ];

  const inviteMaxUsesOptions = [
    { value: 1, label: '1 use (Single person)' },
    { value: 3, label: '3 uses' },
    { value: 5, label: '5 uses (Family / group)' },
    { value: 10, label: '10 uses' },
  ];

  const accountExpiryDaysOptions = [
    { value: 0, label: 'Never expires' },
    { value: 7, label: '7 days' },
    { value: 30, label: '30 days' },
    { value: 90, label: '90 days' },
  ];

  const ACCOUNT_PRESETS = [
    {
      id: 'household',
      label: 'Household Member',
      summary: 'Unlimited · Auto-Approve · 3 streams',
      icon: Home,
      role: 'member',
      quota: 0,
      quotaPeriod: 'weekly',
      autoApprove: true,
      onDemand: true,
      download: false,
      maxStreams: 3,
      expiresDays: 0,
      maxRating: 'PG',
    },
    {
      id: 'friend',
      label: 'Trusted Friend',
      summary: '10/wk · Auto-Approve · 2 streams',
      icon: UserCheck,
      role: 'member',
      quota: 10,
      quotaPeriod: 'weekly',
      autoApprove: true,
      onDemand: true,
      download: false,
      maxStreams: 2,
      expiresDays: 0,
      maxRating: 'PG',
    },
    {
      id: 'guest',
      label: '30-Day Guest',
      summary: '5/wk · Manual · 1 stream · 30d',
      icon: CalendarClock,
      role: 'member',
      quota: 5,
      quotaPeriod: 'weekly',
      autoApprove: false,
      onDemand: true,
      download: false,
      maxStreams: 1,
      expiresDays: 30,
      maxRating: 'PG',
    },
    {
      id: 'kid',
      label: 'Kid / Child-Safe',
      summary: '5/wk · Allowlist · PG · 1 stream',
      icon: Baby,
      role: 'kid',
      quota: 5,
      quotaPeriod: 'weekly',
      autoApprove: false,
      onDemand: false,
      download: false,
      maxStreams: 1,
      expiresDays: 0,
      maxRating: 'PG',
    },
  ];

  let { deliveryMode = 'both', onBack, onNotice } = $props();

  let serverDeliveryMode = $state('');
  const onDemandEnabled = $derived((serverDeliveryMode || deliveryMode || 'both') !== 'download');

  let users = $state([]);
  let invites = $state([]);
  let publicOrigin = $state('');
  let emailEnabled = $state(false);
  let hasTrustedOrigin = $state(false);
  let loadError = $state('');
  let passwordTarget = $state(null);
  let showCreate = $state(false);
  let showInvite = $state(false);

  // Search & role filter bar state
  let userSearch = $state('');
  let roleFilter = $state('all'); // 'all' | 'owner' | 'member' | 'kid' | 'paused' | 'expiring' | 'renewal'

  function isUserExpiringOrGrace(u) {
    if (!u || u.role === 'owner') return false;
    if (u.in_grace || u.expired) return true;
    if (!u.expires_at) return false;
    const ms = new Date(u.expires_at).getTime();
    if (Number.isNaN(ms)) return false;
    return ms - Date.now() <= 7 * 86400 * 1000;
  }

  function hasRenewalRequest(u) {
    return Boolean(u?.renewal_requested_at && String(u.renewal_requested_at).trim());
  }

  function parseUserCurfew(u) {
    const fallback = { enabled: false, bedtime_start: '21:00', wake_time: '07:00', daily_limit_minutes: 0, tz: '' };
    if (!u) return fallback;
    let obj = null;
    if (u.curfew && typeof u.curfew === 'object') {
      obj = u.curfew;
    } else if (typeof u.curfew_json === 'string' && u.curfew_json.trim()) {
      try { obj = JSON.parse(u.curfew_json); } catch {}
    }
    if (!obj || typeof obj !== 'object') return fallback;
    // While enabled, blank times mean a daily limit without a bedtime.
    return {
      enabled: Boolean(obj.enabled),
      bedtime_start: String(obj.start_hhmm || obj.bedtime_start || obj.start || (obj.enabled ? '' : '21:00')).slice(0, 5),
      wake_time: String(obj.end_hhmm || obj.wake_time || obj.end || (obj.enabled ? '' : '07:00')).slice(0, 5),
      daily_limit_minutes: Math.max(0, Number(obj.daily_limit_min ?? obj.daily_limit_minutes ?? obj.daily_minutes ?? 0) || 0),
      tz: String(obj.tz || ''),
    };
  }

  const ownerCount = $derived(users.filter((u) => u.role === 'owner').length);
  const roleCounts = $derived.by(() => {
    let owner = 0;
    let member = 0;
    let kid = 0;
    let paused = 0;
    let expiring = 0;
    let renewal = 0;
    for (const u of users) {
      if (u.role === 'owner') owner++;
      else if (u.role === 'member') member++;
      else if (u.role === 'kid') kid++;
      if (u.disabled) paused++;
      if (isUserExpiringOrGrace(u)) expiring++;
      if (hasRenewalRequest(u)) renewal++;
    }
    return { all: users.length, owner, member, kid, paused, expiring, renewal };
  });

  const filteredUsers = $derived.by(() => {
    const q = userSearch.trim().toLowerCase();
    return users.filter((u) => {
      if (roleFilter === 'paused') {
        if (!u.disabled) return false;
      } else if (roleFilter === 'expiring') {
        if (!isUserExpiringOrGrace(u)) return false;
      } else if (roleFilter === 'renewal') {
        if (!hasRenewalRequest(u)) return false;
      } else if (roleFilter !== 'all' && u.role !== roleFilter) {
        return false;
      }
      if (!q) return true;
      return (u.username || '').toLowerCase().includes(q)
        || (u.email || '').toLowerCase().includes(q)
        || (u.renewal_note || '').toLowerCase().includes(q);
    });
  });

  const activeInvites = $derived(invites.filter((x) => !x.revoked && !x.expired && x.uses < x.max_uses));

  let defaultHouseholdQuota = $state(5);
  let createPreset = $state('');
  let newUsername = $state('');
  let newEmail = $state('');
  let newPassword = $state('');
  let newRole = $state('member');
  let newQuota = $state(5);
  let newQuotaPeriod = $state('weekly');
  let newMaxStreams = $state(0);
  let newExpiresAt = $state('');
  let newAutoApprove = $state(false);
  let newCanStreamOnDemand = $state(false);
  let newCanDownload = $state(false);
  let newCanViewPhotos = $state(false);
  let newMaxRating = $state('PG');
  let creatingUser = $state(false);

  // Unified Manage User Modal state
  let manageUser = $state(null);
  let manageEmail = $state('');
  let manageRole = $state('member');
  let manageMaxRating = $state('PG');
  let manageQuota = $state(5);
  let manageQuotaPeriod = $state('weekly');
  let manageMaxStreams = $state(0);
  let manageExpiresAt = $state('');
  let manageGraceDays = $state(-1);
  let manageCurfewEnabled = $state(false);
  let manageCurfewStart = $state('21:00');
  let manageCurfewWake = $state('07:00');
  let manageCurfewDailyMin = $state(0);
  let manageAutoApprove = $state(false);
  let manageCanStreamOnDemand = $state(false);
  let manageCanDownload = $state(false);
  let manageCanViewPhotos = $state(false);
  let savingManage = $state(false);
  let revokingSessions = $state(false);
  let extendingUserId = $state(0);

  // Invite QR code modal state
  let createdInviteQrDataUrl = $state('');
  let qrModalInvite = $state(null);
  let qrModalUrl = $state('');
  let qrModalDataUrl = $state('');

  // Owner Supporter, Announcements, Sleep Cap & Lockdown Modal state
  const SUPPORTED_COINS = ['BTC', 'ETH', 'SOL', 'USDC', 'USDT', 'LTC', 'XMR', 'DOGE'];
  let showOpsModal = $state(false);
  let opsTab = $state('supporter'); // 'supporter' | 'sleep' | 'announcement' | 'lockdown'
  let opsLoading = $state(false);
  let opsSaving = $state(false);
  let supLoadFailed = $state(false);

  // Supporter config state
  let supEnabled = $state(false);
  let supHeadline = $state('Support & Renew Server Access');
  let supMessage = $state('');
  let supDefaultGraceDays = $state(3);
  let supPaypalUrl = $state('');
  let supStripeUrl = $state('');
  let supKofiUrl = $state('');
  let supCashappUrl = $state('');
  let supVenmoUrl = $state('');
  let supBtcpayUrl = $state('');
  let supCustomLabel = $state('');
  let supCustomUrl = $state('');
  let supTiers = $state([
    { key: '30d', label: '30 Days', amount: '', days: 30, enabled: true },
    { key: '90d', label: '90 Days', amount: '', days: 90, enabled: true },
    { key: '1yr', label: '1 Year', amount: '', days: 365, enabled: true },
  ]);
  let supWallets = $state([]);
  let supWalletQrs = $state({});
  let supWebhookEnabled = $state(false);
  let supWebhookSecret = $state('');
  let supHasWebhookSecret = $state(false);
  let rotatingWebhookSecret = $state(false);
  let supWelcomeSteps = $state([]);

  // Admin Unattended Sleep / Binge Cap Policy state (disabled by default)
  let sleepPolicyEnabled = $state(false);
  let sleepMinMinutes = $state(30);
  let sleepMaxIdleMinutes = $state(120);

  // Server-Wide Announcement & Safe-to-Restart state
  let annEnabled = $state(false);
  let annLevel = $state('info');
  let annDismissible = $state(true);
  let annMessage = $state('');
  let activeStreamsCount = $state(0);

  // Panic / Lockdown state
  let lockdownActive = $state(false);
  let lockdownKickSessions = $state(true);
  let lockdownReason = $state('');
  let lockdownBusy = $state(false);

  $effect(() => {
    if (!createdInviteURL) {
      createdInviteQrDataUrl = '';
      return;
    }
    let cancelled = false;
    QRCode.toDataURL(createdInviteURL, { margin: 1, width: 164 })
      .then((u) => { if (!cancelled) createdInviteQrDataUrl = u; })
      .catch(() => { if (!cancelled) createdInviteQrDataUrl = ''; });
    return () => { cancelled = true; };
  });

  $effect(() => {
    if (!showOpsModal || opsTab !== 'supporter') return;
    let cancelled = false;
    (async () => {
      /** @type {Record<number, string>} */
      const next = {};
      for (let i = 0; i < supWallets.length; i++) {
        const addr = String(supWallets[i]?.address || '').trim();
        if (addr) {
          try {
            next[i] = await QRCode.toDataURL(addr, { margin: 1, width: 120 });
          } catch {}
        }
      }
      if (!cancelled) supWalletQrs = next;
    })();
    return () => { cancelled = true; };
  });

  async function extendUserAccess(u, days, label) {
    if (!u || extendingUserId === u.id) return;
    extendingUserId = u.id;
    try {
      const res = await fetch(`/api/v1/users/${u.id}/extend`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ days }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        if (manageUser?.id === u.id && d.expires_at) {
          manageExpiresAt = String(d.expires_at).slice(0, 10);
        }
        onNotice?.(tf('Extended access for {name} by {dur}.', { name: u.username, dur: label }));
        await loadUsers();
      } else {
        onNotice?.(d.detail || t('Could not extend account expiration.'));
      }
    } catch {
      onNotice?.(t('Network error extending account expiration.'));
    } finally {
      if (extendingUserId === u.id) extendingUserId = 0;
    }
  }

  async function openInviteQr(inv) {
    let url = String(inv?.join_url || '').trim();
    if (!url && inv?.code) {
      const base = publicOrigin || (typeof window !== 'undefined' ? window.location.origin : '');
      url = `${base}/#join/${inv.code}`;
    }
    if (!url && createdInviteId === inv?.id && createdInviteURL) {
      url = createdInviteURL;
    }
    qrModalInvite = inv;
    qrModalUrl = url;
    qrModalDataUrl = '';
    if (url) {
      try {
        qrModalDataUrl = await QRCode.toDataURL(url, { margin: 1, width: 220 });
      } catch {}
    }
  }

  async function loadOpsHub() {
    opsLoading = true;
    try {
      const [supRes, annRes, ldRes] = await Promise.all([
        fetch('/api/v1/supporter/config').catch(() => null),
        fetch('/api/v1/system/announcement', { cache: 'no-store' }).catch(() => null),
        fetch('/api/v1/security/lockdown', { cache: 'no-store' }).catch(() => null),
      ]);

      let supObj = null;
      if (supRes && supRes.ok) supObj = await supRes.json().catch(() => null);
      // Without the stored values the forms would show blanks, and saving them would erase the real ones.
      supLoadFailed = !supObj || typeof supObj !== 'object';
      if (supObj && typeof supObj === 'object') {
        const s = supObj.supporter && typeof supObj.supporter === 'object' ? { ...supObj, ...supObj.supporter } : supObj;
        supEnabled = Boolean(s.enabled);
        supHeadline = String(s.headline || 'Support & Renew Server Access');
        supMessage = String(s.message || '');
        if (typeof s.default_grace_days === 'number') supDefaultGraceDays = s.default_grace_days;
        else if (typeof s.grace_days === 'number') supDefaultGraceDays = s.grace_days;

        const links = (s.links && typeof s.links === 'object' && !Array.isArray(s.links))
          ? s.links
          : (s.payment_links && typeof s.payment_links === 'object' && !Array.isArray(s.payment_links))
            ? s.payment_links
            : {};
        supPaypalUrl = String(links.paypal ?? s.paypal_url ?? '');
        supStripeUrl = String(links.stripe ?? s.stripe_url ?? '');
        supKofiUrl = String(links.kofi ?? s.kofi_url ?? '');
        supCashappUrl = String(links.cashapp ?? s.cashapp_url ?? '');
        supVenmoUrl = String(links.venmo ?? s.venmo_url ?? '');
        supBtcpayUrl = String(links.btcpay ?? s.btcpay_url ?? '');
        supCustomLabel = String(links.custom_label ?? s.custom_label ?? '');
        supCustomUrl = String(links.custom ?? s.custom_url ?? '');

        if (Array.isArray(s.tiers) && s.tiers.length > 0) {
          supTiers = s.tiers.map((tr) => ({
            key: String(tr.key || tr.id || '30d'),
            label: String(tr.label || tr.key || 'Tier'),
            amount: String(tr.amount ?? tr.price ?? ''),
            days: Number(tr.days) || 30,
            enabled: tr.enabled !== false,
          }));
        } else if (s.tiers && typeof s.tiers === 'object') {
          supTiers = [
            { key: '30d', label: s.tiers['30d']?.label || '30 Days', amount: String(s.tiers['30d']?.amount ?? s.tiers['30d'] ?? ''), days: Number(s.tiers['30d']?.days) || 30, enabled: s.tiers['30d']?.enabled !== false },
            { key: '90d', label: s.tiers['90d']?.label || '90 Days', amount: String(s.tiers['90d']?.amount ?? s.tiers['90d'] ?? ''), days: Number(s.tiers['90d']?.days) || 90, enabled: s.tiers['90d']?.enabled !== false },
            { key: '1yr', label: s.tiers['1yr']?.label || '1 Year', amount: String(s.tiers['1yr']?.amount ?? s.tiers['1yr'] ?? ''), days: Number(s.tiers['1yr']?.days) || 365, enabled: s.tiers['1yr']?.enabled !== false },
          ];
        }

        const rawWallets = s.crypto_wallets ?? s.wallets;
        if (Array.isArray(rawWallets)) {
          supWallets = rawWallets.map((w) => ({
            coin: String(w.coin || w.symbol || 'BTC').toUpperCase(),
            network: String(w.network || ''),
            address: String(w.address || ''),
          }));
        } else if (rawWallets && typeof rawWallets === 'object') {
          supWallets = Object.entries(rawWallets)
            .filter(([, v]) => v)
            .map(([k, v]) => (typeof v === 'string'
              ? { coin: k.toUpperCase(), network: '', address: v }
              : { coin: k.toUpperCase(), network: String(v.network || ''), address: String(v.address || '') }));
        }

        supWebhookEnabled = Boolean(s.webhook_enabled ?? s.auto_renewal_enabled);
        supWebhookSecret = String(s.webhook_secret ?? s.hmac_secret ?? '');
        supHasWebhookSecret = Boolean(s.has_webhook_secret || supWebhookSecret);

        if (Array.isArray(s.welcome_steps)) {
          supWelcomeSteps = s.welcome_steps.map((st) => (typeof st === 'string'
            ? { title: '', body: st }
            : { title: String(st.title || ''), body: String(st.body || st.description || '') }));
        }

        if (s.sleep_policy && typeof s.sleep_policy === 'object') {
          sleepPolicyEnabled = Boolean(s.sleep_policy.enabled);
          const minMins = Number(s.sleep_policy.min_minutes) || 0;
          const maxIdle = Number(s.sleep_policy.max_idle_minutes) || 0;
          // A policy that was never set up keeps the suggested values.
          if (sleepPolicyEnabled || minMins > 0 || maxIdle > 0) {
            sleepMinMinutes = minMins;
            sleepMaxIdleMinutes = maxIdle;
          }
        }
      }

      if (annRes && annRes.ok) {
        const ad = await annRes.json().catch(() => null);
        if (ad && typeof ad === 'object') {
          const ann = ad.announcement && typeof ad.announcement === 'object' ? ad.announcement : ad;
          annMessage = String(ann.message ?? ann.text ?? '');
          annEnabled = ann.enabled !== false && Boolean(annMessage);
          const lv = String(ann.level ?? ann.severity ?? 'info').toLowerCase();
          annLevel = lv === 'warn' || lv === 'maintenance' ? lv : 'info';
          annDismissible = ann.dismissible !== false;
          if (typeof ad.active_streams === 'number') activeStreamsCount = ad.active_streams;
          else if (typeof ann.active_streams === 'number') activeStreamsCount = ann.active_streams;
        }
      }

      if (ldRes && ldRes.ok) {
        const ld = await ldRes.json().catch(() => null);
        if (ld && typeof ld === 'object') {
          lockdownActive = Boolean(ld.enabled ?? ld.active ?? ld.lockdown_active);
          if (typeof ld.reason === 'string') lockdownReason = ld.reason;
          if (typeof ld.active_streams === 'number') activeStreamsCount = ld.active_streams;
        }
      }
    } finally {
      opsLoading = false;
    }
  }

  function openOpsHub(initial = 'supporter') {
    opsTab = initial;
    showOpsModal = true;
    loadOpsHub();
  }

  async function saveSupporterConfig(e) {
    e.preventDefault();
    if (opsSaving || supLoadFailed) return;
    const urlPairs = [
      ['PayPal', supPaypalUrl],
      ['Stripe', supStripeUrl],
      ['Ko-fi', supKofiUrl],
      ['Cash App', supCashappUrl],
      ['Venmo', supVenmoUrl],
      ['BTCPay', supBtcpayUrl],
      [t('Custom Link'), supCustomUrl],
    ];
    for (const [label, raw] of urlPairs) {
      const trimmed = raw.trim();
      if (trimmed && !trimmed.startsWith('https://')) {
        onNotice?.(tf('{name} URL must start with https://', { name: label }));
        return;
      }
    }
    opsSaving = true;
    try {
      const cleanWallets = supWallets
        .map((w) => ({
          coin: String(w.coin || 'BTC').trim().toUpperCase(),
          network: String(w.network || '').trim(),
          address: String(w.address || '').trim(),
        }))
        .filter((w) => w.coin && w.address);

      const cleanSteps = supWelcomeSteps
        .map((st) => ({ title: String(st.title || '').trim(), body: String(st.body || '').trim() }))
        .filter((st) => st.title || st.body);

      const payload = {
        enabled: supEnabled,
        headline: supHeadline.trim(),
        message: supMessage.trim(),
        default_grace_days: Math.max(0, Math.min(30, Number(supDefaultGraceDays) || 0)),
        paypal_url: supPaypalUrl.trim(),
        stripe_url: supStripeUrl.trim(),
        kofi_url: supKofiUrl.trim(),
        cashapp_url: supCashappUrl.trim(),
        venmo_url: supVenmoUrl.trim(),
        btcpay_url: supBtcpayUrl.trim(),
        custom_label: supCustomLabel.trim(),
        custom_url: supCustomUrl.trim(),
        links: {
          paypal: supPaypalUrl.trim(),
          stripe: supStripeUrl.trim(),
          kofi: supKofiUrl.trim(),
          cashapp: supCashappUrl.trim(),
          venmo: supVenmoUrl.trim(),
          btcpay: supBtcpayUrl.trim(),
          custom_label: supCustomLabel.trim(),
          custom: supCustomUrl.trim(),
        },
        tiers: supTiers.map((tr) => ({
          key: tr.key,
          label: String(tr.label || tr.key).trim(),
          amount: String(tr.amount || '').trim(),
          days: Math.max(1, Number(tr.days) || 30),
          enabled: Boolean(tr.enabled),
        })),
        crypto_wallets: cleanWallets,
        wallets: cleanWallets,
        webhook_enabled: supWebhookEnabled,
        welcome_steps: cleanSteps,
      };

      let res = await fetch('/api/v1/supporter/config', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (res.status === 405) {
        res = await fetch('/api/v1/supporter/config', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        });
      }
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        if (d.webhook_secret) {
          supWebhookSecret = d.webhook_secret;
          supHasWebhookSecret = true;
        }
        onNotice?.(t('Supporter & onboarding configuration saved.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:supporter-updated'));
        }
      } else {
        onNotice?.(d.detail || t('Could not save supporter configuration.'));
      }
    } catch {
      onNotice?.(t('Network error saving supporter configuration.'));
    } finally {
      opsSaving = false;
    }
  }

  async function rotateWebhookHmacSecret() {
    if (rotatingWebhookSecret) return;
    const ok = await confirmAction({
      title: t('Rotate Webhook HMAC Secret'),
      message: t('Generate a new HMAC signing secret for auto-renewal webhooks? Update your payment provider webhook secret immediately afterwards.'),
      confirmLabel: t('Rotate Secret'),
      tone: 'warning',
    });
    if (!ok) return;
    rotatingWebhookSecret = true;
    try {
      const res = await fetch('/api/v1/supporter/webhook/rotate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        supWebhookSecret = String(d.webhook_secret ?? d.secret ?? d.hmac_secret ?? '');
        if (supWebhookSecret) supHasWebhookSecret = true;
        onNotice?.(t('Rotated auto-renewal webhook HMAC secret.'));
      } else {
        onNotice?.(d.detail || t('Could not rotate webhook secret.'));
      }
    } catch {
      onNotice?.(t('Network error rotating webhook secret.'));
    } finally {
      rotatingWebhookSecret = false;
    }
  }

  async function saveSleepPolicy(e) {
    e.preventDefault();
    if (opsSaving || supLoadFailed) return;
    opsSaving = true;
    try {
      const minMins = Math.max(0, Math.min(720, Number(sleepMinMinutes) || 0));
      const idle = Math.max(0, Math.min(720, Number(sleepMaxIdleMinutes) || 0));
      const maxIdle = idle > 0 ? Math.max(minMins, idle) : 0;
      const payload = {
        enabled: sleepPolicyEnabled,
        min_minutes: minMins,
        max_idle_minutes: maxIdle,
      };
      const res = await fetch('/api/v1/supporter/config', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ sleep_policy: payload }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        sleepMinMinutes = minMins;
        sleepMaxIdleMinutes = maxIdle;
        onNotice?.(t('Unattended sleep & binge cap policy saved.'));
      } else {
        onNotice?.(d.detail || t('Could not save sleep timer policy.'));
      }
    } catch {
      onNotice?.(t('Network error saving sleep timer policy.'));
    } finally {
      opsSaving = false;
    }
  }

  async function refreshStreamCount() {
    try {
      const res = await fetch('/api/v1/system/announcement');
      if (res.ok) {
        const d = await res.json();
        activeStreamsCount = Number(d?.active_streams || 0);
      }
    } catch {}
  }

  async function saveAnnouncementBanner(clear = false) {
    if (opsSaving) return;
    opsSaving = true;
    try {
      const msg = clear ? '' : annMessage.trim();
      const payload = {
        enabled: !clear && annEnabled && Boolean(msg),
        level: annLevel,
        severity: annLevel,
        dismissible: annDismissible,
        message: msg,
      };
      let res = await fetch('/api/v1/system/announcement', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (res.status === 405) {
        res = await fetch('/api/v1/system/announcement', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        });
      }
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        if (clear) {
          annMessage = '';
          annEnabled = false;
        }
        onNotice?.(clear ? t('Server announcement cleared.') : t('Server announcement updated.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:announcement-updated'));
        }
        await refreshStreamCount();
      } else {
        onNotice?.(d.detail || t('Could not update server announcement.'));
      }
    } catch {
      onNotice?.(t('Network error updating server announcement.'));
    } finally {
      opsSaving = false;
    }
  }

  async function setPanicLockdown(enable) {
    if (lockdownBusy) return;
    if (enable) {
      const ok = await confirmAction({
        title: t('Enable Panic Lockdown Mode'),
        message: lockdownKickSessions
          ? t('Freeze all non-owner access, active streams, and downloads immediately and sign out non-owner sessions? Owner access stays active.')
          : t('Freeze all non-owner access and downloads immediately? Owner access stays active.'),
        confirmLabel: t('Enable Lockdown'),
        tone: 'danger',
      });
      if (!ok) return;
    }
    lockdownBusy = true;
    try {
      const res = await fetch('/api/v1/security/lockdown', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          enabled: enable,
          kick_sessions: enable ? lockdownKickSessions : false,
          revoke_sessions: enable ? lockdownKickSessions : false,
          reason: lockdownReason.trim(),
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        lockdownActive = enable;
        onNotice?.(enable
          ? t('Server Lockdown enabled — non-owner access and downloads frozen.')
          : t('Server Lockdown lifted — normal access restored.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:lockdown-updated', { detail: { enabled: enable } }));
        }
        await loadUsers();
      } else {
        onNotice?.(d.detail || t('Could not update server lockdown state.'));
      }
    } catch {
      onNotice?.(t('Network error updating server lockdown state.'));
    } finally {
      lockdownBusy = false;
    }
  }

  function addDaysYMD(days) {
    const d = new Date(Date.now() + days * 86400 * 1000);
    return d.toISOString().slice(0, 10);
  }

  function formatLastSeen(ts) {
    if (!ts) return t('Never');
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return String(ts).slice(0, 16);
    const diffMs = Date.now() - d.getTime();
    if (diffMs < 60000) return t('Just now');
    const mins = Math.floor(diffMs / 60000);
    if (mins < 60) return tf('{n}m ago', { n: mins });
    const hrs = Math.floor(mins / 60);
    if (hrs < 24) return tf('{n}h ago', { n: hrs });
    const days = Math.floor(hrs / 24);
    if (days < 14) return tf('{n}d ago', { n: days });
    return d.toISOString().slice(0, 10);
  }

  function applyCreatePreset(p) {
    createPreset = p.id;
    newRole = p.role;
    newQuota = p.quota;
    newQuotaPeriod = p.quotaPeriod;
    newAutoApprove = p.autoApprove;
    newCanStreamOnDemand = onDemandEnabled ? p.onDemand : false;
    newCanDownload = p.download;
    newMaxStreams = p.maxStreams;
    newExpiresAt = p.expiresDays > 0 ? addDaysYMD(p.expiresDays) : '';
    newMaxRating = p.maxRating;
  }

  // Invite link creation state
  let invitePreset = $state('');
  let invLabel = $state('');
  let invEmail = $state('');
  let invRole = $state('member');
  let invQuota = $state(5);
  let invQuotaPeriod = $state('weekly');
  let invMaxStreams = $state(0);
  let invAccountExpiresDays = $state(0);
  let invAutoApprove = $state(false);
  let invCanStreamOnDemand = $state(false);
  let invCanDownload = $state(false);
  let invCanViewPhotos = $state(false);
  let invMaxRating = $state('PG');
  let invMaxUses = $state(1);
  let invExpiresHours = $state(72);
  let invSendEmail = $state(false);
  let creatingInvite = $state(false);
  let createdInviteId = $state(0);
  let createdInviteURL = $state('');
  let createdInviteEmailMsg = $state('');
  let copiedInvite = $state(false);
  let copyInviteTimer;
  let revokingInvId = $state(0);
  let revokingAllInvites = $state(false);
  let deletingUserId = $state(0);
  let updatingUserIds = $state(new Set());

  function applyInvitePreset(p) {
    invitePreset = p.id;
    invRole = p.role;
    invQuota = p.quota;
    invQuotaPeriod = p.quotaPeriod;
    invAutoApprove = p.autoApprove;
    invCanStreamOnDemand = onDemandEnabled ? p.onDemand : false;
    invCanDownload = p.download;
    invMaxStreams = p.maxStreams;
    invAccountExpiresDays = p.expiresDays;
    invMaxRating = p.maxRating;
  }

  function isUpdatingUser(id) {
    return updatingUserIds.has(id);
  }
  function setUpdatingUser(id, active) {
    const next = new Set(updatingUserIds);
    if (active) next.add(id);
    else next.delete(id);
    updatingUserIds = next;
  }
  function clearCreatedInvite() {
    createdInviteId = 0;
    createdInviteURL = '';
    createdInviteEmailMsg = '';
    copiedInvite = false;
    clearTimeout(copyInviteTimer);
  }

  // Kids Allowlist drawer state
  let activeKid = $state(null);
  let allowlist = $state([]);
  let allowTab = $state('library'); // 'library' | 'discover'
  let libraryTitles = $state([]);
  let libraryTotal = $state(0);
  let libraryLoading = $state(false);
  let libraryFilter = $state('');
  let allowedTitleIds = $state(new Set());
  let searchQ = $state('');
  let searchHits = $state([]);
  let searching = $state(false);
  let libraryLoadedFor = null;
  let librarySeq = 0;
  let libraryTimer;
  let searchTimer;
  let allowlistSeq = 0;
  let searchSeq = 0;
  let usersLoadSeq = 0;
  let allowlistBusy = $state(false);

  function isLibraryTitleAllowed(item) {
    if (allowedTitleIds.has(item.id)) return true;
    if (item.tmdb_id) {
      return allowlist.some((e) => Number(e.tmdb_id) === Number(item.tmdb_id) && (!item.media_type || e.media_type === item.media_type));
    }
    return false;
  }

  async function loadUsers() {
    const seq = ++usersLoadSeq;
    loadError = '';
    try {
      const [res, invRes, optRes, odRes] = await Promise.all([
        fetch('/api/v1/users'),
        fetch('/api/v1/users/invites'),
        fetch('/api/v1/requests/options'),
        fetch('/api/v1/ondemand/status').catch(() => null),
      ]);
      if (seq !== usersLoadSeq) return;
      if (odRes && odRes.ok) {
        const od = await odRes.json().catch(() => ({}));
        if (seq !== usersLoadSeq) return;
        if (od.delivery_mode) serverDeliveryMode = od.delivery_mode;
      }
      if (optRes.ok) {
        const opt = await optRes.json().catch(() => ({}));
        if (seq !== usersLoadSeq) return;
        if (typeof opt.default_weekly_quota === 'number' && opt.default_weekly_quota >= 0) {
          const prevDef = defaultHouseholdQuota;
          defaultHouseholdQuota = opt.default_weekly_quota;
          if (newQuota === prevDef) newQuota = defaultHouseholdQuota;
          if (invQuota === prevDef) invQuota = defaultHouseholdQuota;
        }
      }
      if (res.ok) {
        const list = await res.json();
        if (seq !== usersLoadSeq) return;
        users = list;
        if (manageUser) {
          const fresh = list.find((x) => x.id === manageUser.id);
          if (fresh) manageUser = fresh;
        }
      } else {
        const d = await res.json().catch(() => ({}));
        if (seq !== usersLoadSeq) return;
        loadError = d.detail || tf('Unable to load users (HTTP {status}).', { status: res.status });
      }
      if (invRes.ok) {
        const d = await invRes.json();
        if (seq !== usersLoadSeq) return;
        invites = d.invites || [];
        publicOrigin = d.public_origin || '';
        emailEnabled = !!d.email_enabled;
        hasTrustedOrigin = !!d.has_trusted_origin;
      }
    } catch {
      if (seq === usersLoadSeq) loadError = t('Network error loading users and invites.');
    }
  }

  async function createUser(e) {
    e.preventDefault();
    if (creatingUser) return;
    creatingUser = true;
    try {
      const res = await fetch('/api/v1/users', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          username: newUsername.trim(),
          email: newEmail.trim(),
          password: newPassword,
          role: newRole,
          weekly_quota: Number(newQuota) || 0,
          quota_period: newQuotaPeriod,
          max_streams: Number(newMaxStreams) || 0,
          expires_at: newRole === 'owner' ? '' : (newExpiresAt || '').trim(),
          auto_approve: newRole === 'kid' ? false : newAutoApprove,
          can_stream_ondemand: newRole === 'owner' ? true : (onDemandEnabled ? newCanStreamOnDemand : false),
          can_download: newRole === 'owner' ? true : newCanDownload,
          can_view_photos: newRole === 'owner' ? true : newCanViewPhotos,
          max_rating: newMaxRating,
        }),
      });
      if (res.ok) {
        createPreset = '';
        newUsername = ''; newEmail = ''; newPassword = ''; newRole = 'member'; newQuota = defaultHouseholdQuota; newQuotaPeriod = 'weekly'; newMaxStreams = 0; newExpiresAt = ''; newAutoApprove = false; newCanStreamOnDemand = false; newCanDownload = false; newCanViewPhotos = false;
        showCreate = false;
        onNotice?.(t('User account created.'));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to create user'));
      }
    } catch {
      onNotice?.(t('Network error creating user.'));
    } finally {
      creatingUser = false;
    }
  }

  async function createInvite(e) {
    e.preventDefault();
    if (creatingInvite) return;
    creatingInvite = true;
    createdInviteURL = '';
    createdInviteEmailMsg = '';
    const recipientEmail = invEmail.trim();
    const shouldEmail = invSendEmail && emailEnabled && recipientEmail !== '';
    try {
      const res = await fetch('/api/v1/users/invites', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          label: invLabel.trim(),
          email: recipientEmail,
          role: invRole,
          weekly_quota: Number(invQuota) || 0,
          quota_period: invQuotaPeriod,
          max_streams: Math.max(0, Math.min(8, Number(invMaxStreams) || 0)),
          account_expires_days: Math.max(0, Number(invAccountExpiresDays) || 0),
          auto_approve: invRole === 'kid' ? false : invAutoApprove,
          can_stream_ondemand: onDemandEnabled ? invCanStreamOnDemand : false,
          can_download: invCanDownload,
          can_view_photos: invCanViewPhotos,
          max_rating: invMaxRating,
          max_uses: Number(invMaxUses) || 1,
          expires_hours: Number(invExpiresHours) || 72,
          send_email: shouldEmail,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        createdInviteId = Number(data.invite?.id || data.id || 0);
        createdInviteURL = data.join_url || '';
        if (shouldEmail) {
          if (data.email_sent) {
            createdInviteEmailMsg = tf('Invite email sent to {email}.', { email: recipientEmail });
          } else {
            createdInviteEmailMsg = tf('Invite created, but email failed: {error} — copy the link below instead.', { error: data.email_error || t('check SMTP settings') });
          }
        }
        invLabel = ''; invEmail = ''; invSendEmail = false;
        onNotice?.(data.email_sent ? tf('Invite link created and emailed to {email}.', { email: recipientEmail }) : t('Invite link created — copy and share it now (the secret code is shown once).'));
        await loadUsers();
      } else {
        onNotice?.(data.detail || t('Failed to create invite link.'));
      }
    } catch {
      onNotice?.(t('Network error creating invite link.'));
    } finally {
      creatingInvite = false;
    }
  }

  async function copyInviteURL() {
    if (!createdInviteURL) return;
    if (await copyText(createdInviteURL, onNotice)) {
      copiedInvite = true;
      clearTimeout(copyInviteTimer);
      copyInviteTimer = setTimeout(() => (copiedInvite = false), 1800);
    }
  }

  async function revokeInvite(inv) {
    if (revokingInvId === inv.id) return;
    const ok = await confirmAction({
      title: t('Revoke Invite Link'),
      message: tf('Revoke invite “{name}”? Anyone holding that link will no longer be able to sign up.', { name: inv.label || inv.code_prefix }),
      confirmLabel: t('Revoke'),
      tone: 'danger',
    });
    if (!ok) return;
    revokingInvId = inv.id;
    try {
      const res = await fetch(`/api/v1/users/invites/${inv.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (createdInviteId === 0 || inv.id === createdInviteId) {
          clearCreatedInvite();
        }
        onNotice?.(t('Invite link revoked.'));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to revoke invite.'));
      }
    } catch {
      onNotice?.(t('Network error revoking invite link.'));
    } finally {
      if (revokingInvId === inv.id) revokingInvId = 0;
    }
  }

  async function revokeAllInvites() {
    if (revokingAllInvites || activeInvites.length === 0) return;
    const ok = await confirmAction({
      title: t('Revoke All Active Invites'),
      message: tf('Revoke all {n} active invite links? Anyone holding those links will no longer be able to sign up.', { n: activeInvites.length }),
      confirmLabel: t('Revoke All'),
      tone: 'danger',
    });
    if (!ok) return;
    revokingAllInvites = true;
    try {
      const res = await fetch('/api/v1/users/invites/revoke-all', { method: 'POST' });
      if (res.ok) {
        clearCreatedInvite();
        onNotice?.(t('All active invite links revoked.'));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to revoke invites.'));
      }
    } catch {
      onNotice?.(t('Network error revoking invite links.'));
    } finally {
      revokingAllInvites = false;
    }
  }

  async function toggleAutoApprove(u, e) {
    const el = e?.currentTarget || null;
    const prevVal = Boolean(u.auto_approve);
    if (isUpdatingUser(u.id)) {
      if (el) el.checked = prevVal;
      return;
    }
    setUpdatingUser(u.id, true);
    try {
      const res = await fetch(`/api/v1/users/${u.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ auto_approve: !prevVal }),
      });
      if (res.ok) {
        await loadUsers();
      } else {
        if (el) el.checked = prevVal;
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to update auto-approve setting.'));
      }
    } catch {
      if (el) el.checked = prevVal;
      onNotice?.(t('Network error updating auto-approve setting.'));
    } finally {
      setUpdatingUser(u.id, false);
    }
  }

  async function toggleOnDemandStream(u, e) {
    const el = e?.currentTarget || null;
    const prevVal = Boolean(u.can_stream_ondemand);
    if (isUpdatingUser(u.id)) {
      if (el) el.checked = prevVal;
      return;
    }
    setUpdatingUser(u.id, true);
    const nextVal = !prevVal;
    try {
      const res = await fetch(`/api/v1/users/${u.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ can_stream_ondemand: nextVal }),
      });
      if (res.ok) {
        onNotice?.(nextVal
          ? tf('On-Demand Streaming enabled for {name}.', { name: u.username })
          : tf('On-Demand Streaming turned off for {name}.', { name: u.username }));
        await loadUsers();
      } else {
        if (el) el.checked = prevVal;
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to update on-demand streaming permission.'));
      }
    } catch {
      if (el) el.checked = prevVal;
      onNotice?.(t('Network error updating on-demand streaming permission.'));
    } finally {
      setUpdatingUser(u.id, false);
    }
  }

  async function toggleCanDownload(u, e) {
    const el = e?.currentTarget || null;
    const prevVal = Boolean(u.can_download);
    if (isUpdatingUser(u.id)) {
      if (el) el.checked = prevVal;
      return;
    }
    setUpdatingUser(u.id, true);
    const nextVal = !prevVal;
    try {
      const res = await fetch(`/api/v1/users/${u.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ can_download: nextVal }),
      });
      if (res.ok) {
        onNotice?.(nextVal
          ? tf('Media Downloads enabled for {name}.', { name: u.username })
          : tf('Media Downloads turned off for {name}.', { name: u.username }));
        await loadUsers();
      } else {
        if (el) el.checked = prevVal;
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to update media download permission.'));
      }
    } catch {
      if (el) el.checked = prevVal;
      onNotice?.(t('Network error updating media download permission.'));
    } finally {
      setUpdatingUser(u.id, false);
    }
  }

  async function toggleDisabled(u) {
    if (isUpdatingUser(u.id)) return;
    const nextDis = !u.disabled;
    if (nextDis) {
      const ok = await confirmAction({
        title: t('Pause Account'),
        message: tf('Pause “{name}” and sign them out of all active sessions?', { name: u.username }),
        confirmLabel: t('Pause'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    setUpdatingUser(u.id, true);
    try {
      const res = await fetch(`/api/v1/users/${u.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ disabled: nextDis }),
      });
      if (res.ok) {
        onNotice?.(nextDis ? tf('Paused {name} and signed out active sessions.', { name: u.username }) : tf('Resumed {name}.', { name: u.username }));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to update account status.'));
      }
    } catch {
      onNotice?.(t('Network error updating account status.'));
    } finally {
      setUpdatingUser(u.id, false);
    }
  }

  // Panels open below the user list; bring them into view so a tap on a phone visibly does something.
  function reveal(node, _key) {
    const go = () => node.scrollIntoView({ behavior: 'smooth', block: 'start' });
    go();
    return { update: go };
  }

  function openManageUser(u) {
    manageUser = u;
    manageEmail = u.email || '';
    manageRole = u.role || 'member';
    manageMaxRating = u.max_rating || 'PG';
    manageQuota = Number(u.weekly_quota) || 0;
    manageQuotaPeriod = u.quota_period === 'daily' ? 'daily' : 'weekly';
    manageMaxStreams = Number(u.max_streams) || 0;
    manageExpiresAt = u.expires_at ? u.expires_at.slice(0, 10) : '';
    manageGraceDays = typeof u.grace_days === 'number' ? u.grace_days : -1;
    const cf = parseUserCurfew(u);
    manageCurfewEnabled = cf.enabled;
    manageCurfewStart = cf.bedtime_start;
    manageCurfewWake = cf.wake_time;
    manageCurfewDailyMin = cf.daily_limit_minutes;
    manageAutoApprove = Boolean(u.auto_approve);
    manageCanStreamOnDemand = Boolean(u.can_stream_ondemand);
    manageCanDownload = Boolean(u.can_download);
    manageCanViewPhotos = Boolean(u.can_view_photos);
  }

  const canChangeManageRole = $derived.by(() => {
    if (!manageUser) return false;
    if (manageUser.role === 'owner' && (ownerCount <= 1 || manageUser.id === session.user?.id)) return false;
    return true;
  });

  async function saveManageUser(e) {
    e.preventDefault();
    const target = manageUser;
    if (!target || savingManage) return;
    savingManage = true;
    try {
      const detectedTz = (typeof Intl !== 'undefined' && Intl.DateTimeFormat?.().resolvedOptions?.().timeZone) || '';
      const stored = parseUserCurfew(target);
      const curfewTz = (stored.enabled && stored.tz) || detectedTz;
      const curfewObj = {
        enabled: manageRole === 'owner' ? false : Boolean(manageCurfewEnabled),
        start_hhmm: manageCurfewStart || '',
        end_hhmm: manageCurfewWake || '',
        daily_limit_min: Math.max(0, Math.min(1440, Number(manageCurfewDailyMin) || 0)),
        ...(curfewTz ? { tz: curfewTz } : {}),
      };
      const curfewChanged = curfewObj.enabled !== stored.enabled || curfewObj.start_hhmm !== stored.bedtime_start
        || curfewObj.end_hhmm !== stored.wake_time || curfewObj.daily_limit_min !== stored.daily_limit_minutes;
      const payload = {
        email: manageEmail.trim(),
        weekly_quota: Math.max(0, Number(manageQuota) || 0),
        quota_period: manageQuotaPeriod,
        max_streams: Math.max(0, Math.min(8, Number(manageMaxStreams) || 0)),
        expires_at: manageRole === 'owner' ? '' : (manageExpiresAt || '').trim(),
        grace_days: manageRole === 'owner' ? -1 : Math.max(-1, Math.min(90, Number(manageGraceDays ?? -1))),
        ...(curfewChanged ? { curfew_json: JSON.stringify(curfewObj) } : {}),
        auto_approve: manageRole === 'kid' ? false : manageAutoApprove,
        can_stream_ondemand: manageRole === 'owner' ? true : (onDemandEnabled ? manageCanStreamOnDemand : false),
        can_download: manageRole === 'owner' ? true : manageCanDownload,
        can_view_photos: manageRole === 'owner' ? true : manageCanViewPhotos,
        max_rating: manageMaxRating,
      };
      if (canChangeManageRole) {
        payload.role = manageRole;
      }
      const res = await fetch(`/api/v1/users/${target.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (res.ok) {
        onNotice?.(tf('Updated account settings for {name}.', { name: target.username }));
        if (manageUser?.id === target.id) manageUser = null;
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to save user settings.'));
      }
    } catch {
      onNotice?.(t('Network error saving user settings.'));
    } finally {
      savingManage = false;
    }
  }

  async function revokeUserSessions(target) {
    if (!target || revokingSessions) return;
    const ok = await confirmAction({
      title: t('Sign Out All Sessions'),
      message: tf('Sign out “{name}” from all active browser sessions and paired devices?', { name: target.username }),
      confirmLabel: t('Sign Out All'),
      tone: 'warning',
    });
    if (!ok) return;
    revokingSessions = true;
    try {
      const res = await fetch(`/api/v1/users/${target.id}/revoke-sessions`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Signed out all active sessions for {name}.', { name: target.username }));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to sign out sessions.'));
      }
    } catch {
      onNotice?.(t('Network error signing out sessions.'));
    } finally {
      revokingSessions = false;
    }
  }

  async function deleteUser(u) {
    if (deletingUserId === u.id) return;
    const ok = await confirmAction({
      title: t('Delete User'),
      message: tf('Delete user “{name}”? Their active sessions will be signed out immediately.', { name: u.username }),
      confirmLabel: t('Delete'),
      tone: 'danger',
    });
    if (!ok) return;
    deletingUserId = u.id;
    try {
      const res = await fetch(`/api/v1/users/${u.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (activeKid?.id === u.id) activeKid = null;
        if (manageUser?.id === u.id) manageUser = null;
        if (passwordTarget?.id === u.id) passwordTarget = null;
        onNotice?.(tf('Removed user {name}.', { name: u.username }));
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Cannot delete user'));
      }
    } catch {
      onNotice?.(t('Network error deleting user.'));
    } finally {
      if (deletingUserId === u.id) deletingUserId = 0;
    }
  }

  async function loadLibraryForAllowlist() {
    const seq = ++librarySeq;
    const q = libraryFilter.trim();
    const search = q ? `&q=${encodeURIComponent(q)}` : '';
    libraryLoading = true;
    try {
      const pages = await Promise.all([
        ['movie', `/api/v1/movies?compact=1&limit=100${search}`],
        ['tv', `/api/v1/tv?summary=1&compact=1&limit=100${search}`],
      ].map(async ([mediaType, url]) => {
        const res = await fetch(url).catch(() => null);
        const d = res?.ok ? await res.json().catch(() => null) : null;
        if (!d) return null;
        const items = Array.isArray(d) ? d : (d.items || []);
        return {
          total: Number(d.total ?? items.length) || 0,
          items: items.map((it) => ({ id: it.id, title: it.title || '', year: it.year || 0, media_type: mediaType, tmdb_id: it.tmdb_id || 0 })),
        };
      }));
      if (seq !== librarySeq) return;
      libraryTitles = pages.flatMap((p) => p?.items || []).sort((a, b) => a.title.localeCompare(b.title));
      if (!q) libraryTotal = pages.reduce((n, p) => n + (p?.total || 0), 0);
      libraryLoadedFor = pages.every(Boolean) ? q : null;
    } finally {
      if (seq === librarySeq) libraryLoading = false;
    }
  }

  function onLibraryFilter() {
    clearTimeout(libraryTimer);
    libraryTimer = setTimeout(loadLibraryForAllowlist, 300);
  }

  async function openAllowlist(u) {
    const seq = ++allowlistSeq;
    activeKid = u;
    allowlist = [];
    allowedTitleIds = new Set();
    libraryFilter = '';
    searchQ = '';
    searchHits = [];
    clearTimeout(searchTimer);
    searching = false;
    searchSeq++;
    clearTimeout(libraryTimer);
    if (libraryLoadedFor !== '' || libraryLoading) {
      loadLibraryForAllowlist();
    }
    try {
      const res = await fetch(`/api/v1/users/${u.id}/allowlist`);
      if (seq !== allowlistSeq || activeKid?.id !== u.id) return;
      if (res.ok) {
        const nextAllowlist = await res.json();
        if (seq !== allowlistSeq || activeKid?.id !== u.id) return;
        allowlist = nextAllowlist;
      } else {
        onNotice?.(t('Could not load allowlist.'));
      }
    } catch {
      if (seq === allowlistSeq) onNotice?.(t('Network error loading allowlist.'));
    }
  }

  function onAllowSearch() {
    clearTimeout(searchTimer);
    const q = searchQ.trim();
    const seq = ++searchSeq;
    if (q.length < 2) { searchHits = []; searching = false; return; }
    searching = true;
    searchTimer = setTimeout(async () => {
      try {
        const res = await fetch(`/api/v1/discover/search?q=${encodeURIComponent(q)}&lang=${encodeURIComponent(getLang())}`);
        if (seq !== searchSeq) return;
        if (res.ok) searchHits = (await res.json()).items || [];
      } catch {
        // ignore transient search failures
      } finally {
        if (seq === searchSeq) searching = false;
      }
    }, 300);
  }

  async function addAllowed(hit) {
    const kid = activeKid;
    if (!kid || allowlistBusy) return;
    allowlistBusy = true;
    try {
      const res = await fetch(`/api/v1/users/${kid.id}/allowlist`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: hit.media_type,
          tmdb_id: hit.tmdb_id,
          title: hit.title,
          year: hit.year || 0,
          poster_url: hit.poster_url || '',
        }),
      });
      if (res.ok) {
        onNotice?.(tf('Approved “{title}” for {name}.', { title: hit.title, name: kid.username }));
        if (activeKid?.id === kid.id) await openAllowlist(kid);
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to add title to allowlist.'));
      }
    } catch {
      onNotice?.(t('Network error updating allowlist.'));
    } finally {
      allowlistBusy = false;
    }
  }

  async function removeAllowed(entry) {
    const kid = activeKid;
    if (!kid || allowlistBusy) return;
    allowlistBusy = true;
    try {
      const res = await fetch(`/api/v1/users/${kid.id}/allowlist/${entry.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (activeKid?.id === kid.id) await openAllowlist(kid);
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to remove title from allowlist.'));
      }
    } catch {
      onNotice?.(t('Network error updating allowlist.'));
    } finally {
      allowlistBusy = false;
    }
  }

  async function toggleLibraryAllowed(item) {
    const kid = activeKid;
    if (!kid || allowlistBusy) return;
    allowlistBusy = true;
    const already = isLibraryTitleAllowed(item);
    try {
      const res = already
        ? await fetch(`/api/v1/users/${kid.id}/title-allowlist/${item.id}`, { method: 'DELETE' })
        : item.tmdb_id > 0
          // Saved as a pick, because picks are what the server lists back and counts for this child.
          ? await fetch(`/api/v1/users/${kid.id}/allowlist`, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ media_type: item.media_type, tmdb_id: item.tmdb_id, title: item.title, year: item.year || 0 }),
            })
          : await fetch(`/api/v1/users/${kid.id}/title-allowlist`, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ title_id: item.id }),
            });
      if (res.ok) {
        const next = new Set(allowedTitleIds);
        if (already) next.delete(item.id);
        else next.add(item.id);
        allowedTitleIds = next;
        onNotice?.(already
          ? tf('Removed “{title}” from {name}’s allowlist.', { title: item.title, name: kid.username })
          : tf('Approved “{title}” for {name}.', { title: item.title, name: kid.username }));
        const alRes = await fetch(`/api/v1/users/${kid.id}/allowlist`).catch(() => null);
        if (alRes && alRes.ok && activeKid?.id === kid.id) {
          allowlist = await alRes.json();
        }
        await loadUsers();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to update library allowlist.'));
      }
    } catch {
      onNotice?.(t('Network error updating allowlist.'));
    } finally {
      allowlistBusy = false;
    }
  }

  onDestroy(() => {
    clearTimeout(searchTimer);
    clearTimeout(libraryTimer);
    clearCreatedInvite();
  });

  onMount(loadUsers);
</script>

<svelte:window onkeydown={(e) => {
  if (e.key !== 'Escape') return;
  if (qrModalInvite) { qrModalInvite = null; return; }
  if (showOpsModal && !opsSaving && !lockdownBusy) { showOpsModal = false; return; }
  if (manageUser && !savingManage && !revokingSessions) manageUser = null;
}} />

<div class="us-wrap">
  <div class="us-head">
    <div class="us-head-l">
      <div class="us-head-ic"><Users size={18} /></div>
      <div>
        <h2>{t('Users & External Access')}</h2>
        <p class="us-head-sub tnum">
          {users.length} {users.length === 1 ? t('account') : t('accounts')}
          {#if activeInvites.length > 0}
            · {activeInvites.length} {t('active invite(s)')}
          {/if}
        </p>
      </div>
    </div>
    <div class="top-acts">
      <button type="button" class="v-btn-ghost sm-b ops-hub-btn" onclick={() => openOpsHub('supporter')}>
        <Heart size={14} /> {t('Supporter, Announcements & Lockdown')}
      </button>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => { showInvite = !showInvite; if (showInvite) showCreate = false; else clearCreatedInvite(); }}>
        {#if showInvite}<X size={14} /> {t('Close')}{:else}<Link2 size={14} /> {t('Invite Link')}{/if}
      </button>
      <button type="button" class="v-btn sm-b" onclick={() => { showCreate = !showCreate; if (showCreate) { showInvite = false; clearCreatedInvite(); } }}>
        {#if showCreate}<X size={14} /> {t('Close')}{:else}<Plus size={14} /> {t('Create User')}{/if}
      </button>
    </div>
  </div>

  {#if session.authMode === 'local_bypass' && users.some((u) => u.role === 'kid' || u.role === 'member')}
    <p class="bypass-note" role="note">{t('Local network bypass is on: a browser or device at home that nobody has signed in on opens as the owner, so child profiles only protect browsers where the child has signed in. Switch to password sign-in under Settings → General to protect every device.')}</p>
  {/if}

  {#if showInvite}
    <form class="v-drawer create-box" onsubmit={createInvite}>
      <h3 style="margin: 0 0 6px;">{t('Create Shareable Invite Link')}</h3>
      <p class="sub" style="margin-bottom: 12px;">{t('Invited users create their own username & password and land straight in the clean Request-Only Portal (zero admin access). Links use your public domain (')}{publicOrigin || t('current host')}).</p>

      <div class="preset-bar" role="group" aria-label={t('Quick account presets')}>
        {#each ACCOUNT_PRESETS as p (p.id)}
          <button type="button" class="preset-card" class:active={invitePreset === p.id} aria-pressed={invitePreset === p.id} onclick={() => applyInvitePreset(p)}>
            <span class="preset-top"><p.icon size={14} /> <strong>{t(p.label)}</strong></span>
            <span class="preset-sub">{t(p.summary)}</span>
          </button>
        {/each}
      </div>

      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">{t('Invite Label (Optional)')}</span>
          <input id="inv-label" name="inv_label" class="v-input" type="text" maxlength="80" placeholder={t('e.g. Friends or Cousin Alex')} bind:value={invLabel} />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Recipient Email (Optional)')}</span>
          <input id="inv-email" name="inv_email" class="v-input" type="email" maxlength="254" placeholder="friend@example.com" bind:value={invEmail} />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Assigned Role')}</span>
          <select id="inv-role" name="inv_role" class="v-input" bind:value={invRole}>
            <option value="member">{t('External Member — Request-Only Portal')}</option>
            <option value="kid">{t('Child-Safe — Allowlist only (manual approval)')}</option>
          </select>
        </label>
        <div class="v-field">
          <label class="v-field-label" for="inv-quota">{t('Request Quota')}</label>
          <NumericSelect id="inv-quota" name="inv_quota" bind:value={invQuota} options={quotaOptions} min={0} max={500} unit={invQuotaPeriod === 'daily' ? t('/ day') : t('/ wk')} />
        </div>
        <label class="v-field">
          <span class="v-field-label">{t('Quota Period')}</span>
          <select id="inv-quota-period" name="inv_quota_period" class="v-input" bind:value={invQuotaPeriod}>
            <option value="weekly">{t('Per Week (Rolling 7 days)')}</option>
            <option value="daily">{t('Per Day (Rolling 24 hours)')}</option>
          </select>
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Concurrent Stream Limit')}</span>
          <select id="inv-max-streams" name="inv_max_streams" class="v-input" bind:value={invMaxStreams}>
            <option value={0}>{t('Server Default (6 streams)')}</option>
            <option value={1}>{t('1 concurrent stream')}</option>
            <option value={2}>{t('2 concurrent streams')}</option>
            <option value={3}>{t('3 concurrent streams')}</option>
            <option value={4}>{t('4 concurrent streams')}</option>
            <option value={6}>{t('6 concurrent streams')}</option>
            <option value={8}>{t('8 concurrent streams')}</option>
          </select>
        </label>
        <div class="v-field">
          <label class="v-field-label" for="inv-account-expires">{t('Account Access Duration')}</label>
          <NumericSelect id="inv-account-expires" name="inv_account_expires" bind:value={invAccountExpiresDays} options={accountExpiryDaysOptions} min={0} max={3650} unit={t('days')} />
        </div>
        <div class="v-field">
          <label class="v-field-label" for="inv-uses">{t('Maximum Uses')}</label>
          <NumericSelect id="inv-uses" name="inv_uses" bind:value={invMaxUses} options={inviteMaxUsesOptions} min={1} max={50} unit={t('uses')} />
        </div>
        <div class="v-field">
          <label class="v-field-label" for="inv-exp">{t('Link Expires After')}</label>
          <NumericSelect id="inv-exp" name="inv_exp" bind:value={invExpiresHours} options={inviteExpiryOptions} min={1} max={720} unit={t('hours')} />
        </div>
      </div>

      {#if invRole === 'kid'}
        <label class="v-field" style="max-width: 280px; margin-top: 12px;">
          <span class="v-field-label">{t('Rating note (not enforced)')}</span>
          <select id="inv-rating" name="inv_rating" class="v-input" bind:value={invMaxRating}>
            <option value="G">{t('G / TV-Y — General & Young Children')}</option>
            <option value="TV-G">{t('TV-G — General TV Audiences')}</option>
            <option value="PG">{t('PG / TV-PG — Parental Guidance')}</option>
            <option value="PG-13">{t('PG-13 / TV-14 — Teens')}</option>
          </select>
        </label>
      {:else}
        <div class="toggle-row" style="margin-top: 14px;">
          <div>
            <strong>{t('Auto-Approve Requests')}</strong>
            <span class="sub">{t('Automatically approve requests submitted by accounts created with this invite.')}</span>
          </div>
          <label class="v-switch"><input id="inv-auto-approve" aria-label={t('Auto-Approve Requests')} name="inv_auto_approve" type="checkbox" bind:checked={invAutoApprove} /><span class="v-switch-track"></span></label>
        </div>
      {/if}

      {#if onDemandEnabled}
        <div class="toggle-row" style="margin-top: 12px;">
          <div>
            <strong>{t('Allow On-Demand Streaming')}</strong>
            <span class="sub">{t('Permit invited users to stream approved Library titles on demand without downloading permanent files.')}</span>
          </div>
          <label class="v-switch">
            <input id="inv-can-stream-ondemand" aria-label={t('Allow On-Demand Streaming')} name="inv_can_stream_ondemand" type="checkbox" bind:checked={invCanStreamOnDemand} />
            <span class="v-switch-track"></span>
          </label>
        </div>
      {/if}

      <div class="toggle-row" style="margin-top: 12px;">
        <div>
          <strong>{t('Allow Media Downloads')}</strong>
          <span class="sub">{t('Permit invited users to download media files directly from the Watch library.')}</span>
        </div>
        <label class="v-switch">
          <input id="inv-can-download" aria-label={t('Allow Media Downloads')} name="inv_can_download" type="checkbox" bind:checked={invCanDownload} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="toggle-row" style="margin-top: 12px;">
        <div>
          <strong>{t('Photos & GIFs')}</strong>
          <span class="sub">{t('Permit invited users to browse and play slideshows from your Photos & GIFs library.')}</span>
        </div>
        <label class="v-switch">
          <input id="inv-can-view-photos" aria-label={t('Photos & GIFs')} name="inv_can_view_photos" type="checkbox" bind:checked={invCanViewPhotos} />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="toggle-row" style="margin-top: 12px;">
        <div>
          <strong>{t('Email Invite Link Automatically')}</strong>
          <span class="sub">
            {#if !emailEnabled}
              {tf('Configure optional Email (SMTP) under {place} to email invites directly.', { place: t('Settings → Notifications') })}
            {:else if !invEmail.trim()}
              {t('Enter a Recipient Email above to send the invite link automatically.')}
            {:else if !hasTrustedOrigin}
              {t('Ready to email (tip: set your public HTTPS domain under Settings → 2FA & Privacy → Trusted Origins for external links).')}
            {:else}
              {t('Sends a branded invite email with the one-time signup link to')} {invEmail.trim()}.
            {/if}
          </span>
        </div>
        <label class="v-switch">
          <input
            id="inv-send-email" aria-label={t('Email Invite Link Automatically')}
            name="inv_send_email"
            type="checkbox"
            disabled={!emailEnabled || !invEmail.trim()}
            bind:checked={invSendEmail}
          />
          <span class="v-switch-track"></span>
        </label>
      </div>

      <div class="drawer-acts">
        <button type="button" class="v-btn-ghost" onclick={() => { showInvite = false; clearCreatedInvite(); }}>{t('Cancel')}</button>
        <button type="submit" class="v-btn" disabled={creatingInvite}><Link2 size={15} /> {creatingInvite ? t('Generating…') : invSendEmail && emailEnabled && invEmail.trim() ? t('Generate & Email Invite') : t('Generate Invite Link')}</button>
      </div>

      {#if createdInviteURL}
        <div class="inv-plate" aria-live="polite">
          {#if createdInviteQrDataUrl}
            <img class="inv-qr-thumb" src={createdInviteQrDataUrl} alt={t('Invite QR Code')} width="112" height="112" />
          {/if}
          <div style="min-width:0; flex:1;">
            <span class="v-kicker">{t('SHAREABLE INVITE LINK — COPY OR SCAN NOW (SHOWN ONCE)')}</span>
            {#if createdInviteEmailMsg}
              <p class="sub" style="margin:4px 0 6px; color:#a5b4fc;">{createdInviteEmailMsg}</p>
            {/if}
            <code class="mono">{createdInviteURL}</code>
          </div>
          <button type="button" class="v-btn sm-b" onclick={copyInviteURL}>
            {#if copiedInvite}<Check size={14} /> {t('Copied')}{:else}<Copy size={14} /> {t('Copy Link')}{/if}
          </button>
        </div>
      {/if}
    </form>
  {/if}

  {#if showCreate}
    <form class="v-drawer create-box" onsubmit={createUser}>
      <p class="v-kicker">{t('NEW USER ACCOUNT')}</p>
      <h3 style="margin: 0 0 12px;">{t('Add External Member, Family, or Child-Safe Profile')}</h3>

      <div class="preset-bar" role="group" aria-label={t('Quick account presets')}>
        {#each ACCOUNT_PRESETS as p (p.id)}
          <button type="button" class="preset-card" class:active={createPreset === p.id} aria-pressed={createPreset === p.id} onclick={() => applyCreatePreset(p)}>
            <span class="preset-top"><p.icon size={14} /> <strong>{t(p.label)}</strong></span>
            <span class="preset-sub">{t(p.summary)}</span>
          </button>
        {/each}
      </div>

      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">{t('Username')}</span>
          <input id="usersview-input-1" name="usersview_input_1" class="v-input" type="text" autocomplete="off" minlength="3" placeholder={t('e.g. alex or child_tv')} bind:value={newUsername} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Email Address (Optional)')}</span>
          <input id="usersview-input-email" name="usersview_input_email" class="v-input" type="email" maxlength="254" placeholder="alex@example.com" bind:value={newEmail} />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Password (min 8 chars)')}</span>
          <input id="usersview-input-2" name="usersview_input_2" class="v-input" type="password" autocomplete="new-password" minlength="8" placeholder="••••••••" bind:value={newPassword} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">{t('Role')}</span>
          <select id="usersview-select-3" name="usersview_select_3" class="v-input" bind:value={newRole}>
            <option value="member">{t('Member — External / Family Request-Only Portal')}</option>
            <option value="kid">{t('Child — Allowlist-First (fail-closed safe)')}</option>
            <option value="owner">{t('Owner — Full administrator')}</option>
          </select>
        </label>
        <div class="v-field">
          <label class="v-field-label" for="usersview-select-4">{t('Request Quota')}</label>
          <NumericSelect id="usersview-select-4" name="usersview_select_4" bind:value={newQuota} options={quotaOptions} min={0} max={500} unit={newQuotaPeriod === 'daily' ? t('/ day') : t('/ wk')} />
        </div>
        <label class="v-field">
          <span class="v-field-label">{t('Quota Period')}</span>
          <select id="usersview-quota-period" name="usersview_quota_period" class="v-input" bind:value={newQuotaPeriod}>
            <option value="weekly">{t('Per Week (Rolling 7 days)')}</option>
            <option value="daily">{t('Per Day (Rolling 24 hours)')}</option>
          </select>
        </label>
        {#if newRole !== 'owner'}
          <label class="v-field">
            <span class="v-field-label">{t('Concurrent Stream Limit')}</span>
            <select id="usersview-max-streams" name="usersview_max_streams" class="v-input" bind:value={newMaxStreams}>
              <option value={0}>{t('Server Default (6 streams)')}</option>
              <option value={1}>{t('1 concurrent stream')}</option>
              <option value={2}>{t('2 concurrent streams')}</option>
              <option value={3}>{t('3 concurrent streams')}</option>
              <option value={4}>{t('4 concurrent streams')}</option>
              <option value={6}>{t('6 concurrent streams')}</option>
              <option value={8}>{t('8 concurrent streams')}</option>
            </select>
          </label>
          <div class="v-field">
            <label class="v-field-label" for="usersview-expires-at">{t('Account Expiration (Optional)')}</label>
            <div style="display:flex; gap:6px; align-items:center;">
              <input id="usersview-expires-at" name="usersview_expires_at" class="v-input" type="date" bind:value={newExpiresAt} />
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (newExpiresAt = addDaysYMD(30))}>+30d</button>
              {#if newExpiresAt}<button type="button" class="v-btn-ghost xs-b" onclick={() => (newExpiresAt = '')}>{t('Never')}</button>{/if}
            </div>
          </div>
        {/if}
      </div>

      {#if newRole === 'kid'}
        <div class="kid-note">
          <ShieldCheck size={16} />
          <span><strong>{t('Allowlist-First Protection:')}</strong> {t('Child accounts only see explicitly approved titles in Discover & Search, can never auto-approve requests, and are blocked from System settings & API keys.')}</span>
        </div>
        <label class="v-field" style="max-width: 280px; margin-top: 12px;">
          <span class="v-field-label">{t('Rating note (not enforced)')}</span>
          <select id="usersview-select-5" name="usersview_select_5" class="v-input" bind:value={newMaxRating}>
            <option value="G">{t('G / TV-Y — General & Young Children')}</option>
            <option value="TV-G">{t('TV-G — General TV Audiences')}</option>
            <option value="PG">{t('PG / TV-PG — Parental Guidance')}</option>
            <option value="PG-13">{t('PG-13 / TV-14 — Teens')}</option>
          </select>
        </label>
      {:else if newRole === 'member'}
        <div class="toggle-row" style="margin-top: 14px;">
          <div>
            <strong>{t('Auto-Approve Requests')}</strong>
            <span class="sub">{t("Immediately add this member's requests to Library without owner approval.")}</span>
          </div>
          <label class="v-switch"><input id="usersview-input-6" aria-label={t('Auto-Approve Requests')} name="usersview_input_6" type="checkbox" bind:checked={newAutoApprove} /><span class="v-switch-track"></span></label>
        </div>
      {/if}

      {#if newRole !== 'owner' && onDemandEnabled}
        <div class="toggle-row" style="margin-top: 12px;">
          <div>
            <strong>{t('Allow On-Demand Streaming')}</strong>
            <span class="sub">{t('Permit this user to stream approved Library titles on demand without downloading permanent files. Off by default.')}</span>
          </div>
          <label class="v-switch">
            <input id="usersview-can-stream-ondemand" aria-label={t('Allow On-Demand Streaming')} name="usersview_can_stream_ondemand" type="checkbox" bind:checked={newCanStreamOnDemand} />
            <span class="v-switch-track"></span>
          </label>
        </div>
      {/if}

      {#if newRole !== 'owner'}
        <div class="toggle-row" style="margin-top: 12px;">
          <div>
            <strong>{t('Allow Media Downloads')}</strong>
            <span class="sub">{t('Permit this user to download media files directly from the Watch library. Off by default.')}</span>
          </div>
          <label class="v-switch">
            <input id="usersview-can-download" aria-label={t('Allow Media Downloads')} name="usersview_can_download" type="checkbox" bind:checked={newCanDownload} />
            <span class="v-switch-track"></span>
          </label>
        </div>

        <div class="toggle-row" style="margin-top: 12px;">
          <div>
            <strong>{t('Photos & GIFs')}</strong>
            <span class="sub">{t('Permit this user to browse and play slideshows from your Photos & GIFs library. Off by default.')}</span>
          </div>
          <label class="v-switch">
            <input id="usersview-can-view-photos" aria-label={t('Photos & GIFs')} name="usersview_can_view_photos" type="checkbox" bind:checked={newCanViewPhotos} />
            <span class="v-switch-track"></span>
          </label>
        </div>
      {/if}

      <div class="drawer-acts">
        <button type="button" class="v-btn-ghost" onclick={() => (showCreate = false)}>{t('Cancel')}</button>
        <button type="submit" class="v-btn" disabled={creatingUser}><Plus size={15} /> {creatingUser ? t('Creating…') : t('Create User')}</button>
      </div>
    </form>
  {/if}

  {#if loadError}
    <div class="v-card err-card">
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost sm-b" onclick={loadUsers}>{t('Retry')}</button>
    </div>
  {/if}

  <!-- Search & Role Filter Bar -->
  <div class="us-filter-bar">
    <div class="us-search-wrap">
      <Search size={14} class="us-search-ic" />
      <input
        id="users-filter-search"
        name="users_filter_search"
        class="v-input us-search-in"
        type="search"
        aria-label={t('Filter users by name or email')}
        placeholder={t('Search users by name or email…')}
        bind:value={userSearch}
      />
    </div>
    <div class="us-role-tabs" role="group" aria-label={t('Filter by role')}>
      <button type="button" class="us-rtab" class:active={roleFilter === 'all'} aria-pressed={roleFilter === 'all'} onclick={() => (roleFilter = 'all')}>
        {t('All')} <span class="tnum">{roleCounts.all}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'owner'} aria-pressed={roleFilter === 'owner'} onclick={() => (roleFilter = 'owner')}>
        {t('Owners')} <span class="tnum">{roleCounts.owner}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'member'} aria-pressed={roleFilter === 'member'} onclick={() => (roleFilter = 'member')}>
        {t('Members')} <span class="tnum">{roleCounts.member}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'kid'} aria-pressed={roleFilter === 'kid'} onclick={() => (roleFilter = 'kid')}>
        {t('Kids')} <span class="tnum">{roleCounts.kid}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'paused'} aria-pressed={roleFilter === 'paused'} onclick={() => (roleFilter = 'paused')}>
        {t('Paused')} <span class="tnum">{roleCounts.paused}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'expiring'} aria-pressed={roleFilter === 'expiring'} onclick={() => (roleFilter = 'expiring')}>
        {t('Expiring / In Grace')} <span class="tnum">{roleCounts.expiring}</span>
      </button>
      <button type="button" class="us-rtab" class:active={roleFilter === 'renewal'} aria-pressed={roleFilter === 'renewal'} onclick={() => (roleFilter = 'renewal')}>
        {t('Renewal Sent')} <span class="tnum">{roleCounts.renewal}</span>
      </button>
    </div>
  </div>

  <!-- Full-Width Household & External Access Table -->
  <section class="v-card us-table-card">
    <div class="us-table-head" aria-hidden="true">
      <span>{t('Account')}</span>
      <span>{t('Limits & Expiry')}</span>
      <span>{t('Permissions')}</span>
      <span class="us-th-right">{t('Actions')}</span>
    </div>

    <div class="us-rows">
      {#if filteredUsers.length === 0}
        <div class="us-empty">
          <p class="sub">{t('No matching user accounts.')}</p>
        </div>
      {:else}
        {#each filteredUsers as u (u.id)}
          {@const canInlineMod = u.role !== 'owner' || (ownerCount > 1 && u.id !== session.user?.id)}
          {@const userCurfew = parseUserCurfew(u)}
          <div class="us-row" class:is-paused={u.disabled} class:is-kid={u.role === 'kid'}>
            <!-- Account Identity -->
            <div class="us-col-id">
              <div class="uc-av" class:owner={u.role === 'owner'} class:kid={u.role === 'kid'}>
                {u.username.slice(0, 1).toUpperCase()}
              </div>
              <div class="uc-id">
                <div class="uc-name-line">
                  <h4>{u.username}</h4>
                  <span class="v-pill" class:amber={u.role === 'owner'} class:indigo={u.role === 'member'} class:emerald={u.role === 'kid'}>{t(roleLabel(u.role))}</span>
                  {#if u.totp_enabled}<span class="v-pill emerald">2FA</span>{/if}
                  {#if u.disabled}<span class="v-pill red">{t('Paused')}</span>{/if}
                  {#if u.in_grace}<span class="v-pill amber">{t('In Grace')}</span>{/if}
                  {#if u.expired}<span class="v-pill red">{t('Expired')}</span>{/if}
                  {#if hasRenewalRequest(u)}<span class="v-pill emerald">{t('Renewal Sent')}</span>{/if}
                </div>
                {#if u.email}
                  <span class="uc-email"><Mail size={11} /> {u.email}</span>
                {:else if u.role === 'kid'}
                  <span class="uc-email">{u.allowlist_count} {t('allowed titles')} · {u.max_rating}</span>
                {/if}
                {#if hasRenewalRequest(u)}
                  <div class="uc-renewal-box">
                    <strong>{t('Renewal Note:')}</strong>
                    <span>{u.renewal_note || t('Member reported renewal sent')}</span>
                  </div>
                {/if}
              </div>
            </div>

            <!-- Quota, Streams, Curfew & 1-Click Extend -->
            <div class="us-col-limits tnum">
              <span class="us-meta-chip">
                {u.role === 'owner' || u.weekly_quota === 0 ? t('Unlimited Quota') : `${u.used_this_week} / ${u.weekly_quota} ${u.quota_period === 'daily' ? t('today') : t('this week')}`}
              </span>
              {#if u.role !== 'owner'}
                <span class="us-meta-chip">
                  {u.max_streams > 0 ? `${u.max_streams} ${u.max_streams === 1 ? t('stream') : t('streams')}` : t('Default streams')}
                </span>
                {#if u.expires_at}
                  <span class="us-meta-chip warn"><Clock size={11} /> {t('Exp')} {u.expires_at.slice(0, 10)}</span>
                {/if}
                {#if typeof u.grace_days === 'number' && u.grace_days >= 0}
                  <span class="us-meta-chip">{tf('{n}d grace', { n: u.grace_days })}</span>
                {/if}
                {#if userCurfew.enabled}
                  <span class="us-meta-chip indigo">
                    <Moon size={11} /> {#if userCurfew.bedtime_start && userCurfew.wake_time}{userCurfew.bedtime_start}–{userCurfew.wake_time}{/if}{#if userCurfew.daily_limit_minutes > 0} · {userCurfew.daily_limit_minutes}m{/if}
                  </span>
                {/if}
                {#if u.expires_at}
                  <select
                    id="usr-extend-{u.id}"
                    name="usr_extend_{u.id}"
                    class="us-ext-sel"
                    aria-label={tf('Quick extend {name}', { name: u.username })}
                    disabled={extendingUserId === u.id}
                    value=""
                    onchange={(e) => {
                      const days = Number(e.currentTarget.value);
                      e.currentTarget.value = '';
                      if (days === 7) extendUserAccess(u, 7, '+7d');
                      else if (days === 30) extendUserAccess(u, 30, '+30d');
                      else if (days === 90) extendUserAccess(u, 90, '+90d');
                      else if (days === 365) extendUserAccess(u, 365, '+1yr');
                    }}
                  >
                    <option value="">{t('1-Click Extend Access')}…</option>
                    <option value="7">+7d</option>
                    <option value="30">+30d</option>
                    <option value="90">+90d</option>
                    <option value="365">+1yr</option>
                  </select>
                {/if}
              {/if}
            </div>

            <!-- Compact Permission Summary (edited inside Manage) -->
            <div class="us-col-perms">
              {#if u.role === 'owner'}
                <span class="us-owner-perm"><ShieldCheck size={13} /> {t('Full Server Access')}</span>
              {:else}
                {#if u.role === 'member' && u.auto_approve}
                  <span class="us-meta-chip indigo">{t('Auto-Approve')}</span>
                {/if}
                {#if onDemandEnabled && u.can_stream_ondemand}
                  <span class="us-meta-chip indigo"><Zap size={11} /> {t('On-Demand')}</span>
                {/if}
                {#if u.can_download}
                  <span class="us-meta-chip indigo"><Download size={11} /> {t('Downloads')}</span>
                {/if}
                {#if u.can_view_photos}
                  <span class="us-meta-chip indigo"><Image size={11} /> {t('Photos & GIFs')}</span>
                {/if}
                {#if !(u.role === 'member' && u.auto_approve) && !(onDemandEnabled && u.can_stream_ondemand) && !u.can_download && !u.can_view_photos}
                  <span class="us-meta-chip">{t('Standard')}</span>
                {/if}
              {/if}
            </div>

            <!-- Right-Aligned Clean Action Buttons -->
            <div class="us-col-acts">
              {#if u.role === 'kid'}
                <button type="button" class="v-btn xs-u" onclick={() => openAllowlist(u)}>
                  <ShieldCheck size={13} /> {t('Allowlist')}
                </button>
              {/if}
              <button type="button" class="v-btn-ghost xs-u" onclick={() => openManageUser(u)}>
                <SlidersHorizontal size={13} /> {t('Manage')}
              </button>
              {#if canInlineMod}
                <button type="button" class="v-btn-ghost xs-u" onclick={() => toggleDisabled(u)} disabled={isUpdatingUser(u.id)}>
                  {#if u.disabled}<Play size={13} /> {t('Resume')}{:else}<Pause size={13} /> {t('Pause')}{/if}
                </button>
                <button type="button" class="v-btn-ghost xs-u" onclick={() => (passwordTarget = u)}>
                  <KeyRound size={13} /> {t('Password')}
                </button>
                <button type="button" class="v-btn-danger xs-u" onclick={() => deleteUser(u)} disabled={deletingUserId === u.id}>
                  <Trash2 size={13} /> {deletingUserId === u.id ? t('Deleting…') : t('Delete')}
                </button>
              {/if}
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>

  {#if invites.length > 0}
    <section class="v-card">
      <div class="al-head">
        <div>
          <p class="v-kicker">{t('INVITE LINKS (')}{activeInvites.length} {t('ACTIVE)')}</p>
          <h3 style="margin: 0;">{t('Recent Invite Links')}</h3>
        </div>
        {#if activeInvites.length > 0}
          <button type="button" class="v-btn-danger sm-b" onclick={revokeAllInvites} disabled={revokingAllInvites}>
            <Trash2 size={13} /> {revokingAllInvites ? t('Revoking…') : t('Revoke All')}
          </button>
        {/if}
      </div>
      <div class="inv-list">
        {#each invites as inv (inv.id)}
          {@const active = !inv.revoked && !inv.expired && inv.uses < inv.max_uses}
          <div class="inv-row" class:inactive={!active}>
            <div class="inv-info">
              <strong>{inv.label || tf('Invite {code}…', { code: inv.code_prefix })}</strong>
              <span class="sub mono">
                {inv.role === 'kid' ? `${t('Child-Safe')} (${inv.max_rating})` : t('External Member')}
                · {inv.uses}/{inv.max_uses} {t('used')}
                {#if inv.email} · {inv.email}{/if}
                · {inv.revoked ? t('Revoked') : inv.expired ? t('Expired') : inv.uses >= inv.max_uses ? t('Used up') : tf('Expires {date}', { date: inv.expires_at ? inv.expires_at.slice(0, 10) : '—' })}
              </span>
              {#if active}
                <div class="inv-badges tnum">
                  <span class="inv-badge">
                    {inv.weekly_quota === 0 ? t('Unlimited Quota') : `${inv.weekly_quota} / ${inv.quota_period === 'daily' ? t('day') : t('wk')}`}
                  </span>
                  {#if inv.auto_approve && inv.role !== 'kid'}
                    <span class="inv-badge indigo">{t('Auto-Approve')}</span>
                  {/if}
                  {#if inv.can_stream_ondemand}
                    <span class="inv-badge emerald"><Zap size={10} /> {t('On-Demand')}</span>
                  {/if}
                  {#if inv.can_download}
                    <span class="inv-badge emerald"><Download size={10} /> {t('Downloads')}</span>
                  {/if}
                  {#if inv.can_view_photos}
                    <span class="inv-badge emerald"><Image size={10} /> {t('Photos & GIFs')}</span>
                  {/if}
                  {#if inv.max_streams > 0}
                    <span class="inv-badge">{inv.max_streams} {inv.max_streams === 1 ? t('stream') : t('streams')}</span>
                  {/if}
                  {#if inv.account_expires_days > 0}
                    <span class="inv-badge warn"><Clock size={10} /> {tf('{n}d access', { n: inv.account_expires_days })}</span>
                  {/if}
                </div>
              {/if}
            </div>
            {#if active}
              <div class="inv-row-acts">
                {#if Boolean(inv.join_url || (createdInviteId === inv.id && createdInviteURL))}
                  <button type="button" class="v-btn-ghost sm-b" onclick={() => openInviteQr(inv)}>
                    <QrCode size={13} /> {t('Invite QR Code')}
                  </button>
                {/if}
                <button type="button" class="v-btn-danger sm-b" onclick={() => revokeInvite(inv)} disabled={revokingInvId === inv.id}>
                  <Trash2 size={13} /> {t('Revoke')}
                </button>
              </div>
            {:else}
              <span class="v-pill">{inv.revoked ? t('Revoked') : inv.expired ? t('Expired') : t('Completed')}</span>
            {/if}
          </div>
        {/each}
      </div>
    </section>
  {/if}

  <!-- Kids Allowlist Manager Panel -->
  {#if activeKid}
    <section class="v-drawer allow-panel" use:reveal={activeKid.id}>
      <div class="al-head">
        <div>
          <h3 style="margin: 0;">{t('Approved Titles for')} {activeKid.username}</h3>
        </div>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => (activeKid = null)}><X size={14} /> {t('Close')}</button>
      </div>

      <div class="al-tabs" role="tablist" aria-label={t('Allowlist source')}>
        <button type="button" role="tab" class="al-tab" class:active={allowTab === 'library'} aria-selected={allowTab === 'library'} onclick={() => (allowTab = 'library')}>
          <Film size={13} /> {t('Local Library')} ({libraryTotal})
        </button>
        <button type="button" role="tab" class="al-tab" class:active={allowTab === 'discover'} aria-selected={allowTab === 'discover'} onclick={() => (allowTab = 'discover')}>
          <Search size={13} /> {t('Search TMDB')}
        </button>
      </div>

      {#if allowTab === 'library'}
        <div class="al-search">
          <Search size={15} class="al-ic" />
          <input
            id="kid-library-filter"
            name="kid_library_filter"
            class="v-input al-in"
            type="search"
            aria-label={t('Filter titles in your Library')}
            placeholder={t('Filter titles already in your Library…')}
            bind:value={libraryFilter}
            oninput={onLibraryFilter}
          />
        </div>
        {#if libraryLoading && libraryTitles.length === 0}
          <p class="sub">{t('Loading library titles…')}</p>
        {:else if libraryTitles.length === 0}
          <p class="sub">{t('No library titles match your filter.')}</p>
        {:else}
          <div class="hit-row">
            {#each libraryTitles as item (item.id)}
              {@const picked = isLibraryTitleAllowed(item)}
              <button
                type="button"
                class="hit-chip"
                class:picked
                aria-pressed={picked}
                disabled={allowlistBusy}
                onclick={() => toggleLibraryAllowed(item)}
              >
                {#if picked}<Check size={13} />{:else}<Plus size={13} />{/if}
                {#if item.media_type === 'tv'}<Tv size={12} />{:else}<Film size={12} />{/if}
                <span>{item.title}{item.year ? ` (${item.year})` : ''}</span>
              </button>
            {/each}
          </div>
        {/if}
      {:else}
        <div class="al-search">
          <Search size={15} class="al-ic" />
          <input id="usersview-input-7" name="usersview_input_7" class="v-input al-in" type="search" aria-label={t('Search TMDB movies and shows to approve')} placeholder={t('Search TMDB movies & shows to approve for this child…')} bind:value={searchQ} oninput={onAllowSearch} />
        </div>

        {#if searchHits.length > 0}
          <div class="hit-row">
            {#each searchHits.slice(0, 6) as hit}
              <button type="button" class="hit-chip" disabled={allowlistBusy} onclick={() => addAllowed(hit)}>
                <Plus size={13} /> <span>{hit.title} ({hit.year || '—'})</span>
              </button>
            {/each}
          </div>
        {/if}
      {/if}

      <div class="al-chips">
        {#if allowlist.length === 0 && allowedTitleIds.size === 0}
          <p class="sub">{t('Allowlist is currently empty —')} {activeKid.username} {t('sees 0 titles until you approve at least one above.')}</p>
        {:else}
          {#each allowlist as e (e.id)}
            <span class="al-chip">
              <Check size={13} class="ok-c" />
              <strong>{e.title}</strong>
              <span class="tnum">({e.year || e.media_type})</span>
              <button type="button" class="al-rm" disabled={allowlistBusy} onclick={() => removeAllowed(e)} aria-label="{t('Remove')} {e.title}"><X size={12} /></button>
            </span>
          {/each}
        {/if}
      </div>
    </section>
  {/if}
</div>

{#if manageUser}
  <div
    class="mu-bg"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget && !savingManage && !revokingSessions) manageUser = null; }}
  >
    <div class="v-card mu-box" role="dialog" aria-modal="true" aria-labelledby="manage-user-title">
      <div class="mu-head">
        <div class="uc-av" class:owner={manageUser.role === 'owner'} class:kid={manageUser.role === 'kid'}>
          {manageUser.username.slice(0, 1).toUpperCase()}
        </div>
        <div class="mu-title-wrap">
          <p class="v-kicker" style="margin:0;">{t('MANAGE ACCOUNT')}</p>
          <h3 id="manage-user-title">{manageUser.username}</h3>
        </div>
        <button type="button" class="mu-close" aria-label={t('Close')} onclick={() => (manageUser = null)} disabled={savingManage || revokingSessions}>
          <X size={15} />
        </button>
      </div>

      <!-- Sessions & Activity Overview -->
      <div class="mu-stats">
        <div class="mu-stat">
          <span class="mu-stat-lbl">{t('Active Sessions')}</span>
          <strong class="tnum">{manageUser.active_sessions ?? 0}</strong>
        </div>
        <div class="mu-stat">
          <span class="mu-stat-lbl">{t('Paired Devices')}</span>
          <strong class="tnum">{manageUser.paired_devices ?? 0}</strong>
        </div>
        <div class="mu-stat">
          <span class="mu-stat-lbl">{t('Last Seen')}</span>
          <strong class="tnum">{formatLastSeen(manageUser.last_seen_at)}</strong>
        </div>
        <button
          type="button"
          class="v-btn-ghost xs-u mu-signout"
          onclick={() => revokeUserSessions(manageUser)}
          disabled={revokingSessions || savingManage}
        >
          <LogOut size={13} /> {revokingSessions ? t('Signing out…') : t('Sign Out All Sessions')}
        </button>
      </div>

      <form class="mu-form" onsubmit={saveManageUser}>
        <div class="form-grid-2">
          <label class="v-field">
            <span class="v-field-label">{t('Email Address')}</span>
            <input id="manage-user-email" name="manage_user_email" class="v-input" type="email" maxlength="254" placeholder="user@example.com" bind:value={manageEmail} />
          </label>
          <label class="v-field">
            <span class="v-field-label">{t('Role')}</span>
            <select id="manage-user-role" name="manage_user_role" class="v-input" bind:value={manageRole} disabled={!canChangeManageRole}>
              <option value="owner">{t('Owner — Full administrator')}</option>
              <option value="member">{t('Member — Request-Only Portal')}</option>
              <option value="kid">{t('Child — Allowlist-First')}</option>
            </select>
          </label>
          {#if manageRole === 'kid'}
            <label class="v-field">
              <span class="v-field-label">{t('Rating note (not enforced)')}</span>
              <select id="manage-user-rating" name="manage_user_rating" class="v-input" bind:value={manageMaxRating}>
                <option value="G">{t('G / TV-Y — General & Young Children')}</option>
                <option value="TV-G">{t('TV-G — General TV Audiences')}</option>
                <option value="PG">{t('PG / TV-PG — Parental Guidance')}</option>
                <option value="PG-13">{t('PG-13 / TV-14 — Teens')}</option>
              </select>
            </label>
          {/if}
          <div class="v-field">
            <label class="v-field-label" for="manage-user-quota">{t('Request Quota (0 = Unlimited)')}</label>
            <input id="manage-user-quota" name="manage_user_quota" class="v-input" type="number" min="0" max="500" bind:value={manageQuota} />
          </div>
          <label class="v-field">
            <span class="v-field-label">{t('Quota Period')}</span>
            <select id="manage-user-period" name="manage_user_period" class="v-input" bind:value={manageQuotaPeriod}>
              <option value="weekly">{t('Per Week (Rolling 7 days)')}</option>
              <option value="daily">{t('Per Day (Rolling 24 hours)')}</option>
            </select>
          </label>
          {#if manageRole !== 'owner'}
            <label class="v-field">
              <span class="v-field-label">{t('Concurrent Stream Limit')}</span>
              <select id="manage-user-streams" name="manage_user_streams" class="v-input" bind:value={manageMaxStreams}>
                <option value={0}>{t('Server Default (6 streams)')}</option>
                <option value={1}>{t('1 concurrent stream')}</option>
                <option value={2}>{t('2 concurrent streams')}</option>
                <option value={3}>{t('3 concurrent streams')}</option>
                <option value={4}>{t('4 concurrent streams')}</option>
                <option value={6}>{t('6 concurrent streams')}</option>
                <option value={8}>{t('8 concurrent streams')}</option>
              </select>
            </label>
            <div class="v-field">
              <label class="v-field-label" for="manage-user-expires">{t('Account Expiration Date')}</label>
              <div style="display:flex; gap:6px; align-items:center; flex-wrap:wrap;">
                <input id="manage-user-expires" name="manage_user_expires" class="v-input" style="flex:1; min-width:140px;" type="date" bind:value={manageExpiresAt} />
                {#if manageExpiresAt}<button type="button" class="v-btn-ghost xs-b" onclick={() => (manageExpiresAt = '')}>{t('Clear')}</button>{/if}
              </div>
              {#if manageUser.expires_at}
                <div class="mu-extend-bar" role="group" aria-label={t('1-Click Extend Access')}>
                  <span class="mu-ext-kicker">{t('1-Click Extend:')}</span>
                  <button type="button" class="v-btn-ghost xs-b" disabled={extendingUserId === manageUser.id} onclick={() => extendUserAccess(manageUser, 7, '+7d')}>+7d</button>
                  <button type="button" class="v-btn-ghost xs-b" disabled={extendingUserId === manageUser.id} onclick={() => extendUserAccess(manageUser, 30, '+30d')}>+30d</button>
                  <button type="button" class="v-btn-ghost xs-b" disabled={extendingUserId === manageUser.id} onclick={() => extendUserAccess(manageUser, 90, '+90d')}>+90d</button>
                  <button type="button" class="v-btn-ghost xs-b" disabled={extendingUserId === manageUser.id} onclick={() => extendUserAccess(manageUser, 365, '+1yr')}>+1yr</button>
                </div>
              {/if}
            </div>
            <div class="v-field">
              <label class="v-field-label" for="manage-user-grace">{t('Grace / Lapse Days (-1 = Server Default, 0–90)')}</label>
              <div style="display:flex; gap:6px; align-items:center; flex-wrap:wrap;">
                <input id="manage-user-grace" name="manage_user_grace" class="v-input tnum" style="max-width:110px;" type="number" min="-1" max="90" bind:value={manageGraceDays} />
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (manageGraceDays = -1)}>{t('Default')}</button>
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (manageGraceDays = 0)}>0d</button>
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (manageGraceDays = 3)}>3d</button>
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (manageGraceDays = 7)}>7d</button>
              </div>
            </div>
          {/if}
        </div>

        {#if manageRole !== 'owner' && hasRenewalRequest(manageUser)}
          <div class="uc-renewal-box">
            <strong>{t('Renewal Notification Received:')}</strong>
            <span>{manageUser.renewal_note || t('Member sent a renewal notification.')}</span>
          </div>
        {/if}

        {#if manageRole !== 'owner'}
          <div class="mu-curfew-card">
            <div class="toggle-row">
              <div>
                <strong><Moon size={13} /> {t('Bedtime & Daily Screen-Time Curfew')}</strong>
                <span class="sub">{t('Pause playback during bedtime hours or after a daily watch limit.')}</span>
              </div>
              <label class="v-switch">
                <input id="manage-curfew-enabled" name="manage_curfew_enabled" aria-label={t('Enable Curfew')} type="checkbox" bind:checked={manageCurfewEnabled} />
                <span class="v-switch-track"></span>
              </label>
            </div>
            {#if manageCurfewEnabled}
              <div class="mu-curfew-grid">
                <label class="v-field">
                  <span class="v-field-label">{t('Bedtime Start (HH:MM)')}</span>
                  <input id="manage-curfew-start" name="manage_curfew_start" class="v-input tnum" type="time" bind:value={manageCurfewStart} />
                </label>
                <label class="v-field">
                  <span class="v-field-label">{t('Wake Time (HH:MM)')}</span>
                  <input id="manage-curfew-wake" name="manage_curfew_wake" class="v-input tnum" type="time" bind:value={manageCurfewWake} />
                </label>
                <label class="v-field">
                  <span class="v-field-label">{t('Daily Watch Limit (minutes, 0 = None)')}</span>
                  <input id="manage-curfew-daily-min" name="manage_curfew_daily_min" class="v-input tnum" type="number" min="0" max="1440" step="5" bind:value={manageCurfewDailyMin} />
                </label>
              </div>
            {/if}
          </div>
        {/if}

        {#if manageRole === 'member'}
          <div class="toggle-row">
            <div>
              <strong>{t('Auto-Approve Requests')}</strong>
              <span class="sub">{t('Automatically approve requests submitted by this account.')}</span>
            </div>
            <label class="v-switch">
              <input id="manage-user-auto-approve" name="manage_user_auto_approve" aria-label={t('Auto-Approve Requests')} type="checkbox" bind:checked={manageAutoApprove} />
              <span class="v-switch-track"></span>
            </label>
          </div>
        {/if}

        {#if manageRole !== 'owner' && onDemandEnabled}
          <div class="toggle-row">
            <div>
              <strong>{t('Allow On-Demand Streaming')}</strong>
              <span class="sub">{t('Permit streaming approved Library titles on demand without downloading files.')}</span>
            </div>
            <label class="v-switch">
              <input id="manage-user-ondemand" name="manage_user_ondemand" aria-label={t('Allow On-Demand Streaming')} type="checkbox" bind:checked={manageCanStreamOnDemand} />
              <span class="v-switch-track"></span>
            </label>
          </div>
        {/if}

        {#if manageRole !== 'owner'}
          <div class="toggle-row">
            <div>
              <strong>{t('Allow Media Downloads')}</strong>
              <span class="sub">{t('Permit downloading media files directly from the Watch library.')}</span>
            </div>
            <label class="v-switch">
              <input id="manage-user-download" name="manage_user_download" aria-label={t('Allow Media Downloads')} type="checkbox" bind:checked={manageCanDownload} />
              <span class="v-switch-track"></span>
            </label>
          </div>

          <div class="toggle-row">
            <div>
              <strong>{t('Photos & GIFs')}</strong>
              <span class="sub">{t('Permit browsing and playing slideshows from your Photos & GIFs library.')}</span>
            </div>
            <label class="v-switch">
              <input id="manage-user-photos" name="manage_user_photos" aria-label={t('Photos & GIFs')} type="checkbox" bind:checked={manageCanViewPhotos} />
              <span class="v-switch-track"></span>
            </label>
          </div>
        {/if}

        <div class="drawer-acts">
          <button type="button" class="v-btn-ghost" onclick={() => (manageUser = null)} disabled={savingManage}>{t('Cancel')}</button>
          <button type="submit" class="v-btn" disabled={savingManage}><Check size={14} /> {savingManage ? t('Saving…') : t('Save Changes')}</button>
        </div>
      </form>
    </div>
  </div>
{/if}

{#if passwordTarget}
  <AccountSecurityModal targetUser={passwordTarget} {onNotice} onClose={() => (passwordTarget = null)} />
{/if}

{#if qrModalInvite}
  <div
    class="mu-bg"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) qrModalInvite = null; }}
  >
    <div class="v-card qr-modal-box" role="dialog" aria-modal="true" aria-labelledby="invite-qr-modal-title">
      <div class="mu-head">
        <div class="us-head-ic"><QrCode size={18} /></div>
        <div class="mu-title-wrap">
          <p class="v-kicker" style="margin:0;">{t('INVITE QR CODE')}</p>
          <h3 id="invite-qr-modal-title">{qrModalInvite.label || tf('Invite {code}…', { code: qrModalInvite.code_prefix || '' })}</h3>
        </div>
        <button type="button" class="mu-close" aria-label={t('Close')} onclick={() => (qrModalInvite = null)}>
          <X size={15} />
        </button>
      </div>
      {#if qrModalDataUrl && qrModalUrl}
        <div class="qr-stage">
          <div class="qr-white-card">
            <img src={qrModalDataUrl} alt={t('Scannable Invite QR Code')} width="220" height="220" />
          </div>
          <code class="mono qr-url-code">{qrModalUrl}</code>
          <button type="button" class="v-btn sm-b" onclick={() => copyText(qrModalUrl, onNotice)}>
            <Copy size={14} /> {t('Copy Invite Link')}
          </button>
        </div>
      {:else}
        <p class="sub">{t('For security, secret invite codes created in an earlier session are stored hashed. Generate a fresh invite link above to display its scannable QR code.')}</p>
      {/if}
    </div>
  </div>
{/if}

{#if showOpsModal}
  <div
    class="mu-bg"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget && !opsSaving && !lockdownBusy) showOpsModal = false; }}
  >
    <div class="v-card ops-modal-box" role="dialog" aria-modal="true" aria-labelledby="ops-hub-title">
      <div class="mu-head">
        <div class="us-head-ic"><Heart size={18} /></div>
        <div class="mu-title-wrap">
          <p class="v-kicker" style="margin:0;">{t('OWNER ACCESS & SERVER CONTROLS')}</p>
          <h3 id="ops-hub-title">{t('Supporter, Announcements & Lockdown')}</h3>
        </div>
        <button type="button" class="mu-close" aria-label={t('Close')} onclick={() => (showOpsModal = false)} disabled={opsSaving || lockdownBusy}>
          <X size={15} />
        </button>
      </div>

      <div class="al-tabs" role="tablist" aria-label={t('Server management sections')}>
        <button type="button" role="tab" class="al-tab" class:active={opsTab === 'supporter'} aria-selected={opsTab === 'supporter'} onclick={() => (opsTab = 'supporter')}>
          <Heart size={13} /> {t('Supporter & Wallets')}
        </button>
        <button type="button" role="tab" class="al-tab" class:active={opsTab === 'sleep'} aria-selected={opsTab === 'sleep'} onclick={() => (opsTab = 'sleep')}>
          <Moon size={13} /> {t('Sleep / Binge Cap')}
        </button>
        <button type="button" role="tab" class="al-tab" class:active={opsTab === 'announcement'} aria-selected={opsTab === 'announcement'} onclick={() => (opsTab = 'announcement')}>
          <Bell size={13} /> {t('Announcements')}
        </button>
        <button type="button" role="tab" class="al-tab" class:active={opsTab === 'lockdown'} aria-selected={opsTab === 'lockdown'} onclick={() => (opsTab = 'lockdown')}>
          <ShieldAlert size={13} /> {t('Panic Lockdown')}
        </button>
      </div>

      {#if opsLoading}
        <p class="sub">{t('Loading configuration…')}</p>
      {:else if supLoadFailed && (opsTab === 'supporter' || opsTab === 'sleep')}
        <div class="v-card err-card" role="alert">
          <span>{t('Could not load these settings. Nothing was changed.')}</span>
          <button type="button" class="v-btn-ghost sm-b" onclick={loadOpsHub}>{t('Retry')}</button>
        </div>
      {:else if opsTab === 'supporter'}
        <form class="ops-form" onsubmit={saveSupporterConfig}>
          <div class="toggle-row">
            <div>
              <strong>{t('Enable Server Supporter & Renewal Portal')}</strong>
              <span class="sub">{t('Show payment links, crypto wallets, and renewal notification tools to members.')}</span>
            </div>
            <label class="v-switch">
              <input id="sup-cfg-enabled" name="sup_cfg_enabled" aria-label={t('Enable Server Supporter & Renewal Portal')} type="checkbox" bind:checked={supEnabled} />
              <span class="v-switch-track"></span>
            </label>
          </div>

          <div class="form-grid-2">
            <label class="v-field">
              <span class="v-field-label">{t('Portal Headline')}</span>
              <input id="sup-cfg-headline" name="sup_cfg_headline" class="v-input" type="text" maxlength="120" bind:value={supHeadline} />
            </label>
            <label class="v-field">
              <span class="v-field-label">{t('Default Grace / Lapse Window (Days, 0–30)')}</span>
              <input id="sup-cfg-grace-days" name="sup_cfg_grace_days" class="v-input tnum" type="number" min="0" max="30" bind:value={supDefaultGraceDays} />
            </label>
          </div>

          <label class="v-field">
            <span class="v-field-label">{t('Owner Message')}</span>
            <textarea id="sup-cfg-message" name="sup_cfg_message" class="v-input" rows="2" maxlength="600" placeholder={t('Thank you for helping cover storage and bandwidth costs…')} bind:value={supMessage}></textarea>
          </label>

          <div class="ops-subcard">
            <span class="v-kicker">{t('PAYMENT LINKS (HTTPS ONLY)')}</span>
            <div class="form-grid-2">
              <label class="v-field">
                <span class="v-field-label">PayPal</span>
                <input id="sup-link-paypal" name="sup_link_paypal" class="v-input" type="url" placeholder="https://paypal.me/yourname" bind:value={supPaypalUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">Stripe</span>
                <input id="sup-link-stripe" name="sup_link_stripe" class="v-input" type="url" placeholder="https://buy.stripe.com/..." bind:value={supStripeUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">Ko-fi</span>
                <input id="sup-link-kofi" name="sup_link_kofi" class="v-input" type="url" placeholder="https://ko-fi.com/..." bind:value={supKofiUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">Cash App</span>
                <input id="sup-link-cashapp" name="sup_link_cashapp" class="v-input" type="url" placeholder="https://cash.app/$..." bind:value={supCashappUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">Venmo</span>
                <input id="sup-link-venmo" name="sup_link_venmo" class="v-input" type="url" placeholder="https://venmo.com/..." bind:value={supVenmoUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">BTCPay</span>
                <input id="sup-link-btcpay" name="sup_link_btcpay" class="v-input" type="url" placeholder="https://btcpay.example.com/..." bind:value={supBtcpayUrl} />
              </label>
              <label class="v-field">
                <span class="v-field-label">{t('Custom Button Label')}</span>
                <input id="sup-link-custom-label" name="sup_link_custom_label" class="v-input" type="text" maxlength="40" placeholder={t('Support Link')} bind:value={supCustomLabel} />
              </label>
              <label class="v-field">
                <span class="v-field-label">{t('Custom Link URL')}</span>
                <input id="sup-link-custom-url" name="sup_link_custom_url" class="v-input" type="url" placeholder="https://..." bind:value={supCustomUrl} />
              </label>
            </div>
          </div>

          <div class="ops-subcard">
            <span class="v-kicker">{t('SUGGESTED ACCESS TIERS (30D / 90D / 1YR)')}</span>
            <div class="ops-tiers-grid">
              {#each supTiers as tier, idx (tier.key + ':' + idx)}
                <div class="ops-tier-edit">
                  <label class="v-field">
                    <span class="v-field-label">{t('Label')}</span>
                    <input id="sup-tier-label-{idx}" name="sup_tier_label_{idx}" class="v-input" type="text" bind:value={tier.label} />
                  </label>
                  <label class="v-field">
                    <span class="v-field-label">{t('Suggested Amount')}</span>
                    <input id="sup-tier-amount-{idx}" name="sup_tier_amount_{idx}" class="v-input" type="text" placeholder="e.g. $5" bind:value={tier.amount} />
                  </label>
                  <label class="v-field">
                    <span class="v-field-label">{t('Days')}</span>
                    <input id="sup-tier-days-{idx}" name="sup_tier_days_{idx}" class="v-input tnum" type="number" min="1" max="3650" bind:value={tier.days} />
                  </label>
                </div>
              {/each}
            </div>
          </div>

          <div class="ops-subcard">
            <div class="ops-subhead">
              <span class="v-kicker"><Coins size={12} /> {t('CRYPTO WALLETS WITH LIVE QR PREVIEW')}</span>
              <button
                type="button"
                class="v-btn-ghost xs-b"
                onclick={() => { supWallets = [...supWallets, { coin: 'BTC', network: 'Mainnet', address: '' }]; }}
              >
                <Plus size={13} /> {t('Add Wallet')}
              </button>
            </div>
            {#if supWallets.length === 0}
              <p class="sub">{t('No crypto wallets configured yet.')}</p>
            {:else}
              <div class="ops-wallet-list">
                {#each supWallets as w, idx (idx)}
                  <div class="ops-wallet-row">
                    {#if supWalletQrs[idx]}
                      <img class="ops-wallet-qr" src={supWalletQrs[idx]} alt="{w.coin} QR" width="56" height="56" />
                    {/if}
                    <label class="v-field ops-w-coin">
                      <span class="v-field-label">{t('Coin')}</span>
                      <select id="sup-wallet-coin-{idx}" name="sup_wallet_coin_{idx}" class="v-input" bind:value={w.coin}>
                        {#each SUPPORTED_COINS as c (c)}
                          <option value={c}>{c}</option>
                        {/each}
                      </select>
                    </label>
                    <label class="v-field ops-w-net">
                      <span class="v-field-label">{t('Network')}</span>
                      <input id="sup-wallet-net-{idx}" name="sup_wallet_net_{idx}" class="v-input" type="text" placeholder="Mainnet / ERC-20 / SPL" bind:value={w.network} />
                    </label>
                    <label class="v-field ops-w-addr">
                      <span class="v-field-label">{t('Wallet Address')}</span>
                      <input id="sup-wallet-addr-{idx}" name="sup_wallet_addr_{idx}" class="v-input mono" type="text" placeholder={t('Paste public receiving address')} bind:value={w.address} />
                    </label>
                    <button
                      type="button"
                      class="v-btn-danger xs-b ops-w-del"
                      aria-label={t('Remove wallet')}
                      onclick={() => { supWallets = supWallets.filter((_, i) => i !== idx); }}
                    >
                      <Trash2 size={13} />
                    </button>
                  </div>
                {/each}
              </div>
            {/if}
          </div>

          <div class="ops-subcard">
            <div class="toggle-row">
              <div>
                <strong>{t('Auto-Renewal HMAC Webhook')}</strong>
                <span class="sub">{t('Automatically extend member access when your signed payment webhook fires.')}</span>
              </div>
              <label class="v-switch">
                <input id="sup-webhook-enabled" name="sup_webhook_enabled" aria-label={t('Auto-Renewal HMAC Webhook')} type="checkbox" bind:checked={supWebhookEnabled} />
                <span class="v-switch-track"></span>
              </label>
            </div>
            <div class="ops-webhook-row">
              <div class="ops-wh-col">
                <span class="v-field-label">{t('Webhook Endpoint')}</span>
                <code class="mono ops-wh-code">{publicOrigin || (typeof window !== 'undefined' ? window.location.origin : '')}/api/v1/supporter/webhook</code>
              </div>
              <button
                type="button"
                class="v-btn-ghost xs-b"
                onclick={() => copyText(`${publicOrigin || (typeof window !== 'undefined' ? window.location.origin : '')}/api/v1/supporter/webhook`, onNotice)}
              >
                <Copy size={13} /> {t('Copy URL')}
              </button>
            </div>
            <div class="ops-webhook-row">
              <div class="ops-wh-col">
                <span class="v-field-label">{t('HMAC Signing Secret')}</span>
                <code class="mono ops-wh-code">{supWebhookSecret || (supHasWebhookSecret ? t('Signing secret is configured (hidden for security). Click Rotate Secret to generate a new one.') : t('Click Rotate Secret to mint a signing secret'))}</code>
              </div>
              {#if supWebhookSecret}
                <button type="button" class="v-btn-ghost xs-b" onclick={() => copyText(supWebhookSecret, onNotice)}>
                  <Copy size={13} /> {t('Copy')}
                </button>
              {/if}
              <button type="button" class="v-btn-ghost xs-b" disabled={rotatingWebhookSecret} onclick={rotateWebhookHmacSecret}>
                <RotateCw size={13} /> {rotatingWebhookSecret ? t('Rotating…') : t('Rotate Secret')}
              </button>
            </div>
          </div>

          <div class="ops-subcard">
            <div class="ops-subhead">
              <span class="v-kicker"><Sparkles size={12} /> {t('ONBOARDING WELCOME STEPS')}</span>
              <button
                type="button"
                class="v-btn-ghost xs-b"
                onclick={() => { supWelcomeSteps = [...supWelcomeSteps, { title: '', body: '' }]; }}
              >
                <Plus size={13} /> {t('Add Step')}
              </button>
            </div>
            {#if supWelcomeSteps.length === 0}
              <p class="sub">{t('Using built-in 4-step Getting Started guide. Add custom steps to tailor onboarding for your members.')}</p>
            {:else}
              <div class="ops-steps-list">
                {#each supWelcomeSteps as st, idx (idx)}
                  <div class="ops-step-row">
                    <label class="v-field">
                      <span class="v-field-label">{t('Step')} {idx + 1} {t('Title')}</span>
                      <input id="sup-welcome-title-{idx}" name="sup_welcome_title_{idx}" class="v-input" type="text" maxlength="100" bind:value={st.title} />
                    </label>
                    <label class="v-field">
                      <span class="v-field-label">{t('Description')}</span>
                      <input id="sup-welcome-body-{idx}" name="sup_welcome_body_{idx}" class="v-input" type="text" maxlength="320" bind:value={st.body} />
                    </label>
                    <button
                      type="button"
                      class="v-btn-danger xs-b ops-w-del"
                      aria-label={t('Remove step')}
                      onclick={() => { supWelcomeSteps = supWelcomeSteps.filter((_, i) => i !== idx); }}
                    >
                      <Trash2 size={13} />
                    </button>
                  </div>
                {/each}
              </div>
            {/if}
          </div>

          <div class="drawer-acts">
            <button type="button" class="v-btn-ghost" onclick={() => (showOpsModal = false)}>{t('Close')}</button>
            <button type="submit" class="v-btn" disabled={opsSaving}>
              <Check size={14} /> {opsSaving ? t('Saving…') : t('Save Supporter Settings')}
            </button>
          </div>
        </form>

      {:else if opsTab === 'sleep'}
        <form class="ops-form" onsubmit={saveSleepPolicy}>
          <div class="toggle-row">
            <div>
              <strong>{t('Enable Unattended Sleep / Binge Cap Policy')}</strong>
              <span class="sub">{t('Disabled by default. Prevents forgotten overnight streams from tying up transcoders and bandwidth.')}</span>
            </div>
            <label class="v-switch">
              <input id="sleep-policy-enabled" name="sleep_policy_enabled" aria-label={t('Enable Unattended Sleep / Binge Cap Policy')} type="checkbox" bind:checked={sleepPolicyEnabled} />
              <span class="v-switch-track"></span>
            </label>
          </div>

          <div class="form-grid-2">
            <label class="v-field">
              <span class="v-field-label">{t('Minimum User Sleep Timer (minutes)')}</span>
              <input
                id="sleep-policy-min-minutes"
                name="sleep_policy_min_minutes"
                class="v-input tnum"
                type="number"
                min="0"
                max="720"
                required
                bind:value={sleepMinMinutes}
              />
              <span class="sub">{t('Users cannot pick a sleep timer lower than this floor.')} {t('0 = no limit')}</span>
            </label>
            <label class="v-field">
              <span class="v-field-label">{t('Max Unattended Playback (minutes)')}</span>
              <input
                id="sleep-policy-max-idle"
                name="sleep_policy_max_idle"
                class="v-input tnum"
                type="number"
                min="0"
                max="720"
                required
                bind:value={sleepMaxIdleMinutes}
              />
              <span class="sub">{t('Prompts “Still watching?” and pauses idle streams after this limit.')} {t('0 = no limit')}</span>
            </label>
          </div>

          <div class="drawer-acts">
            <button type="button" class="v-btn-ghost" onclick={() => (showOpsModal = false)}>{t('Close')}</button>
            <button type="submit" class="v-btn" disabled={opsSaving}>
              <Check size={14} /> {opsSaving ? t('Saving…') : t('Save Sleep Policy')}
            </button>
          </div>
        </form>

      {:else if opsTab === 'announcement'}
        <div class="ops-form">
          <div class="ops-restart-bar" class:safe={activeStreamsCount === 0}>
            <div class="ops-restart-txt">
              {#if activeStreamsCount === 0}
                <span class="v-pill emerald">{t('Safe to Restart')}</span>
                <span>{t('0 active playback streams right now.')}</span>
              {:else}
                <span class="v-pill amber">{tf('{n} Active Stream(s)', { n: activeStreamsCount })}</span>
                <span>{t('Viewers are currently streaming — consider posting a maintenance notice first.')}</span>
              {/if}
            </div>
            <button type="button" class="v-btn-ghost xs-b" onclick={refreshStreamCount}>
              <RotateCw size={13} /> {t('Refresh')}
            </button>
          </div>

          <div class="toggle-row">
            <div>
              <strong>{t('Show Server-Wide Announcement Banner')}</strong>
              <span class="sub">{t('Displayed across the top of the app for every signed-in viewer.')}</span>
            </div>
            <label class="v-switch">
              <input id="ann-cfg-enabled" name="ann_cfg_enabled" aria-label={t('Show Server-Wide Announcement Banner')} type="checkbox" bind:checked={annEnabled} />
              <span class="v-switch-track"></span>
            </label>
          </div>

          <div class="form-grid-2">
            <label class="v-field">
              <span class="v-field-label">{t('Banner Tone')}</span>
              <select id="ann-cfg-level" name="ann_cfg_level" class="v-input" bind:value={annLevel}>
                <option value="info">{t('Info (Indigo)')}</option>
                <option value="warn">{t('Warning (Amber)')}</option>
                <option value="maintenance">{t('Maintenance (Coral)')}</option>
              </select>
            </label>
            <div class="toggle-row" style="align-self:end; padding-bottom:6px;">
              <div>
                <strong>{t('Allow Viewers to Dismiss')}</strong>
              </div>
              <label class="v-switch">
                <input id="ann-cfg-dismissible" name="ann_cfg_dismissible" aria-label={t('Allow Viewers to Dismiss')} type="checkbox" bind:checked={annDismissible} />
                <span class="v-switch-track"></span>
              </label>
            </div>
          </div>

          <label class="v-field">
            <span class="v-field-label" style="display:flex; justify-content:space-between; align-items:center;">
              <span>{t('Announcement Text')}</span>
              <span class="tnum" style="opacity:0.75;">{annMessage.length} / 320</span>
            </span>
            <textarea
              id="ann-cfg-message"
              name="ann_cfg_message"
              class="v-input"
              rows="3"
              maxlength="320"
              placeholder={t('e.g. Brief server restart tonight at 11:30 PM for storage maintenance.')}
              value={annMessage}
              oninput={(e) => {
                const next = e.currentTarget.value;
                if (!annMessage.trim() && next.trim()) annEnabled = true;
                annMessage = next;
              }}
            ></textarea>
          </label>

          <div class="drawer-acts">
            <button type="button" class="v-btn-ghost" disabled={opsSaving} onclick={() => saveAnnouncementBanner(true)}>
              {t('Clear Banner')}
            </button>
            <button type="button" class="v-btn" disabled={opsSaving} onclick={() => saveAnnouncementBanner(false)}>
              <Check size={14} /> {opsSaving ? t('Publishing…') : t('Save Announcement')}
            </button>
          </div>
        </div>

      {:else if opsTab === 'lockdown'}
        <div class="ops-form">
          <div class="ops-lockdown-card" class:active={lockdownActive}>
            <div class="ops-ld-header">
              <ShieldAlert size={20} />
              <div>
                <strong>
                  {lockdownActive
                    ? t('Server Lockdown is ACTIVE — Non-owner access & downloads are frozen')
                    : t('Panic / Lockdown Mode is Standby')}
                </strong>
                <span class="sub">
                  {t('Instantly freezes all member & kid sessions, blocks new sign-ins and invite redemptions, and halts non-owner downloads while keeping Owner access open.')}
                </span>
              </div>
            </div>

            {#if !lockdownActive}
              <div class="toggle-row">
                <div>
                  <strong>{t('Kick Non-Owner Active Sessions')}</strong>
                  <span class="sub">{t('Immediately sign out and stop active streams for all non-owner accounts.')}</span>
                </div>
                <label class="v-switch">
                  <input id="lockdown-kick-sessions" name="lockdown_kick_sessions" aria-label={t('Kick Non-Owner Active Sessions')} type="checkbox" bind:checked={lockdownKickSessions} />
                  <span class="v-switch-track"></span>
                </label>
              </div>

              <label class="v-field">
                <span class="v-field-label">{t('Optional Lockdown Message')}</span>
                <input
                  id="lockdown-reason"
                  name="lockdown_reason"
                  class="v-input"
                  type="text"
                  maxlength="200"
                  placeholder={t('e.g. Server temporarily paused for maintenance.')}
                  bind:value={lockdownReason}
                />
              </label>

              <button type="button" class="v-btn-danger sm-b" disabled={lockdownBusy} onclick={() => setPanicLockdown(true)}>
                <ShieldAlert size={15} />
                <span>{lockdownBusy ? t('Activating Lockdown…') : t('Activate Panic Lockdown')}</span>
              </button>
            {:else}
              <button type="button" class="v-btn sm-b" disabled={lockdownBusy} onclick={() => setPanicLockdown(false)}>
                <Unlock size={15} />
                <span>{lockdownBusy ? t('Unlocking…') : t('Unlock Server & Restore Access')}</span>
              </button>
            {/if}
          </div>
        </div>
      {/if}
    </div>
  </div>
{/if}

<style>
  .bypass-note {
    margin: 0 0 14px;
    padding: 10px 14px;
    border-radius: 10px;
    font-size: 0.84rem;
    line-height: 1.45;
    color: var(--text);
    background: rgba(234, 179, 8, 0.1);
    border: 1px solid rgba(234, 179, 8, 0.35);
  }
  .us-wrap { width: 100%; display: flex; flex-direction: column; gap: 16px; min-width: 0; }
  .us-head {
    display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap;
    padding: 4px 2px 2px;
  }
  .us-head-l { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .us-head-ic {
    width: 38px; height: 38px; border-radius: 11px; flex-shrink: 0;
    display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.16); color: #a5b4fc;
    border: 1px solid rgba(129, 140, 248, 0.28);
  }
  .us-head h2 { margin: 0; font-size: 1.18rem; font-weight: 750; color: #f8fafc; letter-spacing: -0.01em; }
  .us-head-sub { margin: 2px 0 0; font-size: 0.79rem; color: var(--muted); }
  .sm-b { height: 34px; font-size: 0.8rem; padding: 0 13px; }
  .xs-u { height: 30px; font-size: 0.76rem; padding: 0 10px; gap: 5px; }

  .preset-bar {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 8px;
    margin-bottom: 14px;
  }
  .preset-card {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 3px;
    padding: 9px 11px;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.55);
    color: #e2e8f0;
    text-align: left;
    cursor: pointer;
    transition: border-color 0.14s ease, background 0.14s ease;
  }
  .preset-card:hover {
    border-color: rgba(129, 140, 248, 0.5);
    background: rgba(30, 41, 59, 0.65);
  }
  .preset-card.active {
    border-color: rgba(129, 140, 248, 0.85);
    background: rgba(99, 102, 241, 0.18);
  }
  .preset-top {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.8rem;
    color: #f8fafc;
  }
  .preset-sub {
    font-size: 0.71rem;
    color: var(--muted);
    line-height: 1.3;
  }

  .us-filter-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .us-search-wrap {
    position: relative;
    flex: 1 1 240px;
    max-width: 360px;
    display: flex;
    align-items: center;
  }
  :global(.us-search-ic) {
    position: absolute;
    left: 12px;
    color: var(--dim);
    pointer-events: none;
  }
  .us-search-in { padding-left: 34px; height: 36px; font-size: 0.84rem; }
  .us-role-tabs {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .us-rtab {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
    padding: 0 11px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.55);
    color: #cbd5e1;
    font-size: 0.77rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease;
  }
  .us-rtab:hover { border-color: rgba(129, 140, 248, 0.45); color: #f8fafc; }
  .us-rtab.active {
    background: rgba(99, 102, 241, 0.2);
    border-color: rgba(129, 140, 248, 0.7);
    color: #e0e7ff;
  }
  .us-rtab span { font-size: 0.72rem; opacity: 0.75; }
  .us-empty { padding: 24px 18px; text-align: center; }

  .form-grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  .kid-note {
    margin-top: 14px; display: flex; align-items: center; gap: 10px; padding: 11px 14px;
    border-radius: 10px; background: rgba(34, 197, 94, 0.1); border: 1px solid rgba(34, 197, 94, 0.3);
    color: #86efac; font-size: 0.82rem; line-height: 1.45;
  }
  .toggle-row { display: flex; justify-content: space-between; align-items: center; gap: 16px; }
  .sub { display: block; font-size: 0.8rem; color: var(--muted); margin-top: 2px; }
  .drawer-acts { display: flex; justify-content: flex-end; gap: 10px; margin-top: 16px; }

  .us-table-card { padding: 0 !important; overflow: hidden; }
  .us-table-head {
    display: grid;
    grid-template-columns: minmax(210px, 1.3fr) minmax(190px, 1.1fr) minmax(240px, 1.3fr) minmax(260px, 1.4fr);
    gap: 14px; align-items: center;
    padding: 11px 18px;
    font-size: 0.68rem; font-weight: 800; letter-spacing: 0.08em; text-transform: uppercase;
    color: var(--muted);
    background: rgba(8, 13, 25, 0.55);
    border-bottom: 1px solid var(--stroke);
  }
  .us-th-right { text-align: right; }
  .us-rows { display: flex; flex-direction: column; }
  .us-row {
    display: grid;
    grid-template-columns: minmax(210px, 1.3fr) minmax(190px, 1.1fr) minmax(240px, 1.3fr) minmax(260px, 1.4fr);
    gap: 14px; align-items: center;
    padding: 14px 18px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.1);
    transition: background 0.14s ease;
  }
  .us-row:last-child { border-bottom: none; }
  .us-row:hover { background: rgba(30, 41, 59, 0.35); }
  .us-row.is-paused { opacity: 0.68; }
  .us-row.is-kid { background: rgba(16, 185, 129, 0.03); }

  .us-col-id { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .uc-av {
    width: 38px; height: 38px; border-radius: 50%; flex-shrink: 0;
    display: grid; place-items: center; font-weight: 800; font-size: 0.94rem;
    background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border: 1.5px solid rgba(99, 102, 241, 0.5);
  }
  .uc-av.owner { background: rgba(245, 158, 11, 0.18); color: #fbbf24; border-color: rgba(245, 158, 11, 0.55); }
  .uc-av.kid { background: rgba(34, 197, 94, 0.18); color: #4ade80; border-color: rgba(34, 197, 94, 0.55); }
  .uc-id { min-width: 0; display: flex; flex-direction: column; gap: 3px; }
  .uc-name-line { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .uc-id h4 { margin: 0; font-size: 0.96rem; font-weight: 700; color: #f8fafc; overflow-wrap: anywhere; }

  .us-col-limits { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .us-meta-chip {
    display: inline-flex; align-items: center; gap: 4px; padding: 4px 9px; border-radius: 7px;
    font-size: 0.74rem; font-weight: 600; color: #cbd5e1;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .us-meta-chip.warn { color: #fcd34d; border-color: rgba(245, 158, 11, 0.35); background: rgba(245, 158, 11, 0.08); }

  .us-col-perms { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .us-owner-perm {
    display: inline-flex; align-items: center; gap: 6px; font-size: 0.78rem; font-weight: 600; color: #6ee7b7;
  }

  .us-col-acts { display: flex; align-items: center; justify-content: flex-end; gap: 6px; flex-wrap: wrap; }

  @media (max-width: 1080px) {
    .us-table-head { display: none; }
    .us-row {
      grid-template-columns: 1fr;
      gap: 11px;
      padding: 15px 16px;
    }
    .us-col-acts { justify-content: flex-start; }
  }

  .create-box, .allow-panel { scroll-margin-top: 72px; }
  .al-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 14px; }
  .al-tabs { display: flex; gap: 8px; margin-bottom: 12px; flex-wrap: wrap; }
  .al-tab {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 12px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22); background: rgba(15, 23, 42, 0.55);
    color: #cbd5e1; font-size: 0.78rem; font-weight: 650; cursor: pointer;
  }
  .al-tab.active {
    background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.7); color: #e0e7ff;
  }
  .al-search { position: relative; display: flex; align-items: center; margin-bottom: 12px; }
  :global(.al-ic) { position: absolute; left: 13px; color: var(--dim); pointer-events: none; }
  .al-in { padding-left: 36px; }
  .hit-row { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 14px; max-height: 220px; overflow-y: auto; }
  .hit-chip {
    display: inline-flex; align-items: center; gap: 5px; padding: 6px 11px; border-radius: 8px;
    border: 1px solid rgba(99, 102, 241, 0.35); background: rgba(99, 102, 241, 0.12);
    color: #e0e7ff; font-size: 0.78rem; font-weight: 600; cursor: pointer;
  }
  .hit-chip:hover { background: rgba(99, 102, 241, 0.25); }
  .hit-chip.picked {
    border-color: rgba(34, 197, 94, 0.45);
    background: rgba(34, 197, 94, 0.16);
    color: #dcfce7;
  }
  .al-chips { display: flex; flex-wrap: wrap; gap: 8px; }
  .al-chip {
    display: inline-flex; align-items: center; gap: 6px; padding: 6px 10px; border-radius: 999px;
    background: rgba(34, 197, 94, 0.12); border: 1px solid rgba(34, 197, 94, 0.32);
    color: #dcfce7; font-size: 0.8rem;
  }
  :global(.ok-c) { color: #4ade80; }
  .al-rm { border: none; background: transparent; color: #94a3b8; cursor: pointer; display: grid; place-items: center; padding: 0; border-radius: 999px; }
  .al-rm:hover { color: #f87171; }

  .inv-badges { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 6px; }
  .inv-badge {
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 6px;
    font-size: 0.71rem; font-weight: 600; color: #cbd5e1;
    background: rgba(30, 41, 59, 0.75); border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .inv-badge.indigo { color: #c7d2fe; background: rgba(99, 102, 241, 0.16); border-color: rgba(129, 140, 248, 0.35); }
  .inv-badge.emerald { color: #a7f3d0; background: rgba(16, 185, 129, 0.14); border-color: rgba(52, 211, 153, 0.35); }
  .inv-badge.warn { color: #fcd34d; background: rgba(245, 158, 11, 0.12); border-color: rgba(245, 158, 11, 0.35); }

  /* Manage User Modal */
  .mu-bg {
    position: fixed; inset: 0; z-index: 1200; display: grid; place-items: center; padding: 16px;
    background: rgba(2, 6, 23, 0.72); backdrop-filter: blur(4px); overflow-y: auto;
  }
  .mu-box {
    width: min(640px, 100%); max-height: calc(100vh - 32px); overflow-y: auto;
    padding: 20px; display: flex; flex-direction: column; gap: 16px;
  }
  .mu-head { display: flex; align-items: center; gap: 12px; }
  .mu-title-wrap { flex: 1; min-width: 0; }
  .mu-title-wrap h3 { margin: 2px 0 0; font-size: 1.08rem; color: #f8fafc; overflow-wrap: anywhere; }
  .mu-close {
    display: grid; place-items: center; width: 38px; height: 38px; flex-shrink: 0; border-radius: 9px; cursor: pointer;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.6); color: #cbd5e1;
  }
  .mu-stats {
    display: flex; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .mu-stat { display: flex; flex-direction: column; gap: 2px; min-width: 96px; }
  .mu-stat-lbl { font-size: 0.7rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em; color: var(--muted); }
  .mu-stat strong { font-size: 0.92rem; color: #f8fafc; }
  .mu-signout { margin-left: auto; }
  .mu-form { display: flex; flex-direction: column; gap: 14px; }

  @media (max-width: 860px) { .preset-bar { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 720px) { .form-grid-2 { grid-template-columns: 1fr; } }
  @media (max-width: 480px) { .preset-bar { grid-template-columns: 1fr; } }
  @media (pointer: coarse) {
    .sm-b { min-height: 44px; padding: 0 14px; }
    .xs-u { min-height: 40px; padding: 0 12px; }
    .al-rm { min-width: 36px; min-height: 36px; }
    .mu-close { min-width: 44px; min-height: 44px; }
  }
  .err-card {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    border-color: rgba(239, 68, 68, 0.45) !important; background: rgba(239, 68, 68, 0.1) !important;
    color: #fca5a5; font-size: 0.85rem; margin-bottom: 14px;
  }
  .top-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .uc-email { display: inline-flex; align-items: center; gap: 5px; font-size: 0.74rem; color: var(--muted); margin-bottom: 4px; }
  .inv-plate {
    margin-top: 14px; display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px; background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
  }
  .inv-plate code { display: block; margin-top: 4px; font-size: 0.78rem; color: #fde68a; word-break: break-all; }
  .inv-list { display: flex; flex-direction: column; gap: 8px; margin-top: 10px; }
  .inv-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 10px 12px; border-radius: 10px; background: rgba(15, 23, 42, 0.55); border: 1px solid var(--stroke);
  }
  .inv-row.inactive { opacity: 0.6; }
  .inv-info { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .inv-row-acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .inv-qr-thumb {
    border-radius: 8px; background: #fff; padding: 4px; flex-shrink: 0;
  }
  .ops-hub-btn {
    border-color: rgba(244, 114, 182, 0.38); color: #fbcfe8; background: rgba(236, 72, 153, 0.1);
  }
  .uc-renewal-box {
    margin-top: 4px; padding: 6px 9px; border-radius: 8px;
    background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(52, 211, 153, 0.35);
    color: #d1fae5; font-size: 0.74rem; line-height: 1.38; word-break: break-word;
  }
  .us-meta-chip.indigo {
    color: #c7d2fe; border-color: rgba(129, 140, 248, 0.38); background: rgba(99, 102, 241, 0.14);
  }
  .us-ext-sel {
    height: 24px; padding: 0 7px; border-radius: 6px;
    border: 1px solid rgba(129, 140, 248, 0.35); background: rgba(30, 41, 59, 0.8);
    color: #c7d2fe; font-size: 0.71rem; font-weight: 700; cursor: pointer;
  }
  .mu-extend-bar {
    display: flex; align-items: center; gap: 5px; flex-wrap: wrap; margin-top: 7px;
  }
  .mu-ext-kicker {
    font-size: 0.71rem; font-weight: 700; color: var(--muted); margin-right: 2px;
  }
  .mu-curfew-card {
    padding: 12px 14px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.58); border: 1px solid rgba(129, 140, 248, 0.2);
    display: flex; flex-direction: column; gap: 12px;
  }
  .mu-curfew-grid {
    display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px;
  }
  .qr-modal-box {
    width: min(400px, 100%); padding: 20px; display: flex; flex-direction: column; gap: 16px;
  }
  .qr-stage {
    display: flex; flex-direction: column; align-items: center; gap: 12px;
  }
  .qr-white-card {
    padding: 10px; border-radius: 12px; background: #ffffff; display: grid; place-items: center;
  }
  .qr-white-card img { display: block; }
  .qr-url-code {
    width: 100%; padding: 8px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.75); border: 1px solid rgba(148, 163, 184, 0.18);
    font-size: 0.74rem; color: #cbd5e1; word-break: break-all; text-align: center;
  }
  .ops-modal-box {
    width: min(760px, 100%); max-height: calc(100vh - 32px); overflow-y: auto;
    padding: 22px; display: flex; flex-direction: column; gap: 16px;
  }
  .ops-form {
    display: flex; flex-direction: column; gap: 14px;
  }
  .ops-subcard {
    padding: 13px 14px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex; flex-direction: column; gap: 11px;
  }
  .ops-subhead {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
  }
  .ops-tiers-grid {
    display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px;
  }
  .ops-tier-edit {
    padding: 10px; border-radius: 9px; background: rgba(2, 6, 23, 0.45);
    border: 1px solid rgba(148, 163, 184, 0.12);
    display: flex; flex-direction: column; gap: 8px;
  }
  .ops-wallet-list, .ops-steps-list {
    display: flex; flex-direction: column; gap: 9px;
  }
  .ops-wallet-row {
    display: flex; align-items: flex-end; gap: 8px; flex-wrap: wrap;
    padding: 10px; border-radius: 9px; background: rgba(2, 6, 23, 0.45);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .ops-wallet-qr {
    border-radius: 6px; background: #fff; padding: 3px; flex-shrink: 0; align-self: center;
  }
  .ops-w-coin { width: 96px; flex-shrink: 0; }
  .ops-w-net { width: 150px; flex-shrink: 0; }
  .ops-w-addr { flex: 1 1 200px; min-width: 0; }
  .ops-w-del { height: 38px; flex-shrink: 0; }
  .ops-step-row {
    display: grid; grid-template-columns: minmax(140px, 0.8fr) minmax(200px, 1.6fr) auto;
    gap: 8px; align-items: end;
  }
  .ops-webhook-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap;
  }
  .ops-wh-col { flex: 1; min-width: 200px; display: flex; flex-direction: column; gap: 3px; }
  .ops-wh-code {
    padding: 7px 10px; border-radius: 8px; background: rgba(2, 6, 23, 0.6);
    border: 1px solid rgba(148, 163, 184, 0.16); font-size: 0.75rem; color: #e2e8f0; word-break: break-all;
  }
  .ops-restart-bar {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 11px 14px; border-radius: 10px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
    font-size: 0.82rem; color: #fde68a;
  }
  .ops-restart-bar.safe {
    background: rgba(34, 197, 94, 0.1); border-color: rgba(34, 197, 94, 0.35); color: #dcfce7;
  }
  .ops-restart-txt { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; }
  .ops-lockdown-card {
    padding: 16px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(248, 113, 113, 0.35);
    display: flex; flex-direction: column; gap: 14px;
  }
  .ops-lockdown-card.active {
    background: rgba(153, 27, 27, 0.22); border-color: rgba(248, 113, 113, 0.7);
  }
  .ops-ld-header {
    display: flex; align-items: flex-start; gap: 11px; color: #fecaca;
  }
  .ops-ld-header :global(svg) { flex-shrink: 0; color: #f87171; margin-top: 2px; }
  @media (max-width: 720px) {
    .mu-curfew-grid, .ops-tiers-grid, .ops-step-row { grid-template-columns: 1fr; }
  }
</style>
