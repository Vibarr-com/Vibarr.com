<script>
  import { onMount } from 'svelte';

  let images = $state([]);
  let layerA = $state('');
  let layerB = $state('');
  let showA = $state(true);
  let idx = 0;

  onMount(() => {
    let timer;
    let alive = true;
    const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;

    (async () => {
      try {
        const res = await fetch('/api/v1/auth/backdrops');
        if (!res.ok || !alive) return;
        const data = await res.json();
        if (!alive) return;
        const safeBackdropRe = /^https:\/\/image\.tmdb\.org\/t\/p\/w\d+\/[A-Za-z0-9._-]+$/;
        const list = (data.images || []).filter((u) => typeof u === 'string' && safeBackdropRe.test(u));
        if (list.length === 0) return;
        // Shuffle slightly so every session feels fresh
        for (let i = list.length - 1; i > 0; i--) {
          const j = Math.floor(Math.random() * (i + 1));
          [list[i], list[j]] = [list[j], list[i]];
        }
        images = list;
        layerA = list[0];
        showA = true;
        if (list.length > 1) {
          const preload = new Image();
          preload.src = list[1];
        }
        if (!reduced && list.length > 1) {
          timer = setInterval(() => {
            if (document.hidden) return;
            idx = (idx + 1) % list.length;
            const nextUrl = list[idx];
            const ahead = new Image();
            ahead.src = list[(idx + 1) % list.length];
            if (showA) {
              layerB = nextUrl;
              showA = false;
            } else {
              layerA = nextUrl;
              showA = true;
            }
          }, 20000);
        }
      } catch {}
    })();

    return () => {
      alive = false;
      if (timer) clearInterval(timer);
    };
  });
</script>

<div class="rb-layer" class:visible={showA && layerA} style:background-image={layerA ? `url("${layerA}")` : 'none'}></div>
<div class="rb-layer" class:visible={!showA && layerB} style:background-image={layerB ? `url("${layerB}")` : 'none'}></div>
<div class="rb-overlay"></div>

<style>
  .rb-layer {
    position: fixed;
    inset: 0;
    z-index: 0;
    background-size: cover;
    background-position: center center;
    background-repeat: no-repeat;
    opacity: 0;
    transform: scale(1.03);
    transition: opacity 2s ease-in-out, transform 14s ease-out;
    will-change: opacity, transform;
    pointer-events: none;
  }
  .rb-layer.visible {
    opacity: 1;
    transform: scale(1);
  }
  .rb-overlay {
    position: fixed;
    inset: 0;
    z-index: 1;
    pointer-events: none;
    background:
      linear-gradient(90deg,
        rgba(10, 14, 23, 0.97) 0%,
        rgba(10, 14, 23, 0.92) 260px,
        rgba(10, 14, 23, 0.78) 420px,
        rgba(10, 14, 23, 0.55) 60%,
        rgba(10, 14, 23, 0.45) 100%
      ),
      radial-gradient(ellipse at center, rgba(10, 14, 23, 0.3) 0%, rgba(10, 14, 23, 0.65) 100%),
      linear-gradient(180deg, transparent 0%, transparent 60%, rgba(10, 14, 23, 0.4) 100%);
  }
</style>
