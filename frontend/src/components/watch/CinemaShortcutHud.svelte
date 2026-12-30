<script>
  import { Keyboard, X } from '@lucide/svelte';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    open = true,
    usePortal = false,
    onClose = null,
  } = $props();

  const SHORTCUT_GROUPS = [
    {
      heading: 'Playback',
      items: [
        { keys: ['Space', 'K'], label: 'Play / Pause' },
        { keys: ['J', '←'], label: 'Back 10s' },
        { keys: ['→'], label: 'Forward 10s' },
        { keys: ['L'], label: 'Forward 30s' },
        { keys: ['N'], label: 'Next Episode' },
      ],
    },
    {
      heading: 'Sound & Display',
      items: [
        { keys: ['↑', '↓'], label: 'Volume' },
        { keys: ['M'], label: 'Mute / Unmute' },
        { keys: ['C'], label: 'Subtitles' },
        { keys: ['F'], label: 'Fullscreen' },
        { keys: ['?'], label: 'Keyboard Shortcuts' },
      ],
    },
  ];

  let dialogEl = $state(null);

  function maybePortal(node) {
    if (!usePortal) return {};
    return portal(node);
  }

  $effect(() => {
    if (!open) return;
    const el = dialogEl;
    if (!el) return;
    const prev = document.activeElement;
    el.focus();
    const onKey = (e) => {
      if ((e.key === 'Escape' || e.key === '?') && !e.defaultPrevented) {
        e.preventDefault();
        e.stopPropagation();
        onClose?.();
      }
    };
    window.addEventListener('keydown', onKey, true);
    return () => {
      window.removeEventListener('keydown', onKey, true);
      if (prev && typeof prev.focus === 'function' && prev.isConnected) prev.focus();
    };
  });
</script>

{#if open}
  <div
    class="csh-backdrop"
    class:inline-hud={!usePortal}
    use:maybePortal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
  >
    <div
      bind:this={dialogEl}
      class="csh-card"
      role="dialog"
      aria-modal="true"
      aria-labelledby="cinema-shortcut-hud-title"
      tabindex="-1"
      use:trapFocus
    >
      <header class="csh-head">
        <div class="csh-head-l">
          <span class="csh-icon"><Keyboard size={17} /></span>
          <div>
            <p class="csh-kicker">{t('CINEMA CONTROLS')}</p>
            <h3 id="cinema-shortcut-hud-title">{t('Keyboard Shortcuts')}</h3>
          </div>
        </div>
        <button type="button" class="csh-close" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={15} />
        </button>
      </header>

      <div class="csh-grid">
        {#each SHORTCUT_GROUPS as group (group.heading)}
          <section class="csh-section">
            <h4>{t(group.heading)}</h4>
            <ul class="csh-list">
              {#each group.items as row (row.label)}
                <li class="csh-row">
                  <span class="csh-lbl">{t(row.label)}</span>
                  <span class="csh-keys">
                    {#each row.keys as k, idx (k)}
                      {#if idx > 0}<span class="csh-sep">/</span>{/if}
                      <kbd class="csh-kbd">{k === 'Space' ? t('Space') : k}</kbd>
                    {/each}
                  </span>
                </li>
              {/each}
            </ul>
          </section>
        {/each}
      </div>

      <footer class="csh-foot">
        <span>{t('Press ? or Esc anytime to dismiss')}</span>
      </footer>
    </div>
  </div>
{/if}

<style>
  .csh-backdrop {
    position: fixed; inset: 0; z-index: 270;
    background: rgba(4, 7, 16, 0.72); backdrop-filter: blur(8px);
    display: flex; align-items: center; justify-content: center; padding: 16px;
  }
  .csh-backdrop.inline-hud {
    position: absolute; z-index: 45;
  }
  .csh-card {
    width: min(620px, 100%); border-radius: 16px; padding: 18px 20px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.96), rgba(8, 12, 24, 0.98));
    border: 1px solid rgba(165, 180, 252, 0.3);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.7);
    color: #f8fafc; display: flex; flex-direction: column; gap: 14px;
    max-height: 100%; overflow-y: auto;
  }
  .csh-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
  .csh-head-l { display: flex; align-items: center; gap: 10px; }
  .csh-icon {
    width: 35px; height: 35px; border-radius: 10px; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.25); border: 1px solid rgba(165, 180, 252, 0.38); color: #e0e7ff;
  }
  .csh-kicker { margin: 0; font-size: 0.66rem; font-weight: 800; letter-spacing: 0.08em; color: #94a3b8; }
  .csh-head-l h3 { margin: 2px 0 0; font-size: 1.05rem; color: #f8fafc; }
  .csh-close {
    width: 40px; height: 40px; flex-shrink: 0; border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.75); color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }

  .csh-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  .csh-section {
    padding: 12px 13px; border-radius: 12px;
    background: rgba(30, 41, 59, 0.48); border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex; flex-direction: column; gap: 9px;
  }
  .csh-section h4 {
    margin: 0; font-size: 0.74rem; font-weight: 800; text-transform: uppercase;
    letter-spacing: 0.05em; color: #a5b4fc;
  }
  .csh-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 7px; }
  .csh-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 0.82rem; }
  .csh-lbl { color: #e2e8f0; }
  .csh-keys { display: inline-flex; align-items: center; gap: 4px; flex-shrink: 0; }
  .csh-sep { color: #64748b; font-size: 0.74rem; }
  .csh-kbd {
    min-width: 25px; height: 24px; padding: 0 7px; border-radius: 6px;
    background: rgba(15, 23, 42, 0.92); border: 1px solid rgba(148, 163, 184, 0.36);
    box-shadow: 0 2px 0 rgba(15, 23, 42, 0.95);
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 0.74rem; font-weight: 700; color: #f8fafc;
    display: inline-flex; align-items: center; justify-content: center;
  }

  .csh-foot { text-align: center; font-size: 0.75rem; color: #94a3b8; }

  @media (max-width: 560px) {
    .csh-grid { grid-template-columns: 1fr; }
  }
</style>
