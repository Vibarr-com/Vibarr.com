<script>
  import { Sparkles, MonitorPlay, Compass, Heart, ChevronLeft, ChevronRight, Check, X } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { portal } from '../lib/portal.js';

  let {
    open = false,
    username = '',
    customSteps = null,
    supportEnabled = false,
    onOpenSupport = null,
    onClose,
  } = $props();

  const DEFAULT_STEPS = [
    {
      title: 'Welcome to the Server',
      body: 'Your personal media and request portal is ready. Browse movies, series, and collections tailored to your account with zero clutter.',
      icon: Sparkles,
    },
    {
      title: 'Watching on Web, Phone & TV',
      body: 'Stream right in your browser on desktop, tablet, or phone, switch audio and subtitle tracks on the fly, or dock a floating mini-player while you browse.',
      icon: MonitorPlay,
    },
    {
      title: 'Requesting Titles & Reporting Playback Issues',
      body: 'Use Discover to search and request movies or shows you want added. If a stream ever has out-of-sync subtitles or audio trouble, flag it directly inside the player.',
      icon: Compass,
    },
    {
      title: 'Support & Tips',
      body: 'Set a quick-switch PIN or two-factor authentication under Account & 2FA for extra privacy, and check server announcements or support details anytime from the header.',
      icon: Heart,
    },
  ];

  const STEP_ICONS = [Sparkles, MonitorPlay, Compass, Heart];

  let stepIdx = $state(0);
  let fetchedSteps = $state(null);

  function markWelcomed(name) {
    const clean = String(name || '').trim();
    if (!clean) return;
    try {
      window.localStorage?.setItem(`vibarr_welcomed_${clean}`, '1');
      window.localStorage?.removeItem('vibarr_pending_welcome_user');
    } catch {}
  }

  function normalizeSteps(raw) {
    if (!Array.isArray(raw) || raw.length === 0) return null;
    const out = [];
    for (let i = 0; i < raw.length; i++) {
      const item = raw[i];
      if (typeof item === 'string' && item.trim()) {
        out.push({
          title: `Step ${i + 1}`,
          body: item.trim(),
          icon: STEP_ICONS[i % STEP_ICONS.length],
        });
      } else if (item && typeof item === 'object') {
        const title = String(item.title ?? item.heading ?? '').trim();
        const body = String(item.body ?? item.description ?? item.text ?? '').trim();
        if (!title && !body) continue;
        out.push({
          title: title || `Step ${out.length + 1}`,
          body,
          icon: STEP_ICONS[out.length % STEP_ICONS.length],
        });
      }
    }
    return out.length > 0 ? out : null;
  }

  const steps = $derived(normalizeSteps(customSteps) || normalizeSteps(fetchedSteps) || DEFAULT_STEPS);
  const currentStep = $derived(steps[Math.min(stepIdx, steps.length - 1)] || DEFAULT_STEPS[0]);
  const isLastStep = $derived(stepIdx >= steps.length - 1);

  $effect(() => {
    if (!open) return;
    stepIdx = 0;
    markWelcomed(username);
    if (customSteps !== null) return;
    let cancelled = false;
    fetch('/api/v1/supporter/public')
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (cancelled || !d) return;
        const list = d.welcome_steps ?? d.supporter?.welcome_steps ?? null;
        if (Array.isArray(list)) fetchedSteps = list;
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  });

  function finish() {
    markWelcomed(username);
    onClose?.();
  }
</script>

<svelte:window onkeydown={(e) => { if (open && e.key === 'Escape') finish(); }} />

{#if open}
  {@const StepIcon = currentStep.icon || Sparkles}
  <div
    class="wo-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) finish(); }}
  >
    <div class="v-card wo-modal" role="dialog" aria-modal="true" aria-labelledby="welcome-onboarding-title">
      <header class="wo-top">
        <span class="v-kicker">{t('GETTING STARTED GUIDE')}</span>
        <button type="button" class="wo-close" aria-label={t('Close')} onclick={finish}>
          <X size={16} />
        </button>
      </header>

      <div class="wo-tabs" role="tablist" aria-label={t('Getting started steps')}>
        {#each steps as s, idx (idx)}
          <button
            type="button"
            role="tab"
            class="wo-step-dot"
            class:active={stepIdx === idx}
            aria-selected={stepIdx === idx}
            aria-label="{idx + 1}. {t(s.title)}"
            onclick={() => (stepIdx = idx)}
          >
            <span class="tnum">{idx + 1}</span>
          </button>
        {/each}
      </div>

      <div class="wo-hero">
        <div class="wo-ic-ring">
          <StepIcon size={24} />
        </div>
        <h3 id="welcome-onboarding-title">{t(currentStep.title)}</h3>
        <p>{t(currentStep.body)}</p>
      </div>

      <footer class="wo-foot">
        <div class="wo-foot-left">
          {#if stepIdx > 0}
            <button type="button" class="v-btn-ghost sm-b" onclick={() => (stepIdx = Math.max(0, stepIdx - 1))}>
              <ChevronLeft size={14} /> {t('Back')}
            </button>
          {/if}
        </div>
        <div class="wo-foot-right">
          {#if isLastStep && supportEnabled && onOpenSupport}
            <button
              type="button"
              class="v-btn-ghost sm-b wo-sup-btn"
              onclick={() => { finish(); onOpenSupport(); }}
            >
              <Heart size={14} /> {t('Support Server')}
            </button>
          {/if}
          {#if isLastStep}
            <button type="button" class="v-btn sm-b" onclick={finish}>
              <Check size={14} /> {t('Start Exploring')}
            </button>
          {:else}
            <button type="button" class="v-btn sm-b" onclick={() => (stepIdx = Math.min(steps.length - 1, stepIdx + 1))}>
              {t('Next')} <ChevronRight size={14} />
            </button>
          {/if}
        </div>
      </footer>
    </div>
  </div>
{/if}

<style>
  .wo-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1240;
    background: rgba(2, 6, 23, 0.76);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 16px;
  }
  .wo-modal {
    width: min(500px, 100%);
    padding: 22px 24px;
    border-radius: 18px;
    background: rgba(13, 20, 36, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.72);
    display: flex;
    flex-direction: column;
    gap: 18px;
  }
  .wo-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .wo-close {
    width: 34px;
    height: 34px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
  }
  .wo-close:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #ffffff;
  }
  .wo-tabs {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
  }
  .wo-step-dot {
    width: 32px;
    height: 32px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.25);
    background: rgba(15, 23, 42, 0.7);
    color: #94a3b8;
    font-size: 0.78rem;
    font-weight: 700;
    display: grid;
    place-items: center;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .wo-step-dot:hover {
    border-color: rgba(129, 140, 248, 0.55);
    color: #f8fafc;
  }
  .wo-step-dot.active {
    background: linear-gradient(135deg, #6366f1, #818cf8);
    border-color: #a5b4fc;
    color: #ffffff;
    box-shadow: 0 0 14px rgba(99, 102, 241, 0.45);
  }
  .wo-hero {
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 10px;
    padding: 8px 6px 4px;
  }
  .wo-ic-ring {
    width: 54px;
    height: 54px;
    border-radius: 16px;
    display: grid;
    place-items: center;
    background: rgba(99, 102, 241, 0.16);
    border: 1px solid rgba(129, 140, 248, 0.4);
    color: #a5b4fc;
    margin-bottom: 2px;
  }
  .wo-hero h3 {
    margin: 0;
    font-size: 1.16rem;
    color: #f8fafc;
  }
  .wo-hero p {
    margin: 0;
    font-size: 0.89rem;
    line-height: 1.58;
    color: #cbd5e1;
  }
  .wo-foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 12px;
    border-top: 1px solid rgba(148, 163, 184, 0.12);
    flex-wrap: wrap;
  }
  .wo-foot-left, .wo-foot-right {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .sm-b {
    height: 36px;
    padding: 0 14px;
    font-size: 0.82rem;
  }
  .wo-sup-btn {
    border-color: rgba(244, 114, 182, 0.4);
    color: #fbcfe8;
  }
</style>
