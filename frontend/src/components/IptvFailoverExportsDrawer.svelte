<script module>
  import { t, tf } from '../lib/i18n.svelte.js';

  export function deleteChannelPrompt(name) {
    return {
      title: t('Delete failover channel'),
      message: tf('Delete failover channel "{name}"?', { name }),
      confirmLabel: t('Delete'),
      tone: /** @type {const} */ ('danger'),
    };
  }

  export function revokeLinkPrompt(name) {
    return {
      title: t('Revoke Export Link'),
      message: tf('Revoke export link "{name}"? External TV apps using it will stop working immediately.', { name }),
      confirmLabel: t('Revoke'),
      tone: /** @type {const} */ ('danger'),
    };
  }
</script>

<script>
  import { onMount } from 'svelte';
  import { Layers, Plus, Trash2, KeyRound, Copy, Check, RefreshCw, ShieldCheck } from '@lucide/svelte';
  import { apiGet, apiPost, apiDelete, apiErrorMessage } from '../lib/api/client.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { copyText as copyToClipboard } from './settings/clipboard.js';

  let { onNotice = () => {} } = $props();

  let logical = $state([]);
  let suggestions = $state([]);
  let tokens = $state([]);
  let loading = $state(false);
  let err = $state('');

  let tokenName = $state('');
  let creatingToken = $state(false);
  let newlyCreated = $state(null);
  let copiedKey = $state('');
  let creatingKeys = $state({});
  let deletingLogicalId = $state(0);
  let revokingTokenId = $state(0);
  let loadSeq = 0;

  async function loadAll() {
    const seq = ++loadSeq;
    loading = true;
    err = '';
    try {
      let failures = 0;
      const [lr, sr, tr] = await Promise.all([
        apiGet('/api/v1/iptv/logical').catch(() => { failures += 1; return null; }),
        apiGet('/api/v1/iptv/logical/suggestions').catch(() => { failures += 1; return null; }),
        apiGet('/api/v1/iptv/export/tokens').catch(() => { failures += 1; return null; }),
      ]);
      if (seq !== loadSeq) return;
      if (lr) logical = lr;
      if (sr) suggestions = sr;
      if (tr) tokens = tr;
      if (failures > 0) {
        err = t('Failed to load failover channels and export links.');
      }
    } catch {
      if (seq === loadSeq) err = t('Failed to load failover channels and export links.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function createFromSuggestion(sug) {
    if (creatingKeys[sug.key]) return;
    creatingKeys = { ...creatingKeys, [sug.key]: true };
    err = '';
    try {
      await apiPost('/api/v1/iptv/logical', {
        name: sug.name,
        group_title: sug.group_title || '',
        tvg_id: sug.tvg_id || '',
        source_ids: (sug.sources || []).map((s) => s.channel_id),
      });
      onNotice(t('Failover channel created.'));
      await loadAll();
    } catch (e) {
      err = apiErrorMessage(e, t('Could not create failover channel.'));
    } finally {
      const next = { ...creatingKeys };
      delete next[sug.key];
      creatingKeys = next;
    }
  }

  async function deleteLogical(id, name = '') {
    if (deletingLogicalId === id) return;
    if (!(await confirmAction(deleteChannelPrompt(name || id)))) return;
    deletingLogicalId = id;
    err = '';
    try {
      await apiDelete(`/api/v1/iptv/logical/${id}`);
      onNotice(t('Failover channel removed.'));
      await loadAll();
    } catch {
      err = t('Could not delete failover channel.');
    } finally {
      if (deletingLogicalId === id) deletingLogicalId = 0;
    }
  }

  async function createToken(e) {
    e.preventDefault();
    creatingToken = true;
    err = '';
    try {
      const d = await apiPost('/api/v1/iptv/export/tokens', {
        name: tokenName.trim() || t('External Player'),
      });
      newlyCreated = d;
      tokenName = '';
      onNotice(t('Export link created. Copy the URLs now — the token is shown only once.'));
      await loadAll();
    } catch (ex) {
      err = t(apiErrorMessage(ex, 'Could not create export link.'));
    } finally {
      creatingToken = false;
    }
  }

  async function revokeToken(id, name = '') {
    if (revokingTokenId === id) return;
    if (!(await confirmAction(revokeLinkPrompt(name || id)))) return;
    revokingTokenId = id;
    err = '';
    try {
      await apiDelete(`/api/v1/iptv/export/tokens/${id}`);
      if (newlyCreated?.token?.id === id) newlyCreated = null;
      onNotice(t('Export link revoked.'));
      await loadAll();
    } catch {
      err = t('Could not revoke export link.');
    } finally {
      if (revokingTokenId === id) revokingTokenId = 0;
    }
  }

  async function copyText(key, text) {
    const ok = await copyToClipboard(text);
    if (ok) {
      copiedKey = key;
      setTimeout(() => {
        if (copiedKey === key) copiedKey = '';
      }, 2000);
    } else {
      err = t('Clipboard copy failed.');
    }
  }

  onMount(loadAll);
</script>

<div class="fe-wrap">
  <div class="fe-head">
    <h4><Layers size={15} class="c-ic" /> {t('Channel Failover & Cleaned Player Exports')}</h4>
    <button type="button" class="v-btn sm ghost" onclick={loadAll} disabled={loading}>
      <RefreshCw size={13} /> {t('Refresh')}
    </button>
  </div>
  {#if err}<p class="fe-err" role="alert">{err}</p>{/if}

  <div class="fe-grid">
    <div class="fe-col">
      <h5>{t('Multi-Source Failover Channels')}</h5>
      <p class="muted sm">{t('Combine duplicate streams into one logical channel. If the primary fails, the export link switches to the next backup. Failover channels are for outside TV apps and do not appear in the Live TV list here.')}</p>

      {#if suggestions.length > 0}
        <div class="fe-subhead">{t('Auto-Detected Duplicate Sources')}</div>
        <div class="fe-list">
          {#each suggestions as sug (sug.key)}
            <div class="fe-row">
              <div class="fe-meta">
                <strong>{sug.name}</strong>
                <span class="muted sm">{sug.tvg_id} · {sug.sources?.length || 0} {t('sources')}</span>
              </div>
              <button
                type="button"
                class="v-btn sm"
                disabled={!!creatingKeys[sug.key]}
                onclick={() => createFromSuggestion(sug)}
              >
                <Plus size={13} /> {t('Create Failover')}
              </button>
            </div>
          {/each}
        </div>
      {/if}

      <div class="fe-subhead">{t('Active Failover Channels')} ({logical.length})</div>
      <div class="fe-list">
        {#each logical as lc (lc.id)}
          <div class="fe-row">
            <div class="fe-meta">
              <strong>{lc.channel_number > 0 ? `#${lc.channel_number} ` : ''}{lc.name}</strong>
              <span class="muted sm">
                {(lc.sources || []).map((s, idx) => `${idx + 1}. ${s.playlist_name || s.channel_name}${s.cooldown_until ? ` (${t('cooldown')})` : ''}`).join(' → ')}
              </span>
            </div>
            <button type="button" class="v-btn sm ghost" aria-label={t('Delete failover channel')} disabled={deletingLogicalId === lc.id} onclick={() => deleteLogical(lc.id, lc.name)}>
              <Trash2 size={13} />
            </button>
          </div>
        {:else}
          <p class="muted sm">{t('No failover channels yet. Add two or more playlists sharing guide IDs to auto-detect backups.')}</p>
        {/each}
      </div>
    </div>

    <div class="fe-col">
      <h5><KeyRound size={14} class="c-ic" /> {t('Cleaned M3U & XMLTV Exports')}</h5>
      <p class="muted sm">
        <span class="inline-ic"><ShieldCheck size={13} /></span>
        {t('Export a clean lineup for external TV apps. Links proxy through Vibarr and never expose upstream provider URLs or credentials.')}
      </p>

      <form class="fe-form" onsubmit={createToken}>
        <label class="v-field-label" for="iptv-export-token-name">{t('Device or App Name')}</label>
        <div class="fe-form-row">
          <input
            id="iptv-export-token-name"
            name="iptv-export-token-name"
            type="text"
            class="v-input"
            placeholder={t('e.g. Living Room Apple TV')}
            bind:value={tokenName}
          />
          <button type="submit" class="v-btn sm" disabled={creatingToken}>
            <Plus size={13} /> {creatingToken ? t('Creating…') : t('Create Export Link')}
          </button>
        </div>
      </form>

      {#if newlyCreated}
        <div class="fe-created">
          <div class="fe-created-title">{t('Save these links now — this token will not be shown again:')}</div>
          <div class="fe-link-row">
            <span class="fe-link-lbl">{t('M3U Playlist')}</span>
            <code class="fe-code">{newlyCreated.playlist_url}</code>
            <button type="button" class="v-btn sm ghost" aria-label={t('Copy')} title={t('Copy')} onclick={() => copyText('m3u', newlyCreated.playlist_url)}>
              {#if copiedKey === 'm3u'}<Check size={13} />{:else}<Copy size={13} />{/if}
            </button>
          </div>
          <div class="fe-link-row">
            <span class="fe-link-lbl">{t('XMLTV Guide')}</span>
            <code class="fe-code">{newlyCreated.guide_url}</code>
            <button type="button" class="v-btn sm ghost" aria-label={t('Copy')} title={t('Copy')} onclick={() => copyText('xml', newlyCreated.guide_url)}>
              {#if copiedKey === 'xml'}<Check size={13} />{:else}<Copy size={13} />{/if}
            </button>
          </div>
        </div>
      {/if}

      <div class="fe-subhead">{t('Active Export Links')} ({tokens.length})</div>
      <div class="fe-list">
        {#each tokens as tok (tok.id)}
          <div class="fe-row">
            <div class="fe-meta">
              <strong>{tok.name}</strong>
              <span class="muted sm">{tok.token_prefix}…</span>
            </div>
            <button type="button" class="v-btn sm ghost" disabled={revokingTokenId === tok.id} onclick={() => revokeToken(tok.id, tok.name)}>
              <Trash2 size={13} /> {revokingTokenId === tok.id ? t('Revoking…') : t('Revoke')}
            </button>
          </div>
        {:else}
          <p class="muted sm">{t('No export links created yet.')}</p>
        {/each}
      </div>
    </div>
  </div>
</div>

<style>
  .fe-wrap { margin-top: 16px; padding-top: 14px; border-top: 1px solid var(--border, rgba(255,255,255,.1)); }
  .fe-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 10px; }
  .fe-head h4 { margin: 0; display: flex; align-items: center; gap: 6px; font-size: .95rem; }
  .fe-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(290px, 100%), 1fr)); gap: 16px; }
  .fe-col { display: flex; flex-direction: column; gap: 8px; }
  .fe-col h5 { margin: 0; font-size: .88rem; display: flex; align-items: center; gap: 6px; }
  .fe-subhead { font-size: .78rem; text-transform: uppercase; letter-spacing: .04em; opacity: .75; margin-top: 6px; }
  .fe-list { display: flex; flex-direction: column; gap: 6px; }
  .fe-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 10px; border-radius: 8px; background: rgba(255,255,255,.03); border: 1px solid rgba(255,255,255,.07); }
  .fe-meta { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .fe-meta strong { font-size: .86rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .fe-form { display: flex; flex-direction: column; gap: 6px; }
  .fe-form-row { display: flex; gap: 8px; align-items: center; }
  .fe-form-row .v-input { flex: 1; }
  .fe-created { padding: 10px; border-radius: 8px; background: rgba(34,197,94,.08); border: 1px solid rgba(34,197,94,.3); display: flex; flex-direction: column; gap: 6px; }
  .fe-created-title { font-size: .8rem; font-weight: 600; }
  .fe-link-row { display: flex; align-items: center; gap: 6px; }
  .fe-link-lbl { font-size: .75rem; min-width: 78px; opacity: .8; }
  .fe-code { flex: 1; font-size: .74rem; padding: 4px 6px; border-radius: 4px; background: rgba(0,0,0,.3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .fe-err { color: #f87171; font-size: .84rem; margin: 0 0 8px; }
  .inline-ic { vertical-align: -2px; margin-right: 4px; }
</style>
