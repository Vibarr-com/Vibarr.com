<script>
  import { untrack } from 'svelte';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { FolderInput } from '@lucide/svelte';

  let { importTarget, onClose, onRefresh, onNotice } = $props();

  let importMode = $state('auto'); // auto | path
  let importSourcePath = $state(untrack(() => importTarget?.staging_path || ''));
  let importingOne = $state(false);
  let importError = $state('');

  async function submitImportOne(e) {
    e.preventDefault();
    if (!importTarget || importingOne) return;
    importingOne = true;
    importError = '';
    try {
      const payload = importMode === 'path' ? { source_path: importSourcePath.trim() } : {};
      const res = await fetch(`/api/v1/downloads/${importTarget.id}/import`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        importError = d.detail || d.reason || tf('Import failed (HTTP {status})', { status: res.status });
        return;
      }
      onNotice?.(d.status === 'already' ? t('Already imported.') : `${tf('Imported to {path} ({method}).', { path: d.final_path, method: d.method || 'atomic' })}${d.note ? ' ' + d.note : ''}`);
      onClose();
      await onRefresh?.();
    } catch {
      importError = t('Network error importing download.');
    } finally {
      importingOne = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape') { if (!importingOne) onClose(); } }} />

<div class="imp-modal-bg" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !importingOne) onClose(); }}>
  <div class="v-card imp-modal" role="dialog" aria-modal="true" aria-labelledby="imp-modal-title" use:trapFocus>
    <form class="form-stack" onsubmit={submitImportOne}>
      <div>
        <h3 id="imp-modal-title" class="sec-title">Import Download into Media Library</h3>
        <p class="sec-sub mono-sm" style="word-break: break-word;">{importTarget.release_title}</p>
      </div>
      <div class="imp-radios">
        <label>
          <input id="activity-import-mode-auto" name="import_mode" type="radio" value="auto" bind:group={importMode} />
          <span>Auto-detect completed output from download client / staging folder</span>
        </label>
        <label>
          <input id="activity-import-mode-path" name="import_mode" type="radio" value="path" bind:group={importMode} />
          <span>Specify file or directory path inside Staging Folder</span>
        </label>
      </div>
      {#if importMode === 'path'}
        <label class="v-field" for="activity-import-path">
          <span class="v-field-label">Absolute Path (inside Staging Dir)</span>
          <input id="activity-import-path" name="import_source_path" class="v-input mono-sm" type="text" placeholder="/data/staging/Release.Folder" bind:value={importSourcePath} required />
        </label>
      {/if}
      {#if importError}
        <div class="imp-err" role="alert">{importError}</div>
      {/if}
      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" disabled={importingOne} onclick={() => { if (!importingOne) onClose(); }}>Cancel</button>
        <button type="submit" class="v-btn" disabled={importingOne}>
          <FolderInput size={14} /> {importingOne ? 'Importing…' : 'Import Now'}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .drawer-foot { display: flex; justify-content: flex-end; gap: 10px; margin-top: 16px; }
  .sec-title { margin: 0; font-size: 1.06rem; font-weight: 700; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.85rem; }
  .imp-modal-bg {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px); padding: 16px;
  }
  .imp-modal { width: min(500px, 95vw); padding: 20px; display: flex; flex-direction: column; gap: 12px; }
  .imp-radios { display: flex; flex-direction: column; gap: 8px; font-size: 0.84rem; color: var(--text); }
  .imp-radios label { display: flex; align-items: center; gap: 8px; cursor: pointer; }
  .imp-err { padding: 8px 10px; border-radius: 8px; background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af; font-size: 0.8rem; }
  .mono-sm { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
</style>
