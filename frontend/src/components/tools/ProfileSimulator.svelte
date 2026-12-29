<script>
  import { portal } from '../../lib/portal.js';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { Play, Plus, Copy, Pencil, Trash2 } from '@lucide/svelte';
  import IntentProfileBuilder from './IntentProfileBuilder.svelte';

  let {
    profiles = [],
    isOwner = false,
    simProfileId = $bindable(),
    simInput = $bindable(),
    simVerdicts = $bindable(),
    simCompareRows = $bindable(),
    onProfilesChanged,
    onNotice,
  } = $props();

  let builder = $state(null); // { mode, source }
  let deleteConfirm = $state(null); // { id, name, usage }
  let deletingProfileId = $state('');
  let simRunning = $state(false);
  let simComparing = $state(false);

  function openNewProfile(cloneFrom = null) {
    builder = { mode: 'create', source: cloneFrom };
  }

  function openEditProfile(p) {
    builder = { mode: 'edit', source: p };
  }

  async function onBuilderSaved(data, mode) {
    simProfileId = data.id;
    builder = null;
    onNotice?.(tf(mode === 'create' ? 'Created custom profile “{name}”.' : 'Updated profile “{name}”.', { name: data.name }));
    await onProfilesChanged?.();
  }

  async function deleteProfile(p, force = false) {
    if (!p?.id || deletingProfileId) return;
    if (!force && !confirm(`${t('Delete this custom intent profile permanently?')}\n\n${p.name || p.id}`)) return;
    deletingProfileId = p.id;
    try {
      const url = `/api/v1/decision/profiles/${encodeURIComponent(p.id)}${force ? '?force=1' : ''}`;
      const res = await fetch(url, { method: 'DELETE' });
      if (res.status === 409) {
        const data = await res.json().catch(() => ({}));
        deleteConfirm = { id: p.id, name: p.name, usage: data.usage || {} };
        return;
      }
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        onNotice?.(t(data.detail || 'Could not delete profile.'));
        return;
      }
      deleteConfirm = null;
      if (simProfileId === p.id) simProfileId = 'any';
      onNotice?.(tf('Deleted custom profile “{name}”.', { name: p.name }));
      await onProfilesChanged?.();
    } catch {
      onNotice?.(t('Network error deleting profile.'));
    } finally {
      deletingProfileId = '';
    }
  }

  function usageSummary(usage) {
    const parts = [
      [t('Movies'), usage.slots],
      [t('TV Series'), usage.tv_series],
      [t('Sports'), usage.sports_events],
      [t('Cleanup rules'), usage.cleanup_rules],
      [t('Override rules'), usage.override_rules],
    ].filter(([, n]) => n > 0).map(([label, n]) => `${label}: ${n}`);
    if (usage.requests_default) parts.push(t('Default for requests'));
    return parts.join(', ');
  }

  function handleModalKeydown(e) {
    if (e.key === 'Escape') {
      if (deleteConfirm && !deletingProfileId) deleteConfirm = null;
    }
  }

  function parseSimCandidates() {
    return simInput
      .split('\n')
      .map((l) => l.trim())
      .filter(Boolean)
      .map((l) => {
        const [title, sz] = l.split('|').map((s) => s.trim());
        return { title, size_gb: Number(sz) || 0 };
      });
  }

  async function runSimulator(e) {
    e.preventDefault();
    if (simRunning) return;
    simRunning = true;
    const candidates = parseSimCandidates();
    try {
      const res = await fetch('/api/v1/decision/evaluate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ profile_id: simProfileId, candidates }),
      });
      if (res.ok) {
        simVerdicts = (await res.json()).verdicts || [];
      } else {
        simVerdicts = [];
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not run profile simulator.'));
      }
    } catch {
      simVerdicts = [];
      onNotice?.(t('Network error running profile simulator.'));
    } finally {
      simRunning = false;
    }
  }

  async function runCompareAllProfiles() {
    if (simComparing || !profiles?.length) return;
    simComparing = true;
    const candidates = parseSimCandidates();
    try {
      const results = await Promise.all(
        profiles.map(async (p) => {
          const res = await fetch('/api/v1/decision/evaluate', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ profile_id: p.id, candidates }),
          });
          if (!res.ok) return { profile: p, accepted: 0, total: candidates.length, winner: null };
          const d = await res.json();
          const verdicts = d.verdicts || [];
          const accepted = verdicts.filter((v) => v.accepted);
          return { profile: p, accepted: accepted.length, total: verdicts.length, winner: accepted[0] || null };
        })
      );
      simCompareRows = results;
    } catch {
      onNotice?.(t('Network error comparing profiles.'));
    } finally {
      simComparing = false;
    }
  }
</script>

<svelte:window onkeydown={handleModalKeydown} />

<section class="v-card form-stack" style="margin-bottom: 16px;">
  <div class="card-head">
    <div>
      <h3 class="sec-title">{t('Your Profiles')}</h3>
      <p class="sec-sub">{t('Copy a built-in profile or make your own rules for movies, TV, requests and sports.')}</p>
    </div>
    {#if isOwner}
      <button type="button" class="v-btn sm-b" onclick={() => openNewProfile(null)}>
        <Plus size={14} /> {t('New Custom Profile')}
      </button>
    {/if}
  </div>

  <div class="prof-guide">
    <div class="pg-col">
      <strong class="pg-hdr pref">{t('Ranking Preferences (Never Lock You Out)')}</strong>
      <p>{t('Preferred resolution, source order, HDR/Atmos, codec, and protocol only adjust score to pick the best match — they never block a download.')}</p>
    </div>
    <div class="pg-col">
      <strong class="pg-hdr hard">{t('Hard Rules (Can Block Releases)')}</strong>
      <p>{t('Only Allowed Resolutions, Max File Size, and Hard-Reject Flags (CAM/TS/Samples) can reject a release. Use “No Profile (Best Available)” to grab the best clean release with zero lockouts.')}</p>
    </div>
  </div>

  <div class="prof-grid">
    {#each profiles as p (p.id)}
      {@const allowedList = p.allowed_resolutions || []}
      <div class="prof-card" class:selected={simProfileId === p.id}>
        <div class="prof-top">
          <div class="prof-title">
            <strong>{p.name}</strong>
            {#if p.id === 'any'}
              <span class="st-pill st-emerald">{t('Default')}</span>
            {:else}
              <span class="st-pill {p.builtin ? 'st-slate' : 'st-indigo'}">{p.builtin ? t('Built-in') : t('Custom')}</span>
            {/if}
          </div>
          <div class="prof-acts">
            <button type="button" class="icon-mini" title={t('Use in simulator')} onclick={() => (simProfileId = p.id)}>
              <Play size={12} />
            </button>
            {#if isOwner}
              <button type="button" class="icon-mini" title={t('Clone into custom profile')} onclick={() => openNewProfile(p)}>
                <Copy size={12} />
              </button>
              {#if !p.builtin}
                <button type="button" class="icon-mini" title={t('Edit custom profile')} onclick={() => openEditProfile(p)}>
                  <Pencil size={12} />
                </button>
                <button type="button" class="icon-mini del" aria-label={t('Delete custom profile')} title={t('Delete custom profile')} disabled={deletingProfileId === p.id} onclick={() => deleteProfile(p, false)}>
                  <Trash2 size={12} />
                </button>
              {/if}
            {/if}
          </div>
        </div>
        <p class="prof-desc">{p.description || t('Custom intent scoring profile')}</p>
        <div class="prof-chips tnum">
          {#if allowedList.length === 0}
            <span class="v-pill emerald">{t('Any resolution (no lockout)')}</span>
          {:else}
            <span class="v-pill amber">{t('Only:')} {allowedList.join(', ')}</span>
          {/if}
          {#if p.preferred_resolution}
            <span class="v-pill indigo">{t('Prefers')} {p.preferred_resolution}</span>
          {/if}
          <span class="v-pill">{p.max_size_gb > 0 ? `≤ ${p.max_size_gb} GB` : t('No size cap')}</span>
          {#if p.prefer_hdr}<span class="v-pill amber">HDR/DV</span>{/if}
          {#if p.prefer_atmos}<span class="v-pill cyan">Atmos</span>{/if}
          {#if p.prefer_compact_codec}<span class="v-pill emerald">HEVC/AV1</span>{/if}
          {#if p.avoid_hd_x265}<span class="v-pill indigo">{t('No HD x265')}</span>{/if}
          {#if (p.hard_reject_flags || []).includes('dv_no_fallback')}<span class="v-pill amber">{t('DV Safe')}</span>{/if}
          {#if p.preferred_protocol}<span class="v-pill gold">{t('Prefers')} {p.preferred_protocol === 'usenet' ? t('Usenet') : t('Torrent')}</span>{/if}
        </div>
      </div>
    {/each}
  </div>
</section>

<form class="v-card form-stack" onsubmit={runSimulator}>
  <div>
    <h3 class="sec-title">{t('Test Release Names')}</h3>
    <p class="sec-sub">{t('Paste release names, one per line (add | size in GB if you like), to see how a profile ranks them and why.')}</p>
  </div>
  <div class="row-fields">
    <select id="toolsview-select-extra-1" name="sim_profile" aria-label={t('Intent Profile')} class="v-input grow" bind:value={simProfileId}>
      {#each profiles as p}<option value={p.id}>{p.name} — {p.description}</option>{/each}
    </select>
    <button type="submit" class="v-btn"><Play size={15} /> {t('Simulate Ranking')}</button>
    <button type="button" class="v-btn-ghost" disabled={simComparing || !profiles?.length} onclick={runCompareAllProfiles}>
      {simComparing ? t('Comparing…') : t('Compare All Profiles')}
    </button>
  </div>
  <textarea id="toolsview-textarea-extra-2" name="sim_input" aria-label={t('Release candidates')} rows="5" class="v-textarea" bind:value={simInput}></textarea>
</form>

{#if simCompareRows.length > 0}
  <section class="v-card" style="margin-top: 14px;">
    <div class="card-head" style="margin-bottom: 10px;">
      <div>
        <p class="v-kicker">{t('SIDE-BY-SIDE PROFILE COMPARISON')}</p>
        <h3 class="sec-title" style="margin:0;">{t('How Every Profile Ranks Your Releases')}</h3>
      </div>
    </div>
    <div style="overflow-x:auto;">
      <table style="width:100%; border-collapse:collapse; font-size:0.8rem;">
        <thead>
          <tr style="text-align:left; border-bottom:1px solid rgba(148,163,184,0.2); color:#94a3b8;">
            <th style="padding:8px 10px;">{t('Profile')}</th>
            <th style="padding:8px 10px;">{t('Accepted')}</th>
            <th style="padding:8px 10px;">{t('Top Winner')}</th>
            <th style="padding:8px 10px;">{t('Score')}</th>
          </tr>
        </thead>
        <tbody>
          {#each simCompareRows as row (row.profile.id)}
            <tr style="border-bottom:1px solid rgba(148,163,184,0.1);">
              <td style="padding:8px 10px;"><strong>{row.profile.name}</strong></td>
              <td style="padding:8px 10px;" class="tnum">{row.accepted} / {row.total}</td>
              <td style="padding:8px 10px; font-family:monospace; font-size:0.74rem; color:#cbd5e1;">
                {row.winner ? row.winner.release.raw : t('All candidates rejected')}
              </td>
              <td style="padding:8px 10px;" class="tnum">
                {#if row.winner}
                  <span class="v-pill emerald">{row.winner.score}</span>
                {:else}
                  <span class="v-pill coral">{t('Rejected')}</span>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>
{/if}

{#if simVerdicts.length > 0}
  <div class="verdict-grid">
    {#each simVerdicts as v, idx}
      <div class="v-card" class:gold-edge={v.accepted && idx === 0}>
        <div class="card-head">
          <h4 class="item-title tnum">#{idx + 1} · {v.accepted ? `${t('Score')} ${v.score}` : t('Rejected')}</h4>
          <span class="v-pill" class:emerald={v.accepted} class:coral={!v.accepted}>{v.accepted ? t('accepted') : t('rejected')}</span>
        </div>
        <p class="mono-raw">{v.release.raw}</p>
        {#if v.release.streaming_service || v.release.group || (v.release.hdr && v.release.hdr.length > 0)}
          <div class="prof-chips" style="margin-bottom:8px;">
            {#if v.release.streaming_service}<span class="v-pill cyan">{v.release.streaming_service}</span>{/if}
            {#each v.release.hdr || [] as h}<span class="v-pill amber">{h}</span>{/each}
            {#if v.release.group}<span class="v-pill">-{v.release.group}</span>{/if}
          </div>
        {/if}
        <ul class="reason-list">
          {#each v.reasons as r}
            <li>
              <span>{r.detail}</span>
              <span class="tnum" class:pos={r.impact > 0} class:neg={r.impact < 0}>{r.impact > 0 ? `+${r.impact}` : r.impact}</span>
            </li>
          {/each}
        </ul>
      </div>
    {/each}
  </div>
{/if}

{#if builder}
  <IntentProfileBuilder mode={builder.mode} source={builder.source} onClose={() => (builder = null)} onSaved={onBuilderSaved} />
{/if}

{#if deleteConfirm}
  <div class="pb-modal-bg" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !deletingProfileId) deleteConfirm = null; }}>
    <div class="v-card pb-modal" role="dialog" aria-modal="true" aria-labelledby="pb-del-title">
      <h3 id="pb-del-title" class="sec-title">{tf('Profile “{name}” Is In Use', { name: deleteConfirm.name })}</h3>
      <p class="sec-sub">
        {t('Used by:')} {usageSummary(deleteConfirm.usage)}.
        {t('If you delete it, everything that uses it switches to “No Profile (Best Available)”.')}
      </p>
      <div class="pb-foot">
        <button type="button" class="v-btn-ghost" disabled={Boolean(deletingProfileId)} onclick={() => (deleteConfirm = null)}>{t('Cancel')}</button>
        <button type="button" class="v-btn" disabled={Boolean(deletingProfileId)} onclick={() => deleteProfile(deleteConfirm, true)}>{deletingProfileId ? t('Deleting…') : t('Delete Anyway')}</button>
      </div>
    </div>
  </div>
{/if}

<style>
  .prof-guide {
    display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 10px;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .pg-col { display: flex; flex-direction: column; gap: 4px; }
  .pg-col p { margin: 0; font-size: 0.78rem; color: #94a3b8; line-height: 1.45; }
  .pg-hdr { font-size: 0.76rem; text-transform: uppercase; letter-spacing: 0.04em; }
  .pg-hdr.pref { color: #818cf8; }
  .pg-hdr.hard { color: #fbbf24; }
  .st-emerald { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .prof-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(270px, 100%), 1fr)); gap: 12px; }
  .prof-card {
    padding: 13px 14px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex; flex-direction: column; gap: 8px;
  }
  .prof-card.selected { border-color: rgba(99, 102, 241, 0.65); box-shadow: 0 0 0 1px rgba(99, 102, 241, 0.25); }
  .prof-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; }
  .prof-title { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; font-size: 0.88rem; }
  .prof-acts { display: flex; align-items: center; gap: 4px; flex-shrink: 0; }
  .icon-mini {
    width: 26px; height: 26px; border-radius: 7px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-mini:hover { border-color: #818cf8; color: #fff; }
  .icon-mini.del:hover { border-color: #ef4444; color: #fca5a5; }
  .prof-desc { margin: 0; font-size: 0.76rem; color: var(--muted); line-height: 1.4; }
  .prof-chips { display: flex; flex-wrap: wrap; gap: 5px; }
  .pb-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 6px; }
  .pb-modal-bg {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px); padding: 16px;
  }
  .pb-modal { width: min(440px, 94vw); padding: 20px; display: flex; flex-direction: column; gap: 12px; }
  .sm-b { padding: 7px 12px; font-size: 0.8rem; height: auto; }
  .form-stack { display: flex; flex-direction: column; gap: 14px; }
  .sec-title { margin: 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.84rem; line-height: 1.45; }
  .row-fields { display: flex; gap: 10px; flex-wrap: wrap; align-items: center; }
  .grow { flex: 1; min-width: 220px; }
  .v-textarea { width: 100%; border-radius: 10px; border: 1px solid var(--stroke-strong); background: var(--input-bg); color: var(--text); padding: 12px; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  .verdict-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(310px, 100%), 1fr)); gap: 16px; margin-top: 18px; }
  .card-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .item-title { margin: 0; font-size: 0.98rem; font-weight: 700; }
  .mono-raw { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; color: var(--gold-text); word-break: break-all; margin: 0 0 10px; }
  .reason-list { list-style: none; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 7px; }
  .reason-list li { display: flex; justify-content: space-between; align-items: center; gap: 10px; padding: 8px 11px; border-radius: 9px; background: var(--canvas); border: 1px solid var(--stroke); font-size: 0.83rem; }
  .pos { color: var(--emerald-text); font-weight: 700; }
  .neg { color: var(--coral); font-weight: 700; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.67rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }
</style>
