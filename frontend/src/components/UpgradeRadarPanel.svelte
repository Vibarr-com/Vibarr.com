<script>
  import { t } from '../lib/i18n.svelte.js';
  import { ArrowUpCircle, Search, ChevronDown, ChevronRight, Sparkles } from '@lucide/svelte';
  import { parseFileTier } from '../lib/upgradeRadar.js';

  let {
    movies = [],
    profiles = [],
    onSearchUpgrade,
    onInspectMovie,
  } = $props();

  let expanded = $state(false);

  function parseProfileTarget(profileId, profileMap) {
    const p = profileMap.get(profileId);
    const prefRes = String(p?.preferred_resolution || '').toLowerCase();
    const key = String(`${prefRes} ${p?.name || ''} ${profileId || ''}`).toLowerCase();
    let targetRes = 1080;
    let targetLabel = p?.name || p?.preferred_resolution || profileId || '1080p';
    if (prefRes.includes('2160') || prefRes.includes('4k') || key.includes('2160') || key.includes('4k') || key.includes('uhd')) targetRes = 2160;
    else if (prefRes.includes('1080') || key.includes('1080')) targetRes = 1080;
    else if (prefRes.includes('720') || key.includes('720')) targetRes = 720;

    let targetSrc = 2;
    const sources = Array.isArray(p?.allowed_sources) ? p.allowed_sources.map((x) => String(x).toLowerCase()) : [];
    if (p?.prefer_remux || key.includes('remux') || (sources.length === 1 && sources[0] === 'remux')) targetSrc = 4;
    else if (key.includes('bluray') || key.includes('blu-ray') || (sources.length > 0 && !sources.includes('web-dl') && sources.includes('bluray'))) targetSrc = 3;
    return { targetRes, targetSrc, targetLabel };
  }

  const candidates = $derived.by(() => {
    const pMap = new Map((profiles || []).map((p) => [p.id, p]));
    const out = [];
    for (const m of movies || []) {
      for (const sl of m.slots || []) {
        if (sl.status !== 'available' || (!sl.file_path && !sl.measured_quality)) continue;
        const cur = parseFileTier(sl.measured_quality, sl.file_path);
        const tgt = parseProfileTarget(sl.profile, pMap);
        const needsResUpgrade = cur.res > 0 && cur.res < tgt.targetRes;
        const needsSrcUpgrade = cur.res === tgt.targetRes && cur.srcRank < tgt.targetSrc && tgt.targetSrc >= 3;
        if (!needsResUpgrade && !needsSrcUpgrade) continue;
        out.push({
          key: `${m.id}:${sl.id}`,
          movie: m,
          slot: sl,
          currentBadge: `${cur.resLabel}${cur.srcLabel ? ' ' + cur.srcLabel : ''}`,
          targetBadge: tgt.targetLabel,
          deltaLabel: needsResUpgrade ? `${cur.resLabel} → ${tgt.targetRes}p` : `${cur.srcLabel || 'WEB'} → ${tgt.targetSrc === 4 ? 'Remux' : 'Blu-ray'}`,
        });
      }
    }
    return out;
  });
</script>

{#if candidates.length > 0}
  <section class="ur-wrap" aria-label={t('Release Upgrade Radar')}>
    <button
      type="button"
      class="ur-head"
      aria-expanded={expanded}
      onclick={() => (expanded = !expanded)}
    >
      <div class="ur-head-left">
        <span class="ur-ic"><ArrowUpCircle size={15} /></span>
        <strong>{t('Upgrade Radar')}</strong>
        <span class="ur-count tnum">{candidates.length} {candidates.length === 1 ? t('candidate') : t('candidates')}</span>
        <span class="ur-sub">{t('Available library titles currently below their target quality profile')}</span>
      </div>
      <span class="ur-chev">
        {#if expanded}<ChevronDown size={15} />{:else}<ChevronRight size={15} />{/if}
      </span>
    </button>

    {#if expanded}
      <div class="ur-list">
        {#each candidates.slice(0, 12) as c (c.key)}
          <div class="ur-row">
            <button type="button" class="ur-title-btn" onclick={() => onInspectMovie?.(c.movie)}>
              <strong>{c.movie.title}</strong>
              {#if c.movie.year}<span class="tnum ur-yr">({c.movie.year})</span>{/if}
            </button>
            <div class="ur-diff">
              <span class="ur-cur">{c.currentBadge}</span>
              <span class="ur-arrow">→</span>
              <span class="ur-tgt"><Sparkles size={11} /> {c.targetBadge}</span>
            </div>
            <button type="button" class="v-btn-ghost ur-act" onclick={() => onSearchUpgrade?.(c.movie, c.slot)}>
              <Search size={12} /> {t('Search Upgrade')}
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </section>
{/if}

<style>
  .ur-wrap {
    margin-bottom: 14px;
    border-radius: 13px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(129, 140, 248, 0.28);
    overflow: hidden;
  }
  .ur-head {
    width: 100%;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 11px 14px;
    border: none;
    background: transparent;
    color: #f1f5f9;
    cursor: pointer;
    text-align: left;
  }
  .ur-head:hover { background: rgba(99, 102, 241, 0.08); }
  .ur-head-left { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; }
  .ur-ic { color: #38bdf8; display: inline-flex; }
  .ur-count {
    padding: 2px 8px;
    border-radius: 999px;
    background: rgba(56, 189, 248, 0.18);
    color: #7dd3fc;
    font-size: 0.72rem;
    font-weight: 700;
  }
  .ur-sub { font-size: 0.76rem; color: #94a3b8; }
  .ur-chev { color: #94a3b8; display: inline-flex; }

  .ur-list {
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    padding: 8px 12px 10px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .ur-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 7px 10px;
    border-radius: 9px;
    background: rgba(8, 13, 26, 0.62);
    border: 1px solid rgba(148, 163, 184, 0.12);
    flex-wrap: wrap;
  }
  .ur-title-btn {
    border: none;
    background: transparent;
    color: #f8fafc;
    font-size: 0.84rem;
    cursor: pointer;
    padding: 0;
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }
  .ur-title-btn:hover { color: #a5b4fc; }
  .ur-yr { color: #94a3b8; font-size: 0.76rem; }
  .ur-diff { display: flex; align-items: center; gap: 6px; font-size: 0.74rem; }
  .ur-cur { padding: 2px 7px; border-radius: 6px; background: rgba(148, 163, 184, 0.16); color: #cbd5e1; font-weight: 600; }
  .ur-arrow { color: #64748b; }
  .ur-tgt {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 8px;
    border-radius: 6px;
    background: rgba(99, 102, 241, 0.22);
    color: #c7d2fe;
    font-weight: 700;
  }
  .ur-act { height: 28px; padding: 0 10px; font-size: 0.75rem; }
</style>
