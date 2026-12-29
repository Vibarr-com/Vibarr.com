<script>
  import { t, fmtNum, uiLocale } from '../lib/i18n.svelte.js';
  import { apiUrl } from '../lib/base.js';
  import { apiGet, apiPost, apiErrorMessage } from '../lib/api/client.js';
  import { onMount } from 'svelte';
  import {
    ArrowLeft, DatabaseBackup, ShieldCheck, CheckCircle2, RefreshCw,
    Lock, Download, Upload, Eye, EyeOff, AlertTriangle, RotateCcw, FileKey2, Clock, Save
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';

  let { onBack, onNotice } = $props();

  let backups = $state([]);
  let creating = $state(false);
  let requiresPasswordSession = $state(true);

  // Automatic Scheduled Backup Policy (verified_backup schedule)
  let backupSched = $state(null);
  let autoEnabled = $state(true);
  let keepLast = $state(7);
  let intervalHours = $state(24);
  let savingPolicy = $state(false);
  let policyLoaded = $state(false);
  let policyError = $state('');

  const keepLastOptions = [
    { value: 3, label: '3 backups' },
    { value: 5, label: '5 backups' },
    { value: 7, label: '7 backups (Default)' },
    { value: 14, label: '14 backups' },
    { value: 30, label: '30 backups' },
  ];

  const intervalHourOptions = [
    { value: 1, label: 'Every 1 hour' },
    { value: 6, label: 'Every 6 hours' },
    { value: 12, label: 'Every 12 hours' },
    { value: 24, label: 'Every 24 hours (Daily)' },
    { value: 48, label: 'Every 48 hours (2 days)' },
    { value: 72, label: 'Every 72 hours (3 days)' },
    { value: 168, label: 'Every 168 hours (Weekly)' },
  ];

  function inferHoursFromSchedule(sc) {
    const ih = Number(sc?.payload?.interval_hours);
    if (Number.isFinite(ih) && ih >= 1 && ih <= 720) return Math.round(ih);
    switch (sc?.preset) {
      case 'hourly': return 1;
      case 'every_6h': return 6;
      case 'weekly': return 168;
      default: return 24;
    }
  }

  function presetForHours(h) {
    if (h === 1) return 'hourly';
    if (h === 6) return 'every_6h';
    if (h === 168) return 'weekly';
    return 'daily';
  }

  const policyDirty = $derived.by(() => {
    if (!backupSched) return false;
    const savedKeep = Number(backupSched.payload?.keep_last) || 7;
    const savedHours = inferHoursFromSchedule(backupSched);
    return (
      Boolean(autoEnabled) !== Boolean(backupSched.enabled) ||
      Number(keepLast) !== savedKeep ||
      Number(intervalHours) !== savedHours
    );
  });

  function formatShortTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(uiLocale(), { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
  }

  // Encrypted Offsite Export (.vbrbak)
  let exportPass = $state('');
  let exportConfirm = $state('');
  let showExportPass = $state(false);
  let exporting = $state(false);
  let exportError = $state('');

  // Verify & Restore (.vbrbak)
  let restoreFile = $state(null);
  let restorePass = $state('');
  let showRestorePass = $state(false);
  let verifying = $state(false);
  let verifyReport = $state(null);
  let verifyKey = $state('');
  let verifyError = $state('');

  let confirmText = $state('');
  let restoring = $state(false);
  let restoreError = $state('');
  let restoreSuccess = $state(null);

  const exportPassRunes = $derived([...exportPass].length);
  const exportStrength = $derived.by(() => {
    const n = exportPassRunes;
    if (n === 0) return { label: 'Enter passphrase (min 12 chars)', cls: 'muted', pct: 0 };
    if (n < 12) return { label: `${n}/12 characters — too short`, cls: 'bad', pct: Math.min(45, (n / 12) * 45) };
    let score = 1;
    if (n >= 16) score++;
    if (/[A-Z]/.test(exportPass) && /[a-z]/.test(exportPass)) score++;
    if (/[0-9]/.test(exportPass) || /[^A-Za-z0-9]/.test(exportPass)) score++;
    if (score >= 4) return { label: 'Strong passphrase', cls: 'ok', pct: 100 };
    if (score >= 3) return { label: 'Good passphrase', cls: 'good', pct: 75 };
    return { label: 'Acceptable (longer is stronger)', cls: 'warn', pct: 55 };
  });
  const canExport = $derived(!requiresPasswordSession && exportPassRunes >= 12 && exportPass === exportConfirm && !exporting);

  function currentFileKey(f, pass) {
    if (!f) return '';
    return `${f.name}:${f.size}:${f.lastModified}:${pass}`;
  }
  const totalSnapshotKB = $derived(
    Math.round(backups.reduce((acc, b) => acc + (Number(b.size_bytes) || 0), 0) / 1024)
  );
  const restoreUnlocked = $derived(
    Boolean(verifyReport?.ok && restoreFile && verifyKey === currentFileKey(restoreFile, restorePass))
  );

  function mapBackupError(code, fallback) {
    switch (code) {
      case 'bad_passphrase_or_tampered':
        return 'Wrong passphrase, or the archive was corrupted or tampered with.';
      case 'not_vbrbak':
        return 'This file is not a Vibarr encrypted backup (.vbrbak).';
      case 'unsupported_version':
        return 'This archive uses a newer .vbrbak format version.';
      case 'untrusted_schema':
        return 'Rejected: archive contains forbidden SQLite triggers or views.';
      case 'no_owner':
        return 'Rejected: archive contains no active owner account (would lock you out).';
      case 'decompressed_too_large':
        return 'Rejected: archive exceeds maximum allowed decompression size.';
      case 'truncated':
        return 'Archive is incomplete or truncated.';
      case 'trailing_data':
        return 'Rejected: unexpected trailing data after encrypted archive.';
      case 'confirm_required':
        return 'Type RESTORE in uppercase to confirm overwriting the live database.';
      case 'restore_in_progress':
        return 'Another database restore is already in progress.';
      default:
        return fallback || 'Backup operation failed.';
    }
  }

  let loadError = $state('');

  async function loadBackups() {
    loadError = '';
    try {
      backups = await apiGet('/api/v1/system/backups');
    } catch (e) {
      loadError = apiErrorMessage(e, 'Unable to load SQLite snapshots.');
    }
  }

  async function createBackup() {
    creating = true;
    try {
      const d = await apiPost('/api/v1/system/backup');
      onNotice?.(`Verified snapshot saved: ${d.filename} (${Math.max(1, Math.round(d.size_bytes / 1024))} KB)`);
      await loadBackups();
    } catch (e) {
      onNotice?.(apiErrorMessage(e, 'Backup failed.'));
    } finally { creating = false; }
  }

  async function exportEncrypted(e) {
    e.preventDefault();
    exportError = '';
    if (!canExport) return;
    exporting = true;
    try {
      const d = await apiPost('/api/v1/system/backups/export-link', {
        passphrase: exportPass,
        passphrase_confirm: exportConfirm,
      });
      if (!d?.download_url) {
        exportError = mapBackupError(d?.code, d?.detail);
        return;
      }
      // A single-use link lets the browser's own download manager stream the archive to disk,
      // so even a multi-gigabyte backup is never held in page memory.
      const fname = d.filename || 'vibarr_backup.vbrbak';
      const a = document.createElement('a');
      a.href = apiUrl(d.download_url);
      a.download = fname;
      a.rel = 'noopener';
      document.body.appendChild(a);
      a.click();
      a.remove();
      exportPass = '';
      exportConfirm = '';
      showExportPass = false;
      onNotice?.(`Encrypted offsite archive download started: ${fname} (${Math.max(1, Math.round((d.size_bytes || 0) / 1024))} KB)`);
    } catch (ex) {
      exportError = mapBackupError(ex?.body?.code, apiErrorMessage(ex, 'Network error while generating encrypted archive.'));
    } finally {
      exporting = false;
    }
  }

  function onFilePicked(e) {
    const f = e.currentTarget.files?.[0] || null;
    restoreFile = f;
    verifyReport = null;
    verifyKey = '';
    verifyError = '';
    restoreError = '';
    confirmText = '';
  }

  function onRestorePassInput() {
    if (verifyReport && verifyKey !== currentFileKey(restoreFile, restorePass)) {
      verifyReport = null;
      verifyKey = '';
      confirmText = '';
    }
    verifyError = '';
    restoreError = '';
  }

  async function verifyArchive(e) {
    e.preventDefault();
    if (verifying || requiresPasswordSession) return;
    verifyError = '';
    restoreError = '';
    verifyReport = null;
    if (!restoreFile || !restorePass) return;
    const reqFile = restoreFile;
    const reqPass = restorePass;
    const reqKey = currentFileKey(reqFile, reqPass);
    verifying = true;
    try {
      const fd = new FormData();
      fd.append('file', reqFile);
      fd.append('passphrase', reqPass);
      const res = await fetch('/api/v1/system/backups/verify', { method: 'POST', body: fd });
      const data = await res.json().catch(() => ({}));
      // Ignore stale verification results if the selected file or passphrase changed mid-upload.
      if (reqKey !== currentFileKey(restoreFile, restorePass)) return;
      if (!res.ok) {
        verifyError = mapBackupError(data.code, data.detail);
        return;
      }
      verifyReport = data;
      verifyKey = reqKey;
    } catch {
      if (reqKey === currentFileKey(restoreFile, restorePass)) {
        verifyError = 'Network error while verifying archive.';
      }
    } finally {
      verifying = false;
    }
  }

  async function executeRestore(e) {
    e.preventDefault();
    if (restoring) return;
    restoreError = '';
    if (!restoreUnlocked || confirmText.trim() !== 'RESTORE') return;
    restoring = true;
    try {
      const fd = new FormData();
      fd.append('file', restoreFile);
      fd.append('passphrase', restorePass);
      fd.append('confirm', 'RESTORE');
      const res = await fetch('/api/v1/system/backups/restore', { method: 'POST', body: fd });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        restoreError = mapBackupError(data.code, data.detail);
        return;
      }
      restoreSuccess = data;
      restorePass = '';
      confirmText = '';
      onNotice?.(`Database restored. Pre-restore snapshot saved as ${data.pre_restore_snapshot}.`);
    } catch {
      restoreError = 'Network error during restore.';
    } finally {
      restoring = false;
    }
  }

  async function loadBackupPolicy() {
    policyError = '';
    try {
      const res = await fetch('/api/v1/system/schedules');
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        policyError = d.detail || `Could not load automatic backup schedule (HTTP ${res.status}).`;
        return;
      }
      const list = await res.json();
      const found = Array.isArray(list) ? list.find((s) => s.task === 'verified_backup') : null;
      if (found) {
        backupSched = found;
        autoEnabled = Boolean(found.enabled);
        const kl = Number(found.payload?.keep_last);
        keepLast = Number.isFinite(kl) && kl >= 1 && kl <= 100 ? Math.round(kl) : 7;
        intervalHours = inferHoursFromSchedule(found);
      }
    } catch {
      policyError = 'Network error loading automatic backup schedule.';
    } finally {
      policyLoaded = true;
    }
  }

  async function saveBackupPolicy(e) {
    e.preventDefault();
    if (!backupSched || savingPolicy) return;
    policyError = '';
    const kl = Math.max(1, Math.min(100, Math.round(Number(keepLast) || 7)));
    const ih = Math.max(1, Math.min(720, Math.round(Number(intervalHours) || 24)));
    keepLast = kl;
    intervalHours = ih;
    savingPolicy = true;
    try {
      const nextPayload = { ...(backupSched.payload || {}), keep_last: kl, interval_hours: ih };
      const res = await fetch(`/api/v1/system/schedules/${backupSched.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          enabled: Boolean(autoEnabled),
          preset: presetForHours(ih),
          payload: nextPayload,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        policyError = data.detail || `Could not save backup schedule (HTTP ${res.status}).`;
        return;
      }
      backupSched = data;
      onNotice?.(autoEnabled
        ? `Automatic backups saved: every ${ih}h, keeping latest ${kl} snapshots.`
        : 'Automatic scheduled backups paused.');
    } catch {
      policyError = 'Network error saving automatic backup settings.';
    } finally {
      savingPolicy = false;
    }
  }

  async function loadAuthSessionState() {
    try {
      const res = await fetch('/api/v1/auth/status');
      if (res.ok) {
        const st = await res.json().catch(() => ({}));
        requiresPasswordSession = Boolean(st.bypass_active || st.no_auth_active);
      }
    } catch {}
  }

  onMount(() => {
    loadAuthSessionState();
    loadBackups();
    loadBackupPolicy();
  });
</script>

<svelte:window onbeforeunload={(e) => { if (restoring) { e.preventDefault(); e.returnValue = ''; } }} />

<div class="bk-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><DatabaseBackup size={14} class="c-ic" /> {t('Maintenance')} <span class="c-sep">›</span> <strong>{t('Backup / Restore')}</strong></span>
    </div>
    <button type="button" class="v-btn sm-b" onclick={createBackup} disabled={creating}>
      <DatabaseBackup size={14} /> {creating ? 'Snapshotting…' : 'Create Verified Backup'}
    </button>
  </div>

  {#if requiresPasswordSession}
    <div class="warn-strip" role="status">
      <AlertTriangle size={15} />
      <span>{t('Sign in with your owner password session to export, verify, or restore encrypted .vbrbak archives. Local SQLite snapshots above remain available.')}</span>
    </div>
  {/if}

  <!-- 0. Automatic Scheduled Backups & Retention -->
  <section class="v-card bk-card">
    <div class="bk-head">
      <span class="sec-ic cyan"><Clock size={16} /></span>
      <div>
        <span class="sec-cap">AUTOMATIC BACKUP SCHEDULE &amp; RETENTION</span>
        <p class="sub">Control how often Vibarr creates an automatic verified snapshot and how many scheduled backups are kept before rotating the oldest ones out.</p>
      </div>
      <label class="v-switch" title={t('Enable or pause automatic scheduled backups')}>
        <input
          id="bk-auto-enabled"
          name="backup_auto_enabled"
          type="checkbox"
          aria-label={t('Enable automatic scheduled backups')}
          bind:checked={autoEnabled}
        />
        <span class="v-switch-track"></span>
      </label>
    </div>

    <form class="bk-form" onsubmit={saveBackupPolicy}>
      <div class="form-row-2">
        <div class="v-field">
          <label class="v-field-label" for="bk-interval-hours">Hours Between Backups</label>
          <NumericSelect
            id="bk-interval-hours"
            name="backup_interval_hours"
            bind:value={intervalHours}
            options={intervalHourOptions}
            min={1}
            max={720}
            unit="hours"
          />
          <span class="bk-help">Choose a preset or enter any custom interval from 1 to 720 hours.</span>
        </div>
        <div class="v-field">
          <label class="v-field-label" for="bk-keep-last">Backups to Keep</label>
          <NumericSelect
            id="bk-keep-last"
            name="backup_keep_last"
            bind:value={keepLast}
            options={keepLastOptions}
            min={1}
            max={100}
            unit="backups"
          />
          <span class="bk-help">Applies to scheduled snapshots only (7 by default). Manual and pre-restore snapshots have their own limits, listed below.</span>
        </div>
      </div>

      {#if policyError}
        <div class="err-strip" role="alert">{policyError}</div>
      {/if}

      <div class="policy-foot">
        <div class="policy-meta tnum">
          {#if backupSched}
            {#if autoEnabled}
              <span>{t('Next automatic backup:')} <strong>{formatShortTime(backupSched.next_run_at)}</strong></span>
            {:else}
              <span>{t('Automatic backups are currently paused.')}</span>
            {/if}
            {#if backupSched.last_run_at}
              <span class="meta-dot">·</span>
              <span>{t('Last run:')} {formatShortTime(backupSched.last_run_at)}</span>
            {/if}
          {:else if !policyLoaded}
            <span>{t('Loading schedule…')}</span>
          {:else}
            <span>{t('Automatic backup schedule unavailable.')}</span>
          {/if}
        </div>
        <button type="submit" class="v-btn sm-b" disabled={!backupSched || savingPolicy || !policyDirty}>
          <Save size={14} /> {savingPolicy ? 'Saving…' : policyDirty ? 'Save Backup Policy' : 'Saved'}
        </button>
      </div>
    </form>
  </section>

  <!-- 1. Encrypted Offsite Export (.vbrbak) -->
  <section class="v-card bk-card">
    <div class="bk-head">
      <span class="sec-ic indigo"><Lock size={16} /></span>
      <div>
        <span class="sec-cap">ENCRYPTED OFFSITE EXPORT (.VBRBAK)</span>
        <p class="sub">Export an authenticated, gzip-compressed database snapshot for cloud storage or USB cold backup. Encrypted with Argon2id (64 MiB · 3 passes) + STREAM AES-256-GCM.</p>
      </div>
    </div>

    <form class="bk-form" onsubmit={exportEncrypted}>
      <div class="form-row-2">
        <label class="v-field">
          <span class="v-field-label">Encryption Passphrase (min 12 chars, exact bytes)</span>
          <div class="pw-box">
            <input
              id="vbrbak-export-pass"
              name="export_passphrase"
              class="v-input"
              type={showExportPass ? 'text' : 'password'}
              autocomplete="new-password"
              spellcheck="false"
              autocapitalize="off"
              placeholder="At least 12 characters…"
              bind:value={exportPass}
              required
            />
            <button type="button" class="pw-eye" onclick={() => (showExportPass = !showExportPass)} aria-label={t('Toggle passphrase visibility')}>
              {#if showExportPass}<EyeOff size={15} />{:else}<Eye size={15} />{/if}
            </button>
          </div>
        </label>
        <label class="v-field">
          <span class="v-field-label">Confirm Passphrase</span>
          <input
            id="vbrbak-export-confirm"
            name="export_passphrase_confirm"
            class="v-input"
            type={showExportPass ? 'text' : 'password'}
            autocomplete="new-password"
            spellcheck="false"
            autocapitalize="off"
            placeholder="Re-enter passphrase…"
            bind:value={exportConfirm}
            required
          />
        </label>
      </div>

      <div class="strength-row">
        <div class="str-track">
          <div class="str-fill {exportStrength.cls}" style="width: {exportStrength.pct}%;"></div>
        </div>
        <span class="str-lbl {exportStrength.cls}">{t(exportStrength.label)}</span>
        {#if exportConfirm && exportPass !== exportConfirm}
          <span class="str-lbl bad">Passphrases do not match</span>
        {/if}
      </div>

      <div class="warn-strip">
        <AlertTriangle size={15} />
        <span>Vibarr cannot recover a lost passphrase — store it in your password manager. Leading/trailing spaces are kept verbatim.</span>
      </div>

      {#if exportError}
        <div class="err-strip" role="alert">{exportError}</div>
      {/if}

      <div class="bk-actions">
        <button type="submit" class="v-btn" disabled={!canExport}>
          <Download size={15} /> {exporting ? 'Encrypting & Downloading…' : 'Download Encrypted .vbrbak'}
        </button>
      </div>
    </form>
  </section>

  <!-- 2. Verify & Restore from .vbrbak (Danger Zone) -->
  <section class="v-card bk-card danger-card">
    <div class="bk-head">
      <span class="sec-ic crimson"><RotateCcw size={16} /></span>
      <div>
        <span class="sec-cap crimson-t">RESTORE FROM .VBRBAK (DANGER ZONE)</span>
        <p class="sub">Two-step atomic online SQLite restore. Vibarr verifies integrity, schema safety, and active owner access before creating an automatic <code>pre_restore</code> safety snapshot.</p>
      </div>
    </div>

    {#if restoreSuccess}
      <div class="restore-done">
        <CheckCircle2 size={20} class="ok-ic" />
        <div>
          <strong>Database restored successfully</strong>
          <p>Safety snapshot saved: <code class="mono-inline">{restoreSuccess.pre_restore_snapshot}</code>. Every active session, API key, and device token has been revoked for security — please sign in again.</p>
          {#if restoreSuccess.sign_in_mode_reset}
            <div class="warn-strip" role="status" style="margin-top: 10px;">
              <AlertTriangle size={14} />
              <span>{t('Sign-in was set back to password sign-in for safety, because the backup was saved with another sign-in mode. You can change it again in Settings after you sign in.')}</span>
            </div>
          {/if}
        </div>
        <button type="button" class="v-btn sm-b" onclick={() => window.location.reload()}>Sign In Again</button>
      </div>
    {:else}
      <form class="bk-form" onsubmit={verifyArchive}>
        <div class="form-row-2">
          <label class="v-field">
            <span class="v-field-label">Select .vbrbak Archive</span>
            <input
              id="vbrbak-restore-file"
              name="restore_file"
              class="v-input file-in"
              type="file"
              accept=".vbrbak,application/octet-stream"
              disabled={requiresPasswordSession || verifying || restoring}
              onchange={onFilePicked}
            />
          </label>
          <label class="v-field">
            <span class="v-field-label">Archive Passphrase</span>
            <div class="pw-box">
              <input
                id="vbrbak-restore-pass"
                name="restore_passphrase"
                class="v-input"
                type={showRestorePass ? 'text' : 'password'}
                autocomplete="off"
                spellcheck="false"
                autocapitalize="off"
                placeholder="Passphrase used at export…"
                disabled={requiresPasswordSession || verifying || restoring}
                bind:value={restorePass}
                oninput={onRestorePassInput}
              />
              <button type="button" class="pw-eye" onclick={() => (showRestorePass = !showRestorePass)} aria-label={t('Toggle passphrase visibility')}>
                {#if showRestorePass}<EyeOff size={15} />{:else}<Eye size={15} />{/if}
              </button>
            </div>
          </label>
        </div>

        {#if verifyError}
          <div class="err-strip" role="alert">{verifyError}</div>
        {/if}

        <div class="bk-actions">
          <button type="submit" class="v-btn-ghost" disabled={requiresPasswordSession || !restoreFile || !restorePass || verifying}>
            <FileKey2 size={15} /> {verifying ? 'Decrypting & Verifying…' : 'Step 1: Verify Archive (Dry Run)'}
          </button>
        </div>
      </form>

      {#if verifyReport?.ok}
        <div class="verify-box">
          <div class="vfy-head">
            <CheckCircle2 size={16} class="ok-ic" />
            <strong>Archive Verified — Ready to Restore</strong>
            <span class="v-pill emerald">v{verifyReport.manifest?.app_version || '?'}</span>
          </div>
          <div class="vfy-grid">
            <div><span class="vfy-k">Created</span><span class="vfy-v tnum">{verifyReport.manifest?.created_at || '—'}</span></div>
            <div><span class="vfy-k">DB Size</span><span class="vfy-v tnum">{Math.max(1, Math.round((verifyReport.manifest?.db_size || 0) / 1024))} KB</span></div>
            <div><span class="vfy-k">Users / Owners</span><span class="vfy-v tnum">{verifyReport.counts?.users ?? 0} / {verifyReport.counts?.owners ?? 0}</span></div>
            <div><span class="vfy-k">Titles / Tables</span><span class="vfy-v tnum">{verifyReport.counts?.titles ?? 0} / {verifyReport.tables?.length ?? 0}</span></div>
          </div>
          {#if verifyReport.warnings?.length > 0}
            <div class="warn-strip" style="margin-top: 10px;">
              <AlertTriangle size={14} />
              <span>{verifyReport.warnings.join(' ')}</span>
            </div>
          {/if}
          {#if verifyReport.sign_in_mode === 'no_auth' || verifyReport.sign_in_mode === 'local_bypass'}
            <div class="warn-strip" style="margin-top: 10px;">
              <AlertTriangle size={14} />
              <span>{t('This backup was saved without password sign-in. Unless this server already works that way, the restore keeps password sign-in on for safety. You can change it again in Settings after you sign in.')}</span>
            </div>
          {/if}

          <form class="confirm-row" onsubmit={executeRestore}>
            <label class="v-field" style="flex: 1;">
              <span class="v-field-label">Step 2: Type <code>RESTORE</code> to replace the live database</span>
              <input
                id="vbrbak-restore-confirm"
                name="restore_confirm"
                class="v-input mono-in"
                type="text"
                autocomplete="off"
                placeholder="RESTORE"
                data-no-i18n
                bind:value={confirmText}
              />
            </label>
            <button type="submit" class="v-btn-danger-solid" disabled={requiresPasswordSession || !restoreUnlocked || confirmText.trim() !== 'RESTORE' || restoring}>
              <Upload size={15} /> {restoring ? 'Restoring Database…' : 'Restore Live DB'}
            </button>
          </form>
          {#if restoreError}
            <div class="err-strip" role="alert" style="margin-top: 10px;">{restoreError}</div>
          {/if}
        </div>
      {/if}
    {/if}
  </section>

  <!-- 3. Local Integrity-Verified SQLite Snapshots -->
  <section class="v-card bk-card">
    <div class="bk-head">
      <span class="sec-ic"><ShieldCheck size={16} /></span>
      <div>
        <span class="sec-cap">INTEGRITY-VERIFIED LOCAL SNAPSHOTS {#if backups.length > 0}· {backups.length} ({totalSnapshotKB >= 1024 ? `${fmtNum((totalSnapshotKB / 1024), 1)} MB` : `${totalSnapshotKB} KB`}){/if}</span>
        <p class="sub">Every snapshot runs atomic <code>VACUUM INTO</code> + <code>PRAGMA integrity_check</code> before it is published.</p>
        <p class="sub">Older snapshots rotate out: the newest 10 manual, 10 AI, 5 pre-restore and 2 before-update snapshots are kept.</p>
      </div>
      <button type="button" class="v-btn-ghost sm-b" onclick={loadBackups} aria-label={t('Refresh snapshots')}><RefreshCw size={14} /></button>
    </div>

    {#if loadError}
      <div class="bk-err-row">
        <span>{loadError}</span>
        <button type="button" class="v-btn-ghost sm-b" onclick={loadBackups}>Retry</button>
      </div>
    {:else if backups.length === 0}
      <p class="empty-msg">No snapshots yet. Click “Create Verified Backup” above to generate your first point-in-time SQLite snapshot.</p>
    {:else}
      <div class="bk-list">
        {#each backups as b (b.filename)}
          <div class="bk-row">
            <div class="bk-l">
              <CheckCircle2 size={16} class="ok-ic" />
              <div style="min-width:0;">
                <strong class="mono bk-fname">{b.filename}</strong>
                <span class="bk-sub tnum">{b.modified}</span>
              </div>
            </div>
            <div class="bk-badges">
              {#if b.filename.includes('_pre_restore_')}
                <span class="v-pill amber">Pre-restore</span>
              {:else if b.filename.startsWith('vibarr_auto_')}
                <span class="v-pill cyan">Scheduled</span>
              {:else if b.filename.startsWith('vibarr_preupgrade_')}
                <span class="v-pill violet">Before update</span>
              {:else if b.filename.startsWith('vibarr_mcp_')}
                <span class="v-pill indigo">AI / MCP</span>
              {:else}
                <span class="v-pill">Manual</span>
              {/if}
              <span class="v-pill emerald tnum">{Math.max(1, Math.round(b.size_bytes / 1024))} {t('KB · Verified')}</span>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>

<style>
  .bk-wrap { width: 100%; display: flex; flex-direction: column; gap: 18px; }
  .bk-fname { overflow-wrap: anywhere; word-break: break-word; }

  .bk-card { margin: 0; }
  .danger-card { border-color: rgba(239, 68, 68, 0.28); background: linear-gradient(180deg, rgba(127, 29, 29, 0.08), rgba(15, 23, 42, 0.78)); }

  .bk-head { display: flex; align-items: center; gap: 12px; padding-bottom: 14px; margin-bottom: 16px; border-bottom: 1px solid var(--stroke); }
  .bk-head > div { flex: 1; }
  .sec-ic { width: 34px; height: 34px; border-radius: 9px; display: grid; place-items: center; background: rgba(34, 197, 94, 0.14); color: #22c55e; border: 1px solid rgba(34, 197, 94, 0.3); flex-shrink: 0; }
  .sec-ic.indigo { background: rgba(99, 102, 241, 0.16); color: #a5b4fc; border-color: rgba(99, 102, 241, 0.35); }
  .sec-ic.cyan { background: rgba(56, 189, 248, 0.14); color: #38bdf8; border-color: rgba(56, 189, 248, 0.32); }
  .sec-ic.crimson { background: rgba(239, 68, 68, 0.16); color: #f87171; border-color: rgba(239, 68, 68, 0.35); }
  .bk-help { font-size: 0.75rem; color: var(--muted); margin-top: 3px; line-height: 1.4; }
  .policy-foot {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding-top: 10px; border-top: 1px solid rgba(148, 163, 184, 0.12);
  }
  .policy-meta { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; font-size: 0.78rem; color: var(--muted); }
  .policy-meta strong { color: var(--text); }
  .meta-dot { opacity: 0.45; }
  .sec-cap { font-size: 0.75rem; font-weight: 700; letter-spacing: 0.12em; color: #cbd5e1; }
  .sec-cap.crimson-t { color: #fca5a5; }
  .sub { margin: 4px 0 0; font-size: 0.82rem; color: var(--muted); line-height: 1.45; }
  .empty-msg { color: var(--muted); font-size: 0.86rem; margin: 8px 0 0; }

  .bk-form { display: flex; flex-direction: column; gap: 12px; }
  .form-row-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  @media (max-width: 720px) { .form-row-2 { grid-template-columns: 1fr; } }
  @media (max-width: 480px) {
    .bk-card { padding: 16px; }
    .bk-head .sec-ic { display: none; }
  }

  .pw-box { position: relative; display: flex; align-items: center; }
  .pw-box .v-input { padding-right: 38px; width: 100%; }
  .pw-eye {
    position: absolute; right: 8px; background: transparent; border: none; color: var(--muted);
    cursor: pointer; padding: 4px; display: grid; place-items: center;
  }
  .pw-eye:hover { color: var(--text); }
  .file-in { padding-top: 7px; }
  .mono-in { font-family: ui-monospace, SFMono-Regular, monospace; letter-spacing: 0.08em; }

  .strength-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .str-track { width: 160px; height: 6px; border-radius: 99px; background: rgba(148, 163, 184, 0.15); overflow: hidden; }
  .str-fill { height: 100%; transition: width 0.2s ease; border-radius: 99px; }
  .str-fill.bad { background: #ef4444; }
  .str-fill.warn { background: #f59e0b; }
  .str-fill.good { background: #38bdf8; }
  .str-fill.ok { background: #22c55e; }
  .str-lbl { font-size: 0.76rem; font-weight: 600; }
  .str-lbl.muted { color: var(--muted); }
  .str-lbl.bad { color: #f87171; }
  .str-lbl.warn { color: #fbbf24; }
  .str-lbl.good { color: #38bdf8; }
  .str-lbl.ok { color: #4ade80; }

  .warn-strip {
    display: flex; align-items: center; gap: 9px; padding: 10px 12px; border-radius: 9px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.28);
    color: #fcd34d; font-size: 0.8rem;
  }
  .warn-strip :global(svg) { flex-shrink: 0; }
  .err-strip {
    padding: 10px 12px; border-radius: 9px; background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; font-size: 0.82rem; font-weight: 500;
  }
  .bk-actions { display: flex; align-items: center; gap: 10px; }

  .verify-box {
    margin-top: 14px; padding: 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(34, 197, 94, 0.3);
  }
  .vfy-head { display: flex; align-items: center; gap: 9px; margin-bottom: 12px; }
  .vfy-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 10px; }
  @media (max-width: 720px) { .vfy-grid { grid-template-columns: repeat(2, 1fr); } }
  .vfy-k { display: block; font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--muted); }
  .vfy-v { font-size: 0.84rem; font-weight: 600; color: var(--text); }

  .confirm-row { display: flex; align-items: flex-end; gap: 12px; margin-top: 14px; flex-wrap: wrap; }
  .v-btn-danger-solid {
    display: inline-flex; align-items: center; gap: 7px; height: 38px; padding: 0 16px;
    border-radius: 9px; border: 1px solid rgba(239, 68, 68, 0.6);
    background: linear-gradient(135deg, #dc2626, #b91c1c); color: #fff;
    font-size: 0.84rem; font-weight: 700; cursor: pointer;
  }
  .v-btn-danger-solid:disabled { opacity: 0.45; cursor: not-allowed; }

  .restore-done {
    display: flex; align-items: center; gap: 12px; padding: 14px; border-radius: 10px;
    background: rgba(34, 197, 94, 0.12); border: 1px solid rgba(34, 197, 94, 0.35);
  }
  .restore-done > div { flex: 1; }
  .restore-done p { margin: 4px 0 0; font-size: 0.82rem; color: var(--text-secondary); }
  .mono-inline { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; color: #a5b4fc; }

  .bk-list { display: flex; flex-direction: column; gap: 9px; }
  .bk-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px; background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke);
  }
  .bk-l { display: flex; align-items: center; gap: 11px; min-width: 0; }
  .bk-badges { display: flex; align-items: center; gap: 8px; }
  :global(.ok-ic) { color: #22c55e; flex-shrink: 0; }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.84rem; display: block; }
  .bk-sub { font-size: 0.76rem; color: var(--muted); }
  .bk-err-row {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 10px 14px; border-radius: 9px;
    background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.38);
    color: #fca5a5; font-size: 0.83rem;
  }
</style>
