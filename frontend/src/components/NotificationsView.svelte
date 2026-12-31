<script module>
  /**
   * A reload puts the saved email settings into the form only when nothing typed there is unsaved.
   *
   * @param {{ loaded: boolean, dirty: boolean }} form
   */
  export function reloadReplacesEmailForm({ loaded, dirty }) {
    return !loaded || !dirty;
  }
</script>

<script>
  import EmptyState from './EmptyState.svelte';
  import { t, tf, timeAgo } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { scrollMotion } from '../lib/a11y.js';
  import { onMount } from 'svelte';
  import {
    ArrowLeft, Bell, Plus, Trash2, Send, Pencil, CheckCircle2,
    AlertTriangle, Clock, X, Webhook, Save, PlugZap, Mail
  } from '@lucide/svelte';

  let { onBack, onNotice } = $props();

  const PROVIDERS = [
    {
      id: 'discord',
      name: 'Discord',
      badge: 'Chat',
      placeholder: 'https://discord.com/api/webhooks/<ID>/<TOKEN>',
      hint: 'In Discord: Channel Settings → Integrations → Webhooks → Copy Webhook URL.',
    },
    {
      id: 'slack',
      name: 'Slack',
      badge: 'Chat',
      placeholder: 'https://hooks.slack.com/services/T000/B000/XXXX',
      hint: 'In Slack: Create an Incoming Webhook app and paste the hooks.slack.com URL.',
    },
    {
      id: 'telegram',
      name: 'Telegram',
      badge: 'Bot',
      placeholder: 'https://api.telegram.org/bot<BOT_TOKEN>/sendMessage?chat_id=<CHAT_ID>',
      hint: 'Create a bot via @BotFather and append ?chat_id=<your_chat_id> to the sendMessage URL.',
    },
    {
      id: 'ntfy',
      name: 'ntfy',
      badge: 'Push',
      placeholder: 'https://ntfy.sh/vibarr-my-alerts',
      hint: 'Works with ntfy.sh or your self-hosted ntfy server — just pick a unique topic name.',
    },
    {
      id: 'gotify',
      name: 'Gotify',
      badge: 'Self-Hosted',
      placeholder: 'https://gotify.example.com/message?token=<APP_TOKEN>',
      hint: 'Create an Application in Gotify and paste /message?token=<APP_TOKEN>.',
    },
    {
      id: 'pushover',
      name: 'Pushover',
      badge: 'Mobile',
      placeholder: 'https://api.pushover.net/1/messages.json?token=<APP_TOKEN>&user=<USER_KEY>',
      hint: 'Include both your Pushover App Token (?token=) and User Key (&user=).',
    },
    {
      id: 'homeassistant',
      name: 'Home Assistant',
      badge: 'Smart Home',
      placeholder: 'http://homeassistant.local:8123/api/webhook/<WEBHOOK_ID>',
      hint: 'Use a Webhook Trigger automation in Home Assistant to trigger lights, TTS, or mobile push.',
    },
    {
      id: 'apprise',
      name: 'Apprise',
      badge: '100+ Apps',
      placeholder: 'http://apprise:8000/notify/vibarr',
      hint: 'Sends Apprise JSON ({title, body, type}) to reach Email, Matrix, Mattermost, Teams, Signal, and 100+ services.',
    },
    {
      id: 'email',
      name: 'Email (SMTP)',
      badge: 'Email',
      placeholder: 'alerts@example.com',
      hint: 'Uses your Built-in Email (SMTP) server configured on this page. Enter the recipient email address.',
    },
    {
      id: 'generic',
      name: 'Generic JSON',
      badge: 'Custom',
      placeholder: 'https://hooks.example.com/vibarr',
      hint: 'Sends structured JSON ({app, event, data, ts}) to n8n, Make, Zapier, or custom scripts.',
    },
  ];

  let hooks = $state([]);
  let catalog = $state([]);
  let loading = $state(false);
  let loadError = $state('');
  let testingId = $state(0);
  let deletingId = $state(0);
  let togglingId = $state(0);
  let rowTestResults = $state({});
  let editorEl = $state(null);

  // Add / Edit drawer state
  let editorOpen = $state(false);
  let editingId = $state(0);
  let edName = $state('');
  let edKind = $state('discord');
  let edURL = $state('');
  let edAllEvents = $state(true);
  let edEvents = $state([]);
  let edError = $state('');
  let edSaving = $state(false);
  let draftTesting = $state(false);
  let draftTestResult = $state(null);

  // Built-in SMTP Email Delivery state
  let smtpOpen = $state(false);
  let smtpPresets = $state([]);
  let smtpEnabled = $state(false);
  let smtpProvider = $state('gmail');
  let smtpHost = $state('');
  let smtpPort = $state(587);
  let smtpTLSMode = $state('starttls');
  let smtpUsername = $state('');
  let smtpPassword = $state('');
  let smtpHasPassword = $state(false);
  let smtpClearPassword = $state(false);
  let smtpFromAddress = $state('');
  let smtpFromName = $state('Vibarr');
  let smtpNotifyApproved = $state(true);
  let smtpNotifyDenied = $state(true);
  let smtpNotifyOwner = $state(false);
  let smtpTestTo = $state('');
  let smtpSaving = $state(false);
  let smtpTesting = $state(false);
  let smtpError = $state('');
  let smtpTestResult = $state(null);
  let smtpLoaded = $state(false);
  let smtpLoadError = $state('');
  let smtpSavedSnap = $state('');

  function currentSMTPSnap() {
    return JSON.stringify({
      enabled: smtpEnabled,
      provider: smtpProvider,
      host: smtpHost.trim(),
      port: Number(smtpPort) || 587,
      tls_mode: smtpTLSMode,
      username: smtpUsername.trim(),
      from_address: smtpFromAddress.trim(),
      from_name: smtpFromName.trim() || 'Vibarr',
      notify_request_approved: smtpNotifyApproved,
      notify_request_denied: smtpNotifyDenied,
      notify_owner_new_request: smtpNotifyOwner,
    });
  }

  const smtpDirty = $derived(
    smtpLoaded && (currentSMTPSnap() !== smtpSavedSnap || Boolean(smtpPassword) || smtpClearPassword)
  );
  const smtpStandardPorts = [587, 465, 2525, 25];

  const activeSMTPPreset = $derived(smtpPresets.find((p) => p.id === smtpProvider) || smtpPresets[0] || null);

  const activeProvider = $derived(PROVIDERS.find((p) => p.id === edKind) || PROVIDERS[0]);

  const categories = $derived.by(() => {
    const order = ['requests', 'library', 'downloads', 'automation', 'system'];
    const labels = {
      requests: 'Requests',
      library: 'Library',
      downloads: 'Downloads & Archives',
      automation: 'Automation',
      system: 'System Health',
    };
    return order.map((cat) => ({
      id: cat,
      label: labels[cat],
      items: catalog.filter((e) => e.category === cat),
    })).filter((g) => g.items.length > 0);
  });

  function kindLabel(k) {
    return PROVIDERS.find((p) => p.id === k)?.name || 'JSON';
  }

  function hostOnly(rawURL, kind = '') {
    if (kind === 'email') {
      return rawURL || 'Configured recipient';
    }
    try {
      const u = new URL(rawURL);
      return `${u.protocol}//${u.host}/…`;
    } catch {
      return 'Configured endpoint';
    }
  }

  function relTime(ts) {
    if (!ts) return '';
    const s = Math.max(0, Math.floor((Date.now() - Date.parse(ts)) / 1000));
    if (!Number.isFinite(s)) return ts;
    return timeAgo(s);
  }

  let loadSeq = 0;

  async function loadAll() {
    const seq = ++loadSeq;
    loading = true;
    loadError = '';
    try {
      const [hRes, cRes, eRes, epRes] = await Promise.all([
        fetch('/api/v1/webhooks'),
        fetch('/api/v1/webhooks/event-types'),
        fetch('/api/v1/email/config'),
        fetch('/api/v1/email/presets'),
      ]);
      if (seq !== loadSeq) return;
      if (hRes.ok) {
        const nextHooks = await hRes.json();
        if (seq !== loadSeq) return;
        hooks = nextHooks;
        rowTestResults = {};
      } else {
        const d = await hRes.json().catch(() => ({}));
        if (seq !== loadSeq) return;
        loadError = d.detail || `Unable to load notification channels (HTTP ${hRes.status}).`;
      }
      if (cRes.ok) {
        const cat = (await cRes.json()).events || [];
        if (seq !== loadSeq) return;
        catalog = cat;
      }
      if (epRes.ok) {
        const presets = await epRes.json();
        if (seq !== loadSeq) return;
        smtpPresets = presets;
      }
      if (eRes.ok) {
        // Webhook actions reload this page too; unsaved typing in the email form must survive that.
        if (reloadReplacesEmailForm({ loaded: smtpLoaded, dirty: smtpDirty })) {
          const ec = await eRes.json();
          if (seq !== loadSeq) return;
          smtpEnabled = !!ec.enabled;
          smtpProvider = ec.provider || 'gmail';
          smtpHost = ec.host || '';
          smtpPort = ec.port || 587;
          smtpTLSMode = ec.tls_mode || 'starttls';
          smtpUsername = ec.username || '';
          smtpHasPassword = !!ec.has_password;
          smtpPassword = '';
          smtpClearPassword = false;
          smtpFromAddress = ec.from_address || '';
          smtpFromName = ec.from_name || 'Vibarr';
          smtpNotifyApproved = ec.notify_request_approved !== false;
          smtpNotifyDenied = ec.notify_request_denied !== false;
          smtpNotifyOwner = !!ec.notify_owner_new_request;
          if (!smtpTestTo && ec.from_address) smtpTestTo = ec.from_address;
          smtpLoaded = true;
          smtpLoadError = '';
          smtpSavedSnap = currentSMTPSnap();
        }
      } else if (!smtpLoaded) {
        const d = await eRes.json().catch(() => ({}));
        if (seq !== loadSeq) return;
        if (!smtpLoaded) {
          smtpLoadError = d.detail || `Unable to load saved email settings (HTTP ${eRes.status}). Reload before saving.`;
        }
      }
    } catch {
      if (seq !== loadSeq) return;
      loadError = 'Network error loading notification channels.';
      if (!smtpLoaded) smtpLoadError = 'Network error loading saved email settings. Reload before saving.';
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  function focusEditor() {
    requestAnimationFrame(() => {
      editorEl?.scrollIntoView({ behavior: scrollMotion(), block: 'nearest' });
      document.getElementById('notif-name')?.focus();
    });
  }

  function pickSMTPPreset(p) {
    smtpProvider = p.id;
    if (p.host) smtpHost = p.host;
    if (p.port) smtpPort = p.port;
    if (p.tls_mode) smtpTLSMode = p.tls_mode;
    smtpError = '';
    smtpTestResult = null;
  }

  async function saveSMTP(e) {
    e?.preventDefault();
    if (smtpSaving || !smtpLoaded) return;
    smtpError = '';
    smtpTestResult = null;
    smtpSaving = true;
    try {
      const payload = {
        enabled: smtpEnabled,
        provider: smtpProvider,
        host: smtpHost.trim(),
        port: Number(smtpPort) || 587,
        tls_mode: smtpTLSMode,
        username: smtpUsername.trim(),
        from_address: smtpFromAddress.trim(),
        from_name: smtpFromName.trim() || 'Vibarr',
        notify_request_approved: smtpNotifyApproved,
        notify_request_denied: smtpNotifyDenied,
        notify_owner_new_request: smtpNotifyOwner,
      };
      if (smtpPassword) payload.password = smtpPassword;
      if (smtpClearPassword) payload.clear_password = true;
      const res = await fetch('/api/v1/email/config', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        smtpError = data.detail || 'Could not save email settings.';
        return;
      }
      smtpHasPassword = !!data.has_password;
      smtpPassword = '';
      smtpClearPassword = false;
      smtpSavedSnap = currentSMTPSnap();
      onNotice?.(data.enabled ? 'SMTP email delivery saved and enabled.' : 'SMTP email settings saved.');
    } catch {
      smtpError = 'Network error saving SMTP settings.';
    } finally {
      smtpSaving = false;
    }
  }

  async function sendTestSMTP() {
    if (smtpTesting || !smtpLoaded || smtpDirty) return;
    smtpError = '';
    smtpTestResult = null;
    smtpTesting = true;
    try {
      const res = await fetch('/api/v1/email/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ to: smtpTestTo.trim() }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok && data.ok) {
        smtpTestResult = { ok: true, detail: `${data.detail} (${data.elapsed_ms}ms)` };
      } else {
        smtpTestResult = { ok: false, detail: data.detail || `SMTP test failed (HTTP ${res.status}).` };
      }
    } catch {
      smtpTestResult = { ok: false, detail: 'Network error testing SMTP connection.' };
    } finally {
      smtpTesting = false;
    }
  }

  function openNew(presetKind = 'discord') {
    const prov = PROVIDERS.find((p) => p.id === presetKind) || PROVIDERS[0];
    editingId = 0;
    edName = `${prov.name} Alerts`;
    edKind = prov.id;
    edURL = '';
    edAllEvents = true;
    edEvents = [];
    edError = '';
    draftTestResult = null;
    editorOpen = true;
    focusEditor();
  }

  async function pickProvider(prov) {
    if (editingId && edKind !== prov.id) {
      const ok = await confirmAction({
        title: t('Switch Notification Platform'),
        message: tf('Switch this notification platform from {from} to {to}? You may need to update the URL format.', { from: activeProvider.name, to: prov.name }),
        confirmLabel: t('Switch'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    edKind = prov.id;
    if (!editingId && (!edName.trim() || PROVIDERS.some((p) => edName.trim() === `${p.name} Alerts`))) {
      edName = `${prov.name} Alerts`;
    }
    edError = '';
    draftTestResult = null;
  }

  let editingSavedMaskedURL = $state('');

  function openEdit(hk) {
    editingId = hk.id;
    edName = hk.name;
    edKind = hk.kind || 'generic';
    edURL = '';
    editingSavedMaskedURL = hk.url || '';
    const isAll = !hk.events?.length || hk.events.includes('*') || hk.events.includes('all');
    edAllEvents = isAll;
    edEvents = isAll ? [] : [...hk.events];
    edError = '';
    draftTestResult = null;
    editorOpen = true;
    focusEditor();
  }

  function toggleEvent(evType) {
    if (edEvents.includes(evType)) {
      edEvents = edEvents.filter((x) => x !== evType);
    } else {
      edEvents = [...edEvents, evType];
    }
  }

  async function testDraft() {
    edError = '';
    draftTestResult = null;
    if (!edURL.trim()) {
      edError = edKind === 'email' ? t('Enter a recipient email address first.') : 'Enter a notification endpoint URL first.';
      return;
    }
    if (draftTesting) return;
    draftTesting = true;
    try {
      const res = await fetch('/api/v1/webhooks/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ kind: edKind, url: edURL.trim() }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        draftTestResult = data;
      } else {
        draftTestResult = { ok: false, detail: data.detail || 'Validation failed.' };
      }
    } catch (err) {
      draftTestResult = { ok: false, detail: `Network error testing endpoint: ${err?.message || 'request failed'}` };
    } finally {
      draftTesting = false;
    }
  }

  async function saveWebhook(e) {
    e.preventDefault();
    edError = '';
    if (edSaving) return;
    if (!edAllEvents && edEvents.length === 0) {
      edError = 'Pick at least one event or enable "Send me every type of alert".';
      return;
    }
    edSaving = true;
    const eventsPayload = edAllEvents ? ['*'] : edEvents;
    try {
      const isEdit = editingId > 0;
      const payload = {
        name: edName.trim(),
        kind: edKind,
        events: eventsPayload,
      };
      if (!isEdit || edURL.trim() !== '') {
        payload.url = edURL.trim();
      }
      const res = await fetch(isEdit ? `/api/v1/webhooks/${editingId}` : '/api/v1/webhooks', {
        method: isEdit ? 'PATCH' : 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        edError = data.detail || 'Failed to save notification webhook.';
        return;
      }
      editorOpen = false;
      edURL = '';
      onNotice?.(isEdit ? `Updated “${data.name}”.` : `Added “${data.name}”.`);
      await loadAll();
    } catch (err) {
      edError = `Network error saving notification: ${err?.message || 'request failed'}`;
    } finally {
      edSaving = false;
    }
  }

  async function toggleEnabled(hk) {
    if (togglingId === hk.id) return;
    const nextVal = !hk.enabled;
    hk.enabled = nextVal;
    togglingId = hk.id;
    try {
      const res = await fetch(`/api/v1/webhooks/${hk.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: nextVal }),
      });
      if (!res.ok) {
        hooks = hooks.map((x) => (x.id === hk.id ? { ...x, enabled: !nextVal } : x));
        const err = await res.json().catch(() => ({}));
        onNotice?.(err.detail || 'Failed to update notification state.');
      } else {
        hooks = hooks.map((x) => (x.id === hk.id ? { ...x, enabled: nextVal } : x));
      }
    } catch {
      hooks = hooks.map((x) => (x.id === hk.id ? { ...x, enabled: !nextVal } : x));
      onNotice?.('Network error updating notification state.');
    } finally {
      togglingId = 0;
    }
  }

  async function testWebhook(hk) {
    if (testingId) return;
    testingId = hk.id;
    try {
      const res = await fetch(`/api/v1/webhooks/${hk.id}/test`, { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      const ok = res.ok && data.ok !== false;
      const detail = data.detail || (ok ? 'Delivered' : 'Failed');
      await loadAll();
      rowTestResults = { ...rowTestResults, [hk.id]: { ok, detail } };
      onNotice?.(ok ? `“${hk.name}”: ${detail}` : (data.detail || `Test failed for “${hk.name}”.`));
    } catch (err) {
      rowTestResults = { ...rowTestResults, [hk.id]: { ok: false, detail: 'Network error' } };
      onNotice?.(`Network error testing “${hk.name}”: ${err?.message || 'request failed'}`);
    } finally {
      testingId = 0;
    }
  }

  async function deleteWebhook(hk) {
    if (deletingId === hk.id) return;
    const ok = await confirmAction({
      title: t('Delete Notification Channel'),
      message: tf('Delete notification channel “{name}”? You will stop receiving alerts on this endpoint.', { name: hk.name }),
      confirmLabel: t('Delete'),
      tone: 'danger',
    });
    if (!ok) return;
    deletingId = hk.id;
    try {
      const res = await fetch(`/api/v1/webhooks/${hk.id}`, { method: 'DELETE' });
      if (res.ok) {
        if (editingId === hk.id) editorOpen = false;
        onNotice?.(`Deleted “${hk.name}”.`);
        await loadAll();
      } else {
        const err = await res.json().catch(() => ({}));
        onNotice?.(err.detail || `Failed to delete “${hk.name}”.`);
      }
    } catch (err) {
      onNotice?.(`Network error deleting “${hk.name}”: ${err?.message || 'request failed'}`);
    } finally {
      deletingId = 0;
    }
  }

  onMount(loadAll);
</script>

<div class="nv-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><Bell size={14} class="c-ic" /> {t('Automation')} <span class="c-sep">›</span> <strong>{t('Notifications & Webhooks')}</strong></span>
    </div>
    <button type="button" class="v-btn sm-b" onclick={() => openNew('discord')}><Plus size={14} /> Add Notification</button>
  </div>

  <!-- 1-Click Provider Launcher Strip -->
  <section class="v-card prov-strip">
    <div class="prov-head">
      <div>
        <h3>{t('Choose a Platform')}</h3>
      </div>
    </div>
    <div class="prov-grid">
      {#each PROVIDERS as p (p.id)}
        <button
          type="button"
          class="prov-tile"
          class:active={editorOpen && edKind === p.id} aria-pressed={editorOpen && edKind === p.id}
          onclick={() => (editorOpen ? pickProvider(p) : openNew(p.id))}
        >
          <strong>{p.name}</strong>
          <span class="prov-tag">{p.badge}</span>
        </button>
      {/each}
    </div>
  </section>

  {#if editorOpen}
    <form class="v-card editor-card" bind:this={editorEl} onsubmit={saveWebhook}>
      <div class="ed-head">
        <div>
          <h3>{editingId ? `Edit ${activeProvider.name} Notification` : `New ${activeProvider.name} Notification`}</h3>
          <p class="sub">{t(activeProvider.hint)} {t('Tokens and secret URLs are never exposed in logs or error status.')}</p>
        </div>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => { editorOpen = false; edURL = ''; }}><X size={14} /> Close</button>
      </div>

      <div class="ed-grid-2">
        <label class="v-field">
          <span class="v-field-label">Display Name</span>
          <input id="notif-name" name="notif_name" class="v-input" type="text" placeholder="Family Discord" bind:value={edName} required />
        </label>
        <label class="v-field">
          <span class="v-field-label">Platform / Format</span>
          <select id="notif-kind" name="notif_kind" class="v-input" bind:value={edKind} onchange={() => { draftTestResult = null; edError = ''; }}>
            {#each PROVIDERS as p (p.id)}
              <option value={p.id}>{p.name} ({p.badge})</option>
            {/each}
          </select>
        </label>
      </div>

      {#if edKind === 'email' && !smtpEnabled}
        <div class="smtp-warn-strip" role="status">
          <span>{t('Built-in Email (SMTP) is currently off. Configure and enable it below before sending email notifications.')}</span>
          <button
            type="button"
            class="v-btn-ghost xs-b"
            onclick={() => {
              smtpOpen = true;
              requestAnimationFrame(() => document.getElementById('smtp-settings-card')?.scrollIntoView({ behavior: scrollMotion(), block: 'nearest' }));
            }}
          >
            <Mail size={12} /> {t('Configure SMTP')}
          </button>
        </div>
      {/if}

      <label class="v-field">
        <span class="v-field-label">
          {#if edKind === 'email'}
            {t('Recipient Email Address')} {t(editingId ? '(leave blank to keep saved recipient)' : '(uses Built-in Email SMTP)')}
          {:else}
            {activeProvider.name} {t('Endpoint URL')}{#if editingId} {t('(leave blank to keep saved secret URL)')}{/if}
          {/if}
        </span>
        <input
          id="notif-url"
          name="notif_url"
          class="v-input mono"
          type={edKind === 'email' ? 'email' : 'text'}
          inputmode={edKind === 'email' ? 'email' : 'url'}
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
          placeholder={editingId ? `Saved: ${editingSavedMaskedURL} — ${edKind === 'email' ? 'enter a new address only to replace' : 'paste a new URL only to replace'}` : activeProvider.placeholder}
          bind:value={edURL}
          oninput={() => { draftTestResult = null; }}
          required={!editingId}
        />
        {#if edKind === 'ntfy'}
          <span class="v-field-hint">For protected ntfy topics, append <code>?token=tk_...</code> (masked automatically after save).</span>
        {/if}
      </label>

      {#if draftTestResult}
        <div class="test-strip" role="status" aria-live="polite" class:ok={draftTestResult.ok} class:fail={!draftTestResult.ok}>
          {#if draftTestResult.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
          <span>{draftTestResult.detail}</span>
        </div>
      {/if}

      <div class="ev-section">
        <label class="all-toggle">
          <input id="notif-ev-all" name="notif_ev_all" type="checkbox" bind:checked={edAllEvents} />
          <div>
            <strong>Send me every type of alert</strong>
            <span>Uncheck to select specific request, library, download, automation, or system events.</span>
          </div>
        </label>

        {#if !edAllEvents}
          <div class="cat-grid">
            {#each categories as cat}
              <fieldset class="cat-box">
                <legend>{t(cat.label)}</legend>
                {#each cat.items as ev}
                  <label class="ev-check">
                    <input
                      id="notif-ev-{ev.type.toLowerCase().replace(/[^a-z0-9]/g, '-')}"
                      name="notif_ev_{ev.type.toLowerCase().replace(/[^a-z0-9]/g, '_')}"
                      type="checkbox"
                      checked={edEvents.includes(ev.type)}
                      onchange={() => toggleEvent(ev.type)}
                    />
                    <div>
                      <strong>{t(ev.label)}</strong>
                      <span>{t(ev.description)}</span>
                    </div>
                  </label>
                {/each}
              </fieldset>
            {/each}
          </div>
        {/if}
      </div>

      {#if edError}
        <div class="err-strip" role="alert">{edError}</div>
      {/if}

      <div class="ed-foot">
        <button type="button" class="v-btn-ghost" onclick={testDraft} disabled={draftTesting || !edURL.trim()}>
          <PlugZap size={14} /> {draftTesting ? 'Testing…' : 'Test Connection'}
        </button>
        <button type="submit" class="v-btn" disabled={edSaving}>
          <Save size={15} /> {edSaving ? 'Saving…' : editingId ? 'Save Changes' : 'Save Notification'}
        </button>
      </div>
    </form>
  {/if}

  {#if loading && hooks.length === 0}
    <section class="v-card"><p class="muted">Loading notification endpoints…</p></section>
  {:else if loadError}
    <section class="v-card err-load-card">
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost sm-b" onclick={loadAll}>Retry</button>
    </section>
  {:else if hooks.length === 0 && !editorOpen}
    <section class="v-card">
      <EmptyState icon={Webhook} title={t('No notification channels yet')} text={t('Pick a platform above to get alerts for requests, approvals, downloads and disk space.')} />
    </section>
  {:else}
    <div class="hk-list">
      {#each hooks as hk (hk.id)}
        <article class="v-card hk-card" class:disabled={!hk.enabled}>
          <div class="hk-top">
            <div class="hk-id">
              <span class="hk-kind-badge {hk.kind}">{kindLabel(hk.kind)}</span>
              <div>
                <strong>{hk.name}</strong>
                <span class="hk-host mono">{hostOnly(hk.url, hk.kind)}</span>
              </div>
            </div>

            <div class="hk-right">
              {#if rowTestResults[hk.id]}
                <span class="v-pill tnum" class:emerald={rowTestResults[hk.id].ok} class:crimson={!rowTestResults[hk.id].ok}>
                  {#if rowTestResults[hk.id].ok}<CheckCircle2 size={12} />{:else}<AlertTriangle size={12} />{/if}
                  {rowTestResults[hk.id].detail}
                </span>
              {:else if !hk.last_sent_at}
                <span class="v-pill"><Clock size={12} /> Never sent</span>
              {:else if hk.last_status >= 200 && hk.last_status < 300 && !hk.last_error}
                <span class="v-pill emerald tnum"><CheckCircle2 size={12} /> {hk.kind === 'email' ? 'Sent' : `HTTP ${hk.last_status}`} · {relTime(hk.last_sent_at)}</span>
              {:else}
                <span class="v-pill crimson" title={hk.last_error}><AlertTriangle size={12} /> {hk.last_status ? `HTTP ${hk.last_status}` : 'Delivery failed'} · {relTime(hk.last_sent_at)}</span>
              {/if}

              <label class="en-switch" title="Enable / disable notification">
                <input
                  id="notif-enabled-{hk.id}"
                  name="notif_enabled_{hk.id}"
                  type="checkbox"
                  aria-label="Enable {hk.name}"
                  checked={hk.enabled}
                  disabled={togglingId === hk.id}
                  onchange={() => toggleEnabled(hk)}
                />
                <span>{hk.enabled ? 'On' : 'Off'}</span>
              </label>
            </div>
          </div>

          {#if hk.last_error}
            <div class="hk-err">{hk.last_error}</div>
          {/if}

          <div class="hk-foot">
            <div class="hk-evs">
              {#if !hk.events?.length || hk.events.includes('*') || hk.events.includes('all')}
                <span class="ev-chip all">All Events (*)</span>
              {:else}
                {#each hk.events as ev}
                  <span class="ev-chip mono">{ev}</span>
                {/each}
              {/if}
            </div>
            <div class="hk-acts">
              <button type="button" class="v-btn-ghost xs-b" onclick={() => testWebhook(hk)} disabled={testingId === hk.id || deletingId === hk.id}>
                <Send size={12} /> {testingId === hk.id ? 'Sending…' : 'Send Test'}
              </button>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => openEdit(hk)} disabled={deletingId === hk.id}><Pencil size={12} /> Edit</button>
              <button type="button" class="v-btn-danger xs-b" onclick={() => deleteWebhook(hk)} disabled={deletingId === hk.id} aria-label="Delete {hk.name}"><Trash2 size={12} /></button>
            </div>
          </div>
        </article>
      {/each}
    </div>
  {/if}

  <!-- Built-in Optional Email Delivery (SMTP) -->
  <section id="smtp-settings-card" class="v-card smtp-card">
    <div class="smtp-head">
      <div class="smtp-title-wrap">
        <span class="hk-kind-badge smtp"><Mail size={13} /> Email (SMTP)</span>
        <div>
          <h3>Email Invites, Alerts &amp; Automation</h3>
          <p class="sub">Optional built-in SMTP delivery for automation notifications, user invite links, and request status updates.</p>
        </div>
      </div>
      <div class="smtp-head-acts">
        <span class="v-pill" class:emerald={smtpEnabled && !!smtpHost} class:amber={!smtpEnabled}>
          {smtpEnabled && smtpHost ? `Active · ${smtpHost}` : 'Off'}
        </span>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => (smtpOpen = !smtpOpen)}>
          {smtpOpen ? 'Hide' : 'Configure SMTP'}
        </button>
      </div>
    </div>

    {#if smtpOpen}
      <form class="smtp-form" onsubmit={saveSMTP}>
        {#if smtpPresets.length > 0}
          <div class="prov-grid">
            {#each smtpPresets as p (p.id)}
              <button
                type="button"
                class="prov-tile"
                class:active={smtpProvider === p.id} aria-pressed={smtpProvider === p.id}
                onclick={() => pickSMTPPreset(p)}
              >
                <strong>{p.name}</strong>
                <span class="prov-tag">{p.badge}</span>
              </button>
            {/each}
          </div>
        {/if}

        {#if activeSMTPPreset}
          <p class="sub" style="margin:0;">{t(activeSMTPPreset.hint)}</p>
        {/if}

        <label class="all-toggle">
          <input id="smtp-enabled" name="smtp_enabled" type="checkbox" bind:checked={smtpEnabled} />
          <div>
            <strong>Enable Outbound Email Delivery</strong>
            <span>Allow Vibarr to send invite links and request status emails using your SMTP server.</span>
          </div>
        </label>

        <div class="smtp-grid-3">
          <label class="v-field">
            <span class="v-field-label">SMTP Host</span>
            <input id="smtp-host" name="smtp_host" class="v-input" type="text" placeholder="smtp.gmail.com" bind:value={smtpHost} />
          </label>
          <label class="v-field">
            <span class="v-field-label">Port</span>
            <select id="smtp-port" name="smtp_port" class="v-input" bind:value={smtpPort}>
              <option value={587}>{t('587 — STARTTLS (Recommended)')}</option>
              <option value={465}>{t('465 — Implicit TLS (SSL)')}</option>
              <option value={2525}>{t('2525 — Alternate Relay')}</option>
              <option value={25}>{t('25 — Standard / Local Relay')}</option>
              {#if smtpPort && !smtpStandardPorts.includes(Number(smtpPort))}
                <option value={Number(smtpPort)}>{smtpPort} — {t('Custom Port')}</option>
              {/if}
            </select>
          </label>
          <label class="v-field">
            <span class="v-field-label">Security (TLS Mode)</span>
            <select id="smtp-tls-mode" name="smtp_tls_mode" class="v-input" bind:value={smtpTLSMode}>
              <option value="starttls">{t('STARTTLS (Required Upgrade)')}</option>
              <option value="tls">{t('Implicit TLS (Port 465)')}</option>
              <option value="plain">{t('Plain (Local Relay Only)')}</option>
            </select>
          </label>
        </div>

        <div class="smtp-grid-2">
          <label class="v-field">
            <span class="v-field-label">SMTP Username</span>
            <input
              id="smtp-username"
              name="smtp_username"
              class="v-input"
              type="text"
              autocomplete="off"
              placeholder="you@gmail.com or resend"
              bind:value={smtpUsername}
              onblur={() => {
                const u = smtpUsername.trim();
                if (!smtpFromAddress.trim() && /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(u)) {
                  smtpFromAddress = u;
                }
              }}
            />
          </label>
          <label class="v-field">
            <span class="v-field-label">SMTP Password / App Password (Write-Only)</span>
            <input
              id="smtp-password"
              name="smtp_password"
              class="v-input"
              type="password"
              autocomplete="new-password"
              placeholder={smtpHasPassword ? 'Saved (enter new value to replace)' : 'App password or SMTP API key'}
              bind:value={smtpPassword}
            />
          </label>
          <label class="v-field">
            <span class="v-field-label">From Email Address</span>
            <input id="smtp-from-addr" name="smtp_from_addr" class="v-input" type="email" maxlength="254" placeholder="vibarr@yourdomain.com" bind:value={smtpFromAddress} />
          </label>
          <label class="v-field">
            <span class="v-field-label">From Display Name</span>
            <input id="smtp-from-name" name="smtp_from_name" class="v-input" type="text" maxlength="80" placeholder="Vibarr" bind:value={smtpFromName} />
          </label>
        </div>

        {#if smtpHasPassword}
          <label class="ev-check">
            <input id="smtp-clear-pw" name="smtp_clear_pw" type="checkbox" bind:checked={smtpClearPassword} />
            <div>
              <strong>Clear saved SMTP password on next save</strong>
              <span>Changing the SMTP host also clears any saved password automatically.</span>
            </div>
          </label>
        {/if}

        <div class="smtp-toggles">
          <label class="ev-check">
            <input id="smtp-notify-approved" name="smtp_notify_approved" type="checkbox" bind:checked={smtpNotifyApproved} />
            <div>
              <strong>Email User on Request Approved</strong>
              <span>Automatically email members (who have an email saved) when their request is approved.</span>
            </div>
          </label>
          <label class="ev-check">
            <input id="smtp-notify-denied" name="smtp_notify_denied" type="checkbox" bind:checked={smtpNotifyDenied} />
            <div>
              <strong>Email User on Request Declined</strong>
              <span>Let members know if a request was declined.</span>
            </div>
          </label>
          <label class="ev-check">
            <input id="smtp-notify-owner" name="smtp_notify_owner" type="checkbox" bind:checked={smtpNotifyOwner} />
            <div>
              <strong>Email Server Owner on New Request</strong>
              <span>Sends an alert to the owner's saved email address whenever a member submits a request.</span>
            </div>
          </label>
        </div>

        {#if smtpLoadError}
          <div class="err-strip" role="alert">
            <span>{smtpLoadError}</span>
            <button type="button" class="v-btn-ghost xs-b" onclick={loadAll} disabled={loading}>{t('Retry Load')}</button>
          </div>
        {/if}
        {#if smtpError}
          <div class="err-strip" role="alert">{smtpError}</div>
        {/if}
        {#if smtpTestResult}
          <div class="test-strip" class:ok={smtpTestResult.ok} class:fail={!smtpTestResult.ok} role="status">
            {#if smtpTestResult.ok}<CheckCircle2 size={15} />{:else}<AlertTriangle size={15} />{/if}
            <span>{smtpTestResult.detail}</span>
          </div>
        {/if}

        <div class="smtp-foot">
          <div class="smtp-test-row">
            <input
              id="smtp-test-to"
              name="smtp_test_to"
              class="v-input"
              type="email"
              placeholder="Test recipient (defaults to From)"
              bind:value={smtpTestTo}
            />
            <button
              type="button"
              class="v-btn-ghost"
              onclick={sendTestSMTP}
              disabled={smtpTesting || !smtpLoaded || smtpDirty || !smtpHost.trim()}
              title={smtpDirty ? t('Save your email settings before sending a test.') : ''}
            >
              <Send size={14} /> {smtpTesting ? 'Sending…' : smtpDirty ? t('Save Before Testing') : 'Send Test Email'}
            </button>
          </div>
          <button type="submit" class="v-btn" disabled={smtpSaving || !smtpLoaded}>
            <Save size={15} /> {smtpSaving ? 'Saving…' : 'Save Email Settings'}
          </button>
        </div>
      </form>
    {/if}
  </section>
</div>

<style>
  .nv-wrap { width: 100%; display: flex; flex-direction: column; gap: 16px; }
  .xs-b { height: 28px; font-size: 0.75rem; padding: 0 10px; gap: 5px; }

  .prov-strip { display: flex; flex-direction: column; gap: 12px; }
  .prov-head h3 { margin: 2px 0 0; font-size: 0.98rem; }
  .prov-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(112px, 1fr)); gap: 8px; }
  .prov-tile {
    display: flex; flex-direction: column; align-items: flex-start; gap: 3px;
    padding: 10px 11px; border-radius: 10px; border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.62); color: #e2e8f0; cursor: pointer; text-align: left;
    transition: all 0.14s ease;
  }
  .prov-tile strong { font-size: 0.82rem; }
  .prov-tag { font-size: 0.66rem; color: #94a3b8; text-transform: uppercase; letter-spacing: 0.05em; }
  .prov-tile:hover { border-color: rgba(99, 102, 241, 0.55); background: rgba(99, 102, 241, 0.14); }
  .prov-tile.active { border-color: #818cf8; background: rgba(99, 102, 241, 0.22); box-shadow: 0 0 0 1px rgba(129, 140, 248, 0.35); }

  .editor-card { display: flex; flex-direction: column; gap: 14px; border-color: rgba(99, 102, 241, 0.35); }
  .ed-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
  .ed-head h3 { margin: 0; font-size: 1rem; }
  .sub { margin: 4px 0 0; font-size: 0.8rem; color: var(--muted); }
  .ed-grid-2 { display: grid; grid-template-columns: 1fr 240px; gap: 12px; }
  @media (max-width: 680px) { .ed-grid-2 { grid-template-columns: 1fr; } }

  .smtp-card { display: flex; flex-direction: column; gap: 14px; }
  .smtp-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .smtp-title-wrap { display: flex; align-items: flex-start; gap: 12px; min-width: 0; flex: 1 1 260px; flex-wrap: wrap; }
  .smtp-title-wrap > div { flex: 1 1 220px; min-width: 0; }
  .smtp-title-wrap h3 { margin: 0; font-size: 0.98rem; }
  .smtp-head-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .smtp-form { display: flex; flex-direction: column; gap: 14px; padding-top: 12px; border-top: 1px solid rgba(148, 163, 184, 0.12); }
  .smtp-grid-3 { display: grid; grid-template-columns: 1.5fr 1fr 1fr; gap: 12px; }
  .smtp-grid-2 { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .smtp-toggles { display: grid; grid-template-columns: repeat(auto-fit, minmax(230px, 1fr)); gap: 10px; }
  .smtp-foot { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; padding-top: 6px; }
  .smtp-test-row { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 240px; max-width: 440px; }
  .hk-kind-badge.smtp { background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border-color: rgba(129, 140, 248, 0.35); display: inline-flex; align-items: center; gap: 5px; }
  @media (max-width: 720px) { .smtp-grid-3, .smtp-grid-2 { grid-template-columns: 1fr; } }

  .test-strip {
    display: flex; align-items: center; gap: 8px; padding: 9px 12px; border-radius: 9px;
    font-size: 0.82rem; font-weight: 600;
  }
  .test-strip.ok { background: rgba(34, 197, 94, 0.12); border: 1px solid rgba(34, 197, 94, 0.35); color: #86efac; }
  .test-strip.fail { background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .smtp-warn-strip {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 9px 12px; border-radius: 9px; font-size: 0.8rem;
    background: rgba(99, 102, 241, 0.12); border: 1px solid rgba(129, 140, 248, 0.32); color: #c7d2fe;
  }

  .ev-section { display: flex; flex-direction: column; gap: 12px; }
  .all-toggle {
    display: flex; align-items: flex-start; gap: 10px; padding: 11px 13px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid var(--stroke); cursor: pointer;
  }
  .all-toggle strong { display: block; font-size: 0.85rem; }
  .all-toggle span { display: block; font-size: 0.76rem; color: var(--muted); margin-top: 2px; }
  .cat-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 10px; }
  .cat-box {
    margin: 0; padding: 10px 12px; border-radius: 10px;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.45);
    display: flex; flex-direction: column; gap: 8px;
  }
  .cat-box legend { font-size: 0.72rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.08em; color: #a5b4fc; padding: 0 6px; }
  .ev-check { display: flex; align-items: flex-start; gap: 8px; cursor: pointer; }
  .ev-check strong { display: block; font-size: 0.8rem; }
  .ev-check span { display: block; font-size: 0.72rem; color: var(--muted); }

  .err-strip { padding: 9px 12px; border-radius: 9px; background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.4); color: #fca5a5; font-size: 0.82rem; }
  .ed-foot { display: flex; justify-content: flex-end; gap: 10px; flex-wrap: wrap; }


  .hk-list { display: flex; flex-direction: column; gap: 12px; }
  .hk-card { display: flex; flex-direction: column; gap: 12px; }
  .hk-card.disabled { opacity: 0.65; }
  .hk-top { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .hk-id { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .hk-id strong { display: block; font-size: 0.94rem; }
  .hk-host { display: block; font-size: 0.76rem; color: var(--muted); }
  .hk-kind-badge {
    padding: 4px 10px; border-radius: 7px; font-size: 0.7rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
    background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(99, 102, 241, 0.35);
  }
  .hk-kind-badge.discord { background: rgba(88, 101, 242, 0.22); color: #c7d2fe; border-color: rgba(88, 101, 242, 0.45); }
  .hk-kind-badge.slack { background: rgba(234, 179, 8, 0.16); color: #fde047; border-color: rgba(234, 179, 8, 0.38); }
  .hk-kind-badge.telegram { background: rgba(56, 189, 248, 0.16); color: #7dd3fc; border-color: rgba(56, 189, 248, 0.38); }
  .hk-kind-badge.ntfy, .hk-kind-badge.gotify { background: rgba(34, 197, 94, 0.16); color: #86efac; border-color: rgba(34, 197, 94, 0.38); }
  .hk-kind-badge.pushover { background: rgba(244, 114, 182, 0.16); color: #f9a8d4; border-color: rgba(244, 114, 182, 0.38); }
  .hk-kind-badge.homeassistant { background: rgba(6, 182, 212, 0.16); color: #67e8f9; border-color: rgba(6, 182, 212, 0.38); }
  .hk-kind-badge.apprise { background: rgba(249, 115, 22, 0.16); color: #fdba74; border-color: rgba(249, 115, 22, 0.38); }
  .hk-kind-badge.email { background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border-color: rgba(129, 140, 248, 0.4); }

  .hk-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; max-width: 100%; }
  .hk-right .v-pill { max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .en-switch { display: inline-flex; align-items: center; gap: 6px; font-size: 0.78rem; color: var(--muted); cursor: pointer; }
  .hk-err { padding: 7px 11px; border-radius: 8px; background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.28); color: #fca5a5; font-size: 0.78rem; }
  .hk-foot { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; padding-top: 8px; border-top: 1px solid var(--stroke); }
  .hk-evs { display: flex; gap: 6px; flex-wrap: wrap; }
  .ev-chip { padding: 2px 8px; border-radius: 6px; font-size: 0.7rem; background: rgba(30, 41, 59, 0.85); color: #cbd5e1; border: 1px solid var(--stroke); }
  .ev-chip.all { background: rgba(245, 158, 11, 0.14); color: #fcd34d; border-color: rgba(245, 158, 11, 0.35); }
  .hk-acts { display: flex; gap: 6px; flex-wrap: wrap; }
  .muted { color: var(--muted); font-size: 0.85rem; margin: 0; }
  .err-load-card {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    border-color: rgba(239, 68, 68, 0.45) !important; background: rgba(239, 68, 68, 0.1) !important;
    color: #fca5a5; font-size: 0.85rem;
  }
  @media (max-width: 480px) {
    .ed-head { flex-wrap: wrap-reverse; }
    .ed-head > div { flex: 1 1 100%; min-width: 0; }
    .ed-head > button { margin-left: auto; }
    .xs-b { min-height: 44px; min-width: 44px; padding: 0 12px; }
    .ed-foot > * { flex: 1 1 100%; }
  }
</style>
