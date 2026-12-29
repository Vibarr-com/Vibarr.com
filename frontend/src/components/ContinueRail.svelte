<script>
  import { t, tf } from '../lib/i18n.svelte.js';
  import { Play, X, Clock } from '@lucide/svelte';

  let { items = [], onResume, onRemove } = $props();

  function minsLeft(it) {
    if (!it.duration_s || it.duration_s <= it.position_s) return '';
    const m = Math.max(1, Math.round((it.duration_s - it.position_s) / 60));
    return tf('{n} min left', { n: m });
  }

  function safePct(it) {
    const raw = Number(it?.percent ?? 0);
    if (!Number.isFinite(raw) || raw <= 0) return 0;
    return Math.min(100, Math.round(raw));
  }
</script>

{#if items.length > 0}
  <section class="cw-section">
    <div class="cw-head">
      <span class="cw-emblem"><Clock size={16} /></span>
      <h2>{t('Continue Watching')}</h2>
    </div>
    <div class="glow-rule"></div>

    <div class="cw-rail" role="list">
      {#each items as it (`${it.root_id || ''}:${it.rel_path}`)}
        {@const pct = safePct(it)}
        {@const left = minsLeft(it)}
        <div class="cw-card" role="listitem">
          <button type="button" class="cw-main" aria-label={`${tf('Resume {title}', { title: it.title })}${left ? `, ${left}` : `, ${pct}%`}`} onclick={() => onResume?.(it)}>
            <div class="cw-thumb">
              {#if it.poster_url}
                <img src={it.poster_url} alt="" loading="lazy" />
              {:else}
                <div class="cw-fallback"><Play size={26} /></div>
              {/if}
              <div class="cw-play-ov"><Play size={22} fill="currentColor" /></div>
              <div class="cw-bar" role="progressbar" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
                <div class="cw-fill" style="width: {pct > 0 ? Math.max(2, pct) : 0}%"></div>
              </div>
            </div>
            <div class="cw-meta">
              <strong title={it.title}>{it.title}</strong>
              <span class="cw-sub tnum">
                {#if it.season > 0 && it.episode > 0}S{it.season} · E{it.episode} · {/if}{left || `${pct}%`}
              </span>
            </div>
          </button>
          <button type="button" class="cw-del" title={t('Remove from Continue Watching')} aria-label={tf('Remove {title}', { title: it.title })} onclick={() => onRemove?.(it)}>
            <X size={13} />
          </button>
        </div>
      {/each}
    </div>
  </section>
{/if}

<style>
  .cw-section { display: flex; flex-direction: column; gap: 10px; margin-bottom: 18px; }
  .cw-head { display: flex; align-items: center; gap: 10px; }
  .cw-head h2 { margin: 0; font-size: 1.15rem; font-weight: 700; color: #f8fafc; }
  .cw-emblem {
    width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center;
    background: rgba(245, 158, 11, 0.16); border: 1px solid rgba(245, 158, 11, 0.35); color: #fbbf24;
  }
  .glow-rule { height: 2px; background: linear-gradient(90deg, rgba(245, 158, 11, 0.75), rgba(99, 102, 241, 0.55), transparent); border-radius: 99px; }

  .cw-rail {
    display: flex; gap: 14px; overflow-x: auto; padding: 0 4px 6px;
    scroll-snap-type: x mandatory; scroll-padding: 0 4px; scrollbar-width: none;
  }
  .cw-rail::-webkit-scrollbar { display: none; }
  .cw-card {
    position: relative; width: 230px; flex-shrink: 0; scroll-snap-align: start;
    border-radius: 10px; overflow: hidden;
    background: rgba(17, 24, 39, 0.7); border: 1px solid rgba(148, 163, 184, 0.16);
    transition: border-color 0.15s, transform 0.15s;
  }
  .cw-card:hover { border-color: rgba(245, 158, 11, 0.55); }
  @media (prefers-reduced-motion: no-preference) {
    .cw-card:hover { transform: translateY(-2px); }
  }
  .cw-main { display: block; width: 100%; background: none; border: none; padding: 0; text-align: left; color: inherit; cursor: pointer; }
  .cw-thumb { position: relative; aspect-ratio: 16 / 9; background: #0b1120; overflow: hidden; }
  .cw-thumb img { width: 100%; height: 100%; object-fit: cover; opacity: 0.85; }
  .cw-fallback { width: 100%; height: 100%; display: grid; place-items: center; color: #818cf8; background: linear-gradient(135deg, #0f172a, #1e1b4b); }
  .cw-play-ov {
    position: absolute; inset: 0; display: grid; place-items: center;
    background: rgba(2, 6, 23, 0.35); color: #fbbf24; opacity: 0; transition: opacity 0.15s; pointer-events: none;
  }
  .cw-card:hover .cw-play-ov, .cw-card:focus-within .cw-play-ov { opacity: 1; }
  .cw-bar { position: absolute; left: 0; right: 0; bottom: 0; height: 3px; background: rgba(15, 23, 42, 0.85); }
  .cw-fill { height: 100%; background: #f59e0b; }
  .cw-meta { padding: 9px 11px; }
  .cw-meta strong { display: block; font-size: 0.84rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .cw-sub { display: block; font-size: 0.72rem; color: #94a3b8; margin-top: 2px; }
  .cw-del {
    position: absolute; top: 6px; right: 6px; width: 26px; height: 26px; border-radius: 999px;
    display: grid; place-items: center; cursor: pointer; opacity: 0; transition: opacity 0.15s;
    background: rgba(2, 6, 23, 0.78); border: 1px solid rgba(148, 163, 184, 0.25); color: #e2e8f0;
  }
  .cw-card:hover .cw-del, .cw-card:focus-within .cw-del { opacity: 1; }
  .cw-del:hover { background: #dc2626; border-color: #ef4444; color: #fff; }
  @media (hover: none) {
    .cw-del { opacity: 1; width: 34px; height: 34px; }
    .cw-play-ov { opacity: 0.85; }
  }
</style>
