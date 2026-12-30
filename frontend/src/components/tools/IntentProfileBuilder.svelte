<script>
  import { untrack } from 'svelte';
  import { portal } from '../../lib/portal.js';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { Sparkles, X } from '@lucide/svelte';
  import NumericSelect from '../NumericSelect.svelte';

  // mode: 'create' (source = profile to clone, or null) | 'edit' (source = profile to edit)
  let { mode = 'create', source = null, onClose, onSaved } = $props();

  const ALL_RES = ['2160p', '1080p', '720p', '480p'];
  const ALL_SOURCES = ['remux', 'bluray', 'web-dl', 'webrip', 'hdtv'];
  const ALL_FLAGS = [
    { id: 'cam', label: 'CAM' },
    { id: 'ts', label: 'Telesync (TS)' },
    { id: 'screener', label: 'Screener / Workprint' },
    { id: 'br_disk', label: 'Full Disc / ISO (BR-DISK)' },
    { id: '3d', label: '3D' },
    { id: 'hardcoded_subs', label: 'Hardcoded Subs' },
    { id: 'ai_upscale', label: 'AI Upscale' },
    { id: 'dv_no_fallback', label: 'DV w/o HDR Fallback (No Purple Screen)' },
    { id: 'sample', label: 'Sample (Locked)' },
  ];

  const STARTER_TEMPLATES = [
    {
      label: '1080p Quality (No HD x265)',
      name: '1080p Quality (TRaSH Balanced)',
      desc: 'Crisp 1080p Blu-ray & WEB-DL preferring x264 over starved 1080p HEVC re-encodes, under 18 GB.',
      prefRes: '1080p', allowedRes: ['1080p'], sources: ['bluray', 'web-dl'],
      hdr: false, atmos: true, compact: false, avoidHDX265: true, maxGB: 18,
      flags: ['cam', 'ts', 'screener', 'br_disk', '3d', 'hardcoded_subs', 'ai_upscale', 'sample'],
    },
    {
      label: '4K Non-DV Safe (Samsung)',
      name: '4K HDR Safe (No DV Profile 5)',
      desc: '4K HDR10 / HDR10+ / DV-with-HDR10-fallback only — blocks pure Profile 5 DV to prevent purple screens.',
      prefRes: '2160p', allowedRes: ['2160p'], sources: ['remux', 'bluray', 'web-dl'],
      hdr: true, atmos: true, compact: false, avoidHDX265: false, maxGB: 65,
      flags: ['cam', 'ts', 'screener', 'br_disk', '3d', 'hardcoded_subs', 'ai_upscale', 'dv_no_fallback', 'sample'],
    },
    {
      label: 'Space-Saver 1080p HEVC',
      name: 'Space-Saver 1080p HEVC',
      desc: 'Compact 1080p/720p HEVC & AV1 encodes under 6 GB for storage-conscious libraries.',
      prefRes: '1080p', allowedRes: ['1080p', '720p'], sources: ['web-dl', 'bluray', 'webrip'],
      hdr: false, atmos: false, compact: true, avoidHDX265: false, maxGB: 6,
      flags: ['cam', 'ts', 'screener', 'br_disk', '3d', 'hardcoded_subs', 'ai_upscale', 'sample'],
    },
  ];

  let builderMode = $state('create');
  let pbId = $state('');
  let pbSlugTouched = $state(false);
  let pbShowSlug = $state(false);
  let pbName = $state('');

  const pbMaxSizeOptions = [
    { value: 0, label: 'Unlimited (No cap)' },
    { value: 2, label: '2 GB (Ultra Compact)' },
    { value: 5, label: '5 GB (Compact 1080p)' },
    { value: 10, label: '10 GB (Balanced 1080p)' },
    { value: 20, label: '20 GB (High Bitrate)' },
    { value: 40, label: '40 GB (4K WEB-DL)' },
    { value: 80, label: '80 GB (4K Remux)' },
  ];
  let pbDesc = $state('');
  let pbRestrictRes = $state(false);
  let pbPrefRes = $state('');
  let pbAllowedRes = $state(['1080p', '720p']);
  let pbSources = $state(['web-dl', 'bluray']);
  let pbProtocol = $state('');
  let pbHDR = $state(false);
  let pbAtmos = $state(false);
  let pbCompact = $state(false);
  let pbAvoidHDX265 = $state(false);
  let pbMaxGB = $state(0);
  let pbFlags = $state(['cam', 'ts', 'screener', 'br_disk', '3d', 'hardcoded_subs', 'ai_upscale', 'sample']);
  let pbSaving = $state(false);
  let pbError = $state('');
  let pbFieldErr = $state('');

  function slugify(str) {
    return (str || '')
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/-{2,}/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 40);
  }

  function openNewProfile(cloneFrom = null) {
    builderMode = 'create';
    pbSlugTouched = false;
    pbError = '';
    pbFieldErr = '';
    if (cloneFrom) {
      pbName = `${cloneFrom.name} (Custom)`;
      pbId = slugify(`${cloneFrom.id}-custom`);
      pbDesc = cloneFrom.description || '';
      const clonedAllowed = Array.isArray(cloneFrom.allowed_resolutions) ? [...cloneFrom.allowed_resolutions] : [];
      pbRestrictRes = clonedAllowed.length > 0;
      pbAllowedRes = clonedAllowed.length > 0 ? clonedAllowed : ['1080p', '720p'];
      pbPrefRes = cloneFrom.preferred_resolution || '';
      pbSources = [...(cloneFrom.preferred_sources || ['web-dl'])];
      pbProtocol = cloneFrom.preferred_protocol || '';
      pbHDR = !!cloneFrom.prefer_hdr;
      pbAtmos = !!cloneFrom.prefer_atmos;
      pbCompact = !!cloneFrom.prefer_compact_codec;
      pbAvoidHDX265 = !pbCompact && !!cloneFrom.avoid_hd_x265;
      pbMaxGB = cloneFrom.max_size_gb ?? 0;
      const flags = new Set(cloneFrom.hard_reject_flags || []);
      flags.add('sample');
      pbFlags = [...flags];
    } else {
      pbName = '';
      pbId = '';
      pbDesc = '';
      pbRestrictRes = false;
      pbPrefRes = '';
      pbAllowedRes = ['1080p', '720p'];
      pbSources = ['web-dl', 'bluray'];
      pbProtocol = '';
      pbHDR = false;
      pbAtmos = false;
      pbCompact = false;
      pbAvoidHDX265 = false;
      pbMaxGB = 0;
      pbFlags = ['cam', 'ts', 'screener', 'br_disk', '3d', 'hardcoded_subs', 'ai_upscale', 'sample'];
    }
  }

  function applyStarterTemplate(tpl) {
    pbName = tpl.name;
    pbId = slugify(tpl.name);
    pbSlugTouched = false;
    pbDesc = tpl.desc;
    pbRestrictRes = (tpl.allowedRes || []).length > 0;
    pbPrefRes = tpl.prefRes;
    pbAllowedRes = (tpl.allowedRes || []).length > 0 ? [...tpl.allowedRes] : ['1080p', '720p'];
    pbSources = [...tpl.sources];
    pbHDR = tpl.hdr;
    pbAtmos = tpl.atmos;
    pbCompact = tpl.compact;
    pbAvoidHDX265 = tpl.avoidHDX265;
    pbMaxGB = tpl.maxGB;
    pbFlags = [...tpl.flags];
  }

  function openEditProfile(p) {
    builderMode = 'edit';
    pbSlugTouched = true;
    pbError = '';
    pbFieldErr = '';
    pbId = p.id;
    pbName = p.name;
    pbDesc = p.description || '';
    const existingAllowed = Array.isArray(p.allowed_resolutions) ? [...p.allowed_resolutions] : [];
    pbRestrictRes = existingAllowed.length > 0;
    pbAllowedRes = existingAllowed.length > 0 ? existingAllowed : ['1080p', '720p'];
    pbPrefRes = p.preferred_resolution || '';
    pbSources = [...(p.preferred_sources || [])];
    pbProtocol = p.preferred_protocol || '';
    pbHDR = !!p.prefer_hdr;
    pbAtmos = !!p.prefer_atmos;
    pbCompact = !!p.prefer_compact_codec;
    pbAvoidHDX265 = !pbCompact && !!p.avoid_hd_x265;
    pbMaxGB = p.max_size_gb ?? 0;
    const flags = new Set(p.hard_reject_flags || []);
    flags.add('sample');
    pbFlags = [...flags];
  }

  untrack(() => {
    if (mode === 'edit') openEditProfile(source);
    else openNewProfile(source);
  });

  function setResStrictMode(restrict) {
    pbRestrictRes = restrict;
    if (restrict) {
      if (pbAllowedRes.length === 0) pbAllowedRes = ['1080p', '720p'];
      if (pbPrefRes && !pbAllowedRes.includes(pbPrefRes)) pbPrefRes = pbAllowedRes[0];
    }
  }

  function toggleRes(r, e) {
    if (pbAllowedRes.includes(r)) {
      if (pbAllowedRes.length <= 1) {
        if (e?.currentTarget) e.currentTarget.checked = true;
        return;
      }
      pbAllowedRes = pbAllowedRes.filter((x) => x !== r);
      if (pbPrefRes === r) pbPrefRes = pbAllowedRes[0];
    } else {
      pbAllowedRes = [...pbAllowedRes, r];
    }
  }

  function toggleSource(s) {
    if (pbSources.includes(s)) pbSources = pbSources.filter((x) => x !== s);
    else {
      const rank = ALL_SOURCES.indexOf(s);
      const at = pbSources.findIndex((x) => ALL_SOURCES.indexOf(x) > rank);
      pbSources = at < 0 ? [...pbSources, s] : [...pbSources.slice(0, at), s, ...pbSources.slice(at)];
    }
  }

  function toggleFlag(f) {
    if (f === 'sample') return;
    if (pbFlags.includes(f)) pbFlags = pbFlags.filter((x) => x !== f);
    else pbFlags = [...pbFlags, f];
  }

  async function saveProfile(e) {
    e.preventDefault();
    if (pbSaving) return;
    pbSaving = true;
    pbError = '';
    pbFieldErr = '';
    try {
      const payload = {
        name: pbName.trim(),
        description: pbDesc.trim(),
        preferred_resolution: pbPrefRes,
        allowed_resolutions: pbRestrictRes ? pbAllowedRes : [],
        preferred_sources: pbSources,
        preferred_protocol: pbProtocol,
        prefer_hdr: pbHDR,
        prefer_atmos: pbAtmos,
        prefer_compact_codec: pbCompact,
        avoid_hd_x265: !pbCompact && pbAvoidHDX265,
        max_size_gb: Number(pbMaxGB) || 0,
        hard_reject_flags: pbFlags,
      };
      let url = '/api/v1/decision/profiles';
      let method = 'POST';
      if (builderMode === 'create') {
        payload.id = pbId.trim();
      } else {
        url = `/api/v1/decision/profiles/${encodeURIComponent(pbId)}`;
        method = 'PATCH';
      }
      const res = await fetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        pbError = data.detail ? t(data.detail) : tf('Save failed (HTTP {status})', { status: res.status });
        pbFieldErr = data.field || '';
        return;
      }
      await onSaved?.(data, builderMode);
    } catch {
      pbError = t('Network error saving profile. Please try again.');
    } finally {
      pbSaving = false;
    }
  }

  let backdropPointerDown = false;
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && !pbSaving) onClose(); }} />

<div
  class="pb-bg"
  use:portal
  role="presentation"
  onpointerdown={(e) => { backdropPointerDown = e.target === e.currentTarget; }}
  onclick={(e) => {
    if (backdropPointerDown && e.target === e.currentTarget && !pbSaving) onClose();
    backdropPointerDown = false;
  }}
>
  <div class="pb-drawer" role="dialog" aria-modal="true" aria-labelledby="pb-title">
    <div class="pb-head">
      <div>
        <p class="v-kicker">{builderMode === 'create' ? t('NEW INTENT PROFILE') : t('EDIT INTENT PROFILE')}</p>
        <h3 id="pb-title">{builderMode === 'create' ? t('Create Custom Intent Profile') : `${t('Edit')} ${pbName}`}</h3>
      </div>
      <button type="button" class="icon-mini" aria-label={t('Close builder')} disabled={pbSaving} onclick={() => { if (!pbSaving) onClose(); }}>
        <X size={15} />
      </button>
    </div>

    <form class="form-stack" onsubmit={saveProfile}>
      {#if builderMode === 'create'}
        <div class="v-field">
          <span class="v-field-label">{t('Quick-Start Templates (Optional)')}</span>
          <div class="pb-check-grid">
            {#each STARTER_TEMPLATES as tpl (tpl.label)}
              <button type="button" class="v-btn-ghost xs-b" onclick={() => applyStarterTemplate(tpl)}>
                <Sparkles size={12} /> {t(tpl.label)}
              </button>
            {/each}
          </div>
        </div>
      {/if}

      <label class="v-field" for="pb-name">
        <span class="v-field-label">{t('Display Name')}</span>
        <input
          id="pb-name"
          name="pb_name"
          class="v-input"
          type="text"
          placeholder={t('e.g. Anime 1080p Compact')}
          bind:value={pbName}
          oninput={() => { if (builderMode === 'create' && !pbSlugTouched) pbId = slugify(pbName); }}
          required
        />
      </label>

      <div class="v-field">
        <div style="display:flex; justify-content:space-between; align-items:center; gap:8px;">
          <span class="v-field-label">{t('Profile ID:')} <code class="mono-raw">{pbId || t('auto-generated')}</code></span>
          {#if builderMode === 'create'}
            <button type="button" class="v-btn-ghost xs-b" onclick={() => (pbShowSlug = !pbShowSlug)}>
              {pbShowSlug ? t('Hide Custom ID') : t('Edit ID')}
            </button>
          {/if}
        </div>
        {#if pbShowSlug && builderMode === 'create'}
          <input
            id="pb-slug"
            name="pb_slug"
            class="v-input mono-raw"
            type="text"
            placeholder="anime-1080p-compact"
            bind:value={pbId}
            oninput={() => (pbSlugTouched = true)}
            required
          />
        {/if}
      </div>

      <label class="v-field" for="pb-desc">
        <span class="v-field-label">{t('Plain-English Description')}</span>
        <input id="pb-desc" name="pb_desc" class="v-input" type="text" placeholder={t('Short explanation of what this profile prefers')} bind:value={pbDesc} />
      </label>

      <div class="pb-sec-label pref">{t('Ranking Preferences (Never Lock You Out)')}</div>

      <div class="v-field">
        <span class="v-field-label">{t('Preferred Resolution (Score Boost Only)')}</span>
        <div class="pb-check-grid">
          <label class="pb-chip" class:on={pbPrefRes === ''}>
            <input id="pb-pref-any" name="pb_pref_res" type="radio" value="" bind:group={pbPrefRes} />
            <span>{t('Best Available (Any)')}</span>
          </label>
          {#each (pbRestrictRes ? pbAllowedRes : ALL_RES) as r (r)}
            <label class="pb-chip" class:on={pbPrefRes === r}>
              <input id="pb-pref-{r}" name="pb_pref_res" type="radio" value={r} bind:group={pbPrefRes} />
              <span>{r}</span>
            </label>
          {/each}
        </div>
      </div>

      <div class="v-field">
        <span class="v-field-label">{t('Preferred Sources')} ({t('1 = first choice')})</span>
        <div class="pb-check-grid">
          {#each ALL_SOURCES as s (s)}
            <label class="pb-chip" class:on={pbSources.includes(s)}>
              <input id="pb-src-{s}" name="pb_src_{s}" type="checkbox" checked={pbSources.includes(s)} onchange={() => toggleSource(s)} />
              <span>{#if pbSources.includes(s)}<span class="tnum">{pbSources.indexOf(s) + 1}.</span> {/if}{s.toUpperCase()}</span>
            </label>
          {/each}
        </div>
      </div>

      <div class="v-field">
        <span class="v-field-label">{t('Quality Preferences')}</span>
        <div class="pb-check-grid">
          <label class="pb-chip" class:on={pbHDR}>
            <input id="pb-prefer-hdr" name="pb_prefer_hdr" type="checkbox" bind:checked={pbHDR} />
            <span>{t('Prefer HDR / Dolby Vision')}</span>
          </label>
          <label class="pb-chip" class:on={pbAtmos}>
            <input id="pb-prefer-atmos" name="pb_prefer_atmos" type="checkbox" bind:checked={pbAtmos} />
            <span>{t('Prefer Atmos / TrueHD')}</span>
          </label>
          <label class="pb-chip" class:on={pbCompact}>
            <input id="pb-prefer-compact" name="pb_prefer_compact" type="checkbox" bind:checked={pbCompact} onchange={() => { if (pbCompact) pbAvoidHDX265 = false; }} />
            <span>{t('Prefer Compact HEVC/AV1')}</span>
          </label>
          <label class="pb-chip" class:on={pbAvoidHDX265}>
            <input id="pb-avoid-hd-x265" name="pb_avoid_hd_x265" type="checkbox" bind:checked={pbAvoidHDX265} onchange={() => { if (pbAvoidHDX265) pbCompact = false; }} />
            <span>{t('Avoid x265 on HD (720p/1080p)')}</span>
          </label>
        </div>
      </div>

      <label class="v-field" for="pb-protocol">
        <span class="v-field-label">{t('Preferred Download Protocol (+10 score tie-breaker)')}</span>
        <select id="pb-protocol" name="pb_protocol" class="v-input" bind:value={pbProtocol}>
          <option value="">{t('Any Protocol (No preference)')}</option>
          <option value="usenet">{t('Usenet (Newznab — Prefer fast encrypted NZBs)')}</option>
          <option value="torrent">{t('Torrent (Torznab — Prefer P2P releases)')}</option>
        </select>
      </label>

      <div class="pb-sec-label hard">{t('Hard Rules (Can Block Releases)')}</div>

      <div class="v-field">
        <span class="v-field-label">{t('Resolution Lockout Mode')}</span>
        <div class="pb-check-grid">
          <label class="pb-chip" class:on={!pbRestrictRes}>
            <input id="pb-res-mode-any" name="pb_res_mode" type="radio" checked={!pbRestrictRes} onchange={() => setResStrictMode(false)} />
            <span>{t('Accept any resolution (never lock out)')}</span>
          </label>
          <label class="pb-chip" class:on={pbRestrictRes}>
            <input id="pb-res-mode-strict" name="pb_res_mode" type="radio" checked={pbRestrictRes} onchange={() => setResStrictMode(true)} />
            <span>{t('Restrict to specific resolutions')}</span>
          </label>
        </div>
        {#if pbRestrictRes}
          <div class="pb-check-grid" style="margin-top:8px;">
            {#each ALL_RES as r (r)}
              <label class="pb-chip" class:on={pbAllowedRes.includes(r)}>
                <input id="pb-res-{r}" name="pb_res_{r}" type="checkbox" checked={pbAllowedRes.includes(r)} onchange={(e) => toggleRes(r, e)} />
                <span>{r}</span>
              </label>
            {/each}
          </div>
        {/if}
      </div>

      <div class="v-field">
        <label class="v-field-label" for="pb-max-gb">{t('Maximum File Size Cap')}</label>
        <NumericSelect id="pb-max-gb" name="pb_max_gb" bind:value={pbMaxGB} options={pbMaxSizeOptions} min={0} max={500} step={0.5} unit="GB" />
      </div>

      <div class="v-field">
        <span class="v-field-label">{t('Hard-Reject Flags')}</span>
        <div class="pb-check-grid">
          {#each ALL_FLAGS as fl (fl.id)}
            <label class="pb-chip" class:on={pbFlags.includes(fl.id)} class:locked={fl.id === 'sample'}>
              <input
                id="pb-flag-{fl.id}"
                name="pb_flag_{fl.id}"
                type="checkbox"
                checked={pbFlags.includes(fl.id)}
                disabled={fl.id === 'sample'}
                onchange={() => toggleFlag(fl.id)}
              />
              <span>{t(fl.label)}</span>
            </label>
          {/each}
        </div>
      </div>

      {#if pbError}
        <div class="pb-err">{#if pbFieldErr}<strong>{pbFieldErr}:</strong> {/if}{pbError}</div>
      {/if}

      <div class="pb-foot">
        <button type="button" class="v-btn-ghost" onclick={() => onClose()}>{t('Cancel')}</button>
        <button type="submit" class="v-btn" disabled={pbSaving}>
          {pbSaving ? t('Saving…') : builderMode === 'create' ? t('Save Custom Profile') : t('Save Changes')}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .pb-sec-label {
    font-size: 0.72rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.06em;
    padding-top: 6px; border-top: 1px solid rgba(148, 163, 184, 0.14);
  }
  .pb-sec-label.pref { color: #818cf8; }
  .pb-sec-label.hard { color: #fbbf24; }
  .icon-mini {
    width: 26px; height: 26px; border-radius: 7px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-mini:hover { border-color: #818cf8; color: #fff; }

  .pb-bg {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center; padding: 20px;
    background: rgba(6, 10, 19, 0.72); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    overflow-y: auto;
  }
  .pb-drawer {
    width: min(580px, 100%); max-height: 90vh; overflow-y: auto; border-radius: 16px;
    background: linear-gradient(180deg, #111c33 0%, #0b1324 100%);
    border: 1px solid rgba(99, 102, 241, 0.35);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.55);
    padding: 22px; display: flex; flex-direction: column; gap: 14px;
  }
  @media (max-width: 640px) {
    .pb-bg { padding: 10px; }
    .pb-drawer { padding: 16px; max-height: calc(100dvh - 20px); }
  }
  .pb-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
  .pb-head h3 { margin: 2px 0 0; font-size: 1.08rem; }
  .pb-check-grid { display: flex; flex-wrap: wrap; gap: 8px; }
  .pb-chip {
    display: inline-flex; align-items: center; gap: 6px; padding: 6px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.75); border: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem; color: #e2e8f0; cursor: pointer; user-select: none;
  }
  .pb-chip.on { background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.55); }
  .pb-chip.locked { opacity: 0.75; cursor: not-allowed; }
  .pb-err { padding: 9px 11px; border-radius: 8px; background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35); color: #fda4af; font-size: 0.8rem; }
  .pb-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 6px; }
  .form-stack { display: flex; flex-direction: column; gap: 14px; }
  .xs-b { height: 29px; padding: 0 10px; font-size: 0.75rem; }
  .mono-raw { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; color: var(--gold-text); word-break: break-all; margin: 0 0 10px; }
</style>
