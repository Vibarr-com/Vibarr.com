<script>
  import { FolderOpen, FolderPlus, CheckCircle2, AlertTriangle, XCircle } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import PathBrowserModal from './PathBrowserModal.svelte';

  let {
    label = 'Folder Path',
    hint = '',
    value = $bindable(''),
    pairWith = '',
    placeholder = '/data/media',
    inputId = 'folderpicker-input-1',
    inputName = 'folderpicker_input_1'
  } = $props();

  let status = $state(null);
  let checking = $state(false);
  let browserOpen = $state(false);
  let valSeq = 0;

  async function validate(createIfMissing = false) {
    if (!value?.trim()) { status = null; return; }
    const mySeq = ++valSeq;
    checking = true;
    try {
      const res = await fetch('/api/v1/system/path/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: value, pair_with: pairWith, create_if_missing: createIfMissing }),
      });
      if (mySeq !== valSeq) return;
      if (res.ok) {
        const nextStatus = await res.json();
        if (mySeq !== valSeq) return;
        status = nextStatus;
        if (createIfMissing && nextStatus.path) value = nextStatus.path;
      } else {
        const d = await res.json().catch(() => ({}));
        if (mySeq !== valSeq) return;
        status = { status: 'error', message: d.detail || `Path check failed (HTTP ${res.status}).` };
      }
    } catch (err) {
      if (mySeq === valSeq) {
        status = { status: 'error', message: err?.message || 'Unable to reach path validator.' };
      }
    } finally {
      if (mySeq === valSeq) checking = false;
    }
  }

  $effect(() => {
    const p = value;
    const pair = pairWith;
    if (!p?.trim()) {
      ++valSeq;
      checking = false;
      status = null;
      return;
    }
    const t = setTimeout(() => { validate(false); }, 350);
    return () => clearTimeout(t);
  });
</script>

<div class="fp-wrap">
  <div class="fp-head">
    <label class="v-field-label" for={inputId}>{label}</label>
    {#if checking || status}
      <span class="fp-badge" class:ok={!checking && status?.status === 'ok'} class:warn={checking || status?.status === 'warn'} class:err={!checking && status?.status === 'error'}>
        {#if checking}<AlertTriangle size={13} />{:else if status.status === 'ok'}<CheckCircle2 size={13} />{:else if status.status === 'warn'}<AlertTriangle size={13} />{:else}<XCircle size={13} />{/if}
        <span>{t(checking ? 'Checking…' : status.status === 'ok' ? 'Verified' : status.status === 'warn' ? 'Attention' : 'Invalid')}</span>
      </span>
    {/if}
  </div>

  <div class="fp-input-row">
    <input id={inputId} name={inputName} class="v-input mono" type="text" bind:value {placeholder} />
    <button type="button" class="v-btn-ghost fp-btn" aria-label="{t('Browse server folders for')} {label}" onclick={() => (browserOpen = true)}>
      <FolderOpen size={15} /> {t('Browse…')}
    </button>
    {#if status && !status.exists && status.status === 'warn'}
      <button type="button" class="v-btn fp-btn" disabled={checking} onclick={() => validate(true)}>
        <FolderPlus size={15} /> {t('Create folder')}
      </button>
    {/if}
  </div>

  {#if status}
    <div class="fp-msg" role="status" aria-live="polite" class:ok={status.status === 'ok'} class:warn={status.status === 'warn'} class:err={status.status === 'error'}>
      {t(status.message)}
    </div>
  {:else if hint}
    <span class="v-field-hint">{hint}</span>
  {/if}

  {#if browserOpen}
    <PathBrowserModal
      idPrefix="{inputId}-browse"
      title={label}
      initialPath={value}
      onSelect={(p) => { value = p; }}
      onClose={() => (browserOpen = false)}
    />
  {/if}
</div>

<style>
  .fp-wrap { display: flex; flex-direction: column; gap: 6px; }
  .fp-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .fp-input-row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .fp-input-row input { flex: 1 1 180px; min-width: 0; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.83rem; }
  .fp-btn { height: 41px; padding: 0 13px; flex-shrink: 0; }
  .fp-badge { display: inline-flex; align-items: center; gap: 5px; font-size: 0.72rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em; }
  .fp-badge.ok { color: var(--emerald-text); }
  .fp-badge.warn { color: var(--gold-text); }
  .fp-badge.err { color: var(--coral); }
  .fp-msg { font-size: 0.77rem; line-height: 1.4; }
  .fp-msg.ok { color: var(--emerald-text); }
  .fp-msg.warn { color: var(--gold-text); }
  .fp-msg.err { color: var(--coral); }

</style>
