<script>
  import { Upload, Subtitles, Check, Trash2, X, FileText, RefreshCw } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    relPath = '',
    rootId = '',
    mediaTitle = '',
    activeUploadedUrl = '',
    usePortal = true,
    onActivated = null,
    onDeleted = null,
    onClose = null,
  } = $props();

  const LANGUAGE_OPTIONS = [
    { code: 'en', label: 'English' },
    { code: 'es', label: 'Spanish (Español)' },
    { code: 'fr', label: 'French (Français)' },
    { code: 'de', label: 'German (Deutsch)' },
    { code: 'pt', label: 'Portuguese (Português)' },
    { code: 'it', label: 'Italian (Italiano)' },
    { code: 'nl', label: 'Dutch (Nederlands)' },
    { code: 'ja', label: 'Japanese (日本語)' },
    { code: 'ko', label: 'Korean (한국어)' },
    { code: 'zh', label: 'Chinese (中文)' },
  ];

  const ALLOWED_EXTS = ['.srt', '.vtt', '.ass', '.ssa'];

  let pickedFile = $state(null);
  let lang = $state('en');
  let customLabel = $state('');
  let dragging = $state(false);
  let uploading = $state(false);
  let loadingExisting = $state(false);
  let uploadedTracks = $state([]);
  let errorMsg = $state('');
  let dialogEl = $state(null);
  let fileInputEl = $state(null);

  function maybePortal(node) {
    if (!usePortal) return {};
    return portal(node);
  }

  function guessLangFromFilename(name) {
    const lower = String(name || '').toLowerCase();
    for (const opt of LANGUAGE_OPTIONS) {
      const re = new RegExp(`(?:^|[._-])${opt.code}(?:[._-]|$)`);
      if (re.test(lower)) return opt.code;
    }
    return '';
  }

  function acceptPickedFile(file) {
    errorMsg = '';
    if (!file) return;
    const lower = String(file.name || '').toLowerCase();
    if (!ALLOWED_EXTS.some((ext) => lower.endsWith(ext))) {
      errorMsg = t('Please choose a .srt, .vtt, or .ass subtitle file.');
      return;
    }
    if (file.size > 1024 * 1024) {
      errorMsg = t('Subtitle file exceeds the 1 MiB upload limit.');
      return;
    }
    pickedFile = file;
    const detected = guessLangFromFilename(file.name);
    if (detected) lang = detected;
  }

  async function fetchUploadedTracks() {
    if (!relPath) {
      uploadedTracks = [];
      return;
    }
    loadingExisting = true;
    try {
      const qs = new URLSearchParams({ path: relPath });
      if (rootId) qs.set('root_id', rootId);
      const res = await fetch(apiUrl(`/api/v1/player/subtitles/uploaded?${qs.toString()}`));
      if (res.ok) {
        const d = await res.json();
        uploadedTracks = Array.isArray(d?.subtitles) ? d.subtitles : [];
      }
    } catch {
      // Non-fatal while modal opens.
    } finally {
      loadingExisting = false;
    }
  }

  async function handleUploadSubmit(e) {
    e?.preventDefault();
    if (!pickedFile || !relPath || uploading) return;
    uploading = true;
    errorMsg = '';
    try {
      const fd = new FormData();
      fd.set('file', pickedFile);
      fd.set('rel_path', relPath);
      if (rootId) fd.set('root_id', rootId);
      fd.set('lang', lang);
      if (customLabel.trim()) fd.set('label', customLabel.trim());

      const res = await fetch(apiUrl('/api/v1/player/subtitles/upload'), {
        method: 'POST',
        body: fd,
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not upload subtitle file.');
        return;
      }
      const created = await res.json();
      uploadedTracks = [created, ...uploadedTracks.filter((tr) => tr.id !== created.id)];
      pickedFile = null;
      customLabel = '';
      onActivated?.(created);
      onClose?.();
    } catch {
      errorMsg = t('Network error uploading subtitle.');
    } finally {
      uploading = false;
    }
  }

  async function deleteTrack(track) {
    if (!track?.id) return;
    errorMsg = '';
    try {
      const res = await fetch(apiUrl(`/api/v1/player/subtitles/uploaded/${track.id}`), {
        method: 'DELETE',
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        errorMsg = d.detail || t('Could not remove uploaded subtitle.');
        return;
      }
      uploadedTracks = uploadedTracks.filter((x) => x.id !== track.id);
      onDeleted?.(track);
    } catch {
      errorMsg = t('Could not remove uploaded subtitle.');
    }
  }

  $effect(() => {
    const p = relPath;
    if (p) void fetchUploadedTracks();
  });

  $effect(() => {
    const el = dialogEl;
    if (!el) return;
    const prev = document.activeElement;
    el.focus();
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault();
        onClose?.();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      if (prev && typeof prev.focus === 'function' && prev.isConnected) prev.focus();
    };
  });
</script>

<div
  class="sum-backdrop"
  use:maybePortal
  role="presentation"
  onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
>
  <div
    bind:this={dialogEl}
    class="sum-dialog"
    role="dialog"
    aria-modal="true"
    aria-labelledby="subtitle-upload-modal-title"
    tabindex="-1"
    use:trapFocus
  >
    <header class="sum-head">
      <div class="sum-head-l">
        <span class="sum-icon"><Subtitles size={18} /></span>
        <div>
          <p class="sum-kicker">{t('IN-PLAYER SUBTITLES')}</p>
          <h3 id="subtitle-upload-modal-title">{t('Upload Subtitle Track')}</h3>
        </div>
      </div>
      <button type="button" class="sum-close" aria-label={t('Close')} onclick={() => onClose?.()}>
        <X size={16} />
      </button>
    </header>

    {#if mediaTitle}
      <p class="sum-target">{t('Playing')}: <strong>{mediaTitle}</strong></p>
    {/if}

    {#if errorMsg}
      <div class="sum-alert" role="alert">{errorMsg}</div>
    {/if}

    <form class="sum-form" onsubmit={handleUploadSubmit}>
      <div
        class="sum-dropzone"
        class:dragging={dragging}
        class:has-file={Boolean(pickedFile)}
        role="button"
        tabindex="0"
        aria-label={t('Drop a .srt, .vtt, or .ass subtitle file here or browse')}
        ondragover={(e) => { e.preventDefault(); dragging = true; }}
        ondragleave={() => { dragging = false; }}
        ondrop={(e) => {
          e.preventDefault();
          dragging = false;
          const f = e.dataTransfer?.files?.[0];
          if (f) acceptPickedFile(f);
        }}
        onclick={() => fileInputEl?.click()}
        onkeydown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            fileInputEl?.click();
          }
        }}
      >
        <input
          bind:this={fileInputEl}
          id="subtitle-upload-file"
          name="subtitle_file"
          class="sr-only"
          type="file"
          accept=".srt,.vtt,.ass,.ssa"
          onchange={(e) => acceptPickedFile(e.currentTarget.files?.[0])}
        />
        {#if pickedFile}
          <FileText size={24} />
          <strong>{pickedFile.name}</strong>
          <span class="tnum">{Math.max(1, Math.round(pickedFile.size / 1024))} KiB · {t('Click to replace')}</span>
        {:else}
          <Upload size={24} />
          <strong>{t('Drop .srt, .vtt, or .ass subtitle file here')}</strong>
          <span>{t('Converted cleanly to WebVTT without modifying your media folder (max 512 KiB)')}</span>
        {/if}
      </div>

      <div class="sum-fields">
        <div class="sum-field">
          <label for="subtitle-upload-lang">{t('Language')}</label>
          <select id="subtitle-upload-lang" name="subtitle_lang" bind:value={lang}>
            {#each LANGUAGE_OPTIONS as opt (opt.code)}
              <option value={opt.code}>{t(opt.label)}</option>
            {/each}
          </select>
        </div>

        <div class="sum-field">
          <label for="subtitle-upload-label">{t('Label (Optional)')}</label>
          <input
            id="subtitle-upload-label"
            name="subtitle_label"
            type="text"
            maxlength="80"
            placeholder={t('e.g. English SDH or Forced')}
            bind:value={customLabel}
          />
        </div>
      </div>

      <div class="sum-actions">
        <button type="button" class="sum-btn ghost" onclick={() => onClose?.()}>
          {t('Cancel')}
        </button>
        <button type="submit" class="sum-btn primary" disabled={!pickedFile || !relPath || uploading}>
          {#if uploading}
            <RefreshCw size={14} class="sum-spin" />
            <span>{t('Uploading…')}</span>
          {:else}
            <Upload size={14} />
            <span>{t('Upload & Activate')}</span>
          {/if}
        </button>
      </div>
    </form>

    {#if loadingExisting}
      <div class="sum-existing-note">{t('Loading uploaded tracks…')}</div>
    {:else if uploadedTracks.length > 0}
      <div class="sum-existing">
        <span class="sum-existing-hd">{t('Uploaded Tracks for This Video')}</span>
        <div class="sum-track-list">
          {#each uploadedTracks as tr (tr.id)}
            {@const isSelected = Boolean(activeUploadedUrl && activeUploadedUrl.includes(`/${tr.id}.vtt`))}
            <div class="sum-track-row">
              <div class="sum-track-info">
                <strong>{tr.label || tr.lang}</strong>
                <span class="sum-lang-pill">{String(tr.lang || 'en').toUpperCase()}</span>
              </div>
              <div class="sum-track-btns">
                <button
                  type="button"
                  class="sum-btn ghost sm"
                  class:active={isSelected}
                  aria-pressed={isSelected}
                  onclick={() => { onActivated?.(tr); onClose?.(); }}
                >
                  {#if isSelected}<Check size={13} />{/if}
                  <span>{isSelected ? t('Active') : t('Activate')}</span>
                </button>
                <button
                  type="button"
                  class="sum-btn danger sm"
                  aria-label={t('Delete subtitle')}
                  onclick={() => deleteTrack(tr)}
                >
                  <Trash2 size={13} />
                </button>
              </div>
            </div>
          {/each}
        </div>
      </div>
    {/if}
  </div>
</div>

<style>
  .sr-only {
    position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px;
    overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
  }
  .sum-backdrop {
    position: fixed; inset: 0; z-index: 265;
    background: rgba(4, 7, 16, 0.8); backdrop-filter: blur(8px);
    display: flex; align-items: center; justify-content: center; padding: 16px;
  }
  .sum-dialog {
    width: min(520px, 100%); max-height: 90dvh; overflow-y: auto;
    border-radius: 17px; padding: 18px 20px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.98), rgba(9, 14, 28, 0.99));
    border: 1px solid rgba(129, 140, 248, 0.28);
    box-shadow: 0 26px 68px rgba(0, 0, 0, 0.68);
    display: flex; flex-direction: column; gap: 13px; color: #f8fafc;
  }
  .sum-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
  .sum-head-l { display: flex; align-items: center; gap: 11px; }
  .sum-icon {
    width: 36px; height: 36px; border-radius: 10px; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.24); border: 1px solid rgba(165, 180, 252, 0.36); color: #e0e7ff;
  }
  .sum-kicker { margin: 0; font-size: 0.67rem; font-weight: 800; letter-spacing: 0.08em; color: #94a3b8; }
  .sum-head-l h3 { margin: 2px 0 0; font-size: 1.08rem; color: #f8fafc; }
  .sum-close {
    width: 33px; height: 33px; border-radius: 9px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.8); color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }

  .sum-target { margin: 0; font-size: 0.8rem; color: #94a3b8; }
  .sum-target strong { color: #e2e8f0; }

  .sum-alert {
    padding: 9px 12px; border-radius: 9px; font-size: 0.8rem;
    background: rgba(127, 29, 29, 0.36); border: 1px solid rgba(248, 113, 113, 0.42); color: #fecaca;
  }

  :global(.sum-spin) { animation: sumRot 0.8s linear infinite; }
  @keyframes sumRot { to { transform: rotate(360deg); } }

  .sum-form { display: flex; flex-direction: column; gap: 12px; }
  .sum-dropzone {
    padding: 20px 16px; border-radius: 13px; text-align: center; cursor: pointer;
    border: 1.5px dashed rgba(129, 140, 248, 0.38); background: rgba(20, 29, 49, 0.65);
    display: flex; flex-direction: column; align-items: center; gap: 6px;
    color: #cbd5e1; transition: all 0.14s ease;
  }
  .sum-dropzone:hover, .sum-dropzone.dragging {
    border-color: rgba(165, 180, 252, 0.85); background: rgba(99, 102, 241, 0.18);
  }
  .sum-dropzone.has-file {
    border-style: solid; border-color: rgba(52, 211, 153, 0.6); background: rgba(16, 185, 129, 0.12);
  }
  .sum-dropzone strong { font-size: 0.88rem; color: #f8fafc; }
  .sum-dropzone span { font-size: 0.75rem; color: #94a3b8; }

  .sum-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  .sum-field { display: flex; flex-direction: column; gap: 5px; }
  .sum-field label { font-size: 0.74rem; font-weight: 700; color: #cbd5e1; }
  .sum-field select, .sum-field input {
    height: 36px; padding: 0 10px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.28); background: rgba(15, 23, 42, 0.9);
    color: #f8fafc; font-size: 0.82rem;
  }

  .sum-actions { display: flex; justify-content: flex-end; gap: 8px; }
  .sum-btn {
    height: 35px; padding: 0 13px; border-radius: 9px; font-size: 0.81rem; font-weight: 700;
    display: inline-flex; align-items: center; gap: 6px; cursor: pointer; border: 1px solid transparent;
  }
  .sum-btn.sm { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  .sum-btn:disabled { opacity: 0.45; cursor: not-allowed; }
  .sum-btn.primary { background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff; }
  .sum-btn.ghost { background: rgba(30, 41, 59, 0.75); border-color: rgba(148, 163, 184, 0.25); color: #e2e8f0; }
  .sum-btn.ghost.active { background: rgba(16, 185, 129, 0.24); border-color: rgba(52, 211, 153, 0.65); color: #a7f3d0; }
  .sum-btn.danger { background: rgba(239, 68, 68, 0.14); border-color: rgba(248, 113, 113, 0.34); color: #fca5a5; }

  .sum-existing-note { font-size: 0.78rem; color: #94a3b8; text-align: center; }
  .sum-existing {
    border-top: 1px solid rgba(148, 163, 184, 0.16); padding-top: 11px;
    display: flex; flex-direction: column; gap: 8px;
  }
  .sum-existing-hd { font-size: 0.73rem; font-weight: 800; text-transform: uppercase; letter-spacing: 0.05em; color: #94a3b8; }
  .sum-track-list { display: flex; flex-direction: column; gap: 6px; }
  .sum-track-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    padding: 7px 10px; border-radius: 9px; background: rgba(30, 41, 59, 0.55);
  }
  .sum-track-info { display: flex; align-items: center; gap: 7px; font-size: 0.82rem; }
  .sum-lang-pill {
    padding: 1px 6px; border-radius: 5px; font-size: 0.66rem; font-weight: 800;
    background: rgba(99, 102, 241, 0.25); color: #c7d2fe;
  }
  .sum-track-btns { display: flex; align-items: center; gap: 5px; }

  @media (max-width: 520px) {
    .sum-fields { grid-template-columns: 1fr; }
    .sum-btn, .sum-btn.sm, .sum-close, .sum-field select, .sum-field input { min-height: 40px; }
    .sum-btn.sm, .sum-close { min-width: 40px; justify-content: center; }
    .sum-actions { flex-wrap: wrap; }
  }
</style>
