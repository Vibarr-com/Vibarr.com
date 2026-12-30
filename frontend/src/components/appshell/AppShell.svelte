<script>
  import { tick } from 'svelte';
  import { ArrowLeft, Menu, X } from '@lucide/svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { ui } from '../../lib/stores/ui.svelte.js';
  import { menuItemActive, activeMenuLabel, maySwitchSection } from '../../lib/appMenus.js';
  import { confirmLeave } from '../../lib/unsavedGuard.js';

  let {
    name = '',
    icon: AppIcon = null,
    accent = '99, 102, 241',
    menu = { items: [], settings: null },
    active = '',
    title = '',
    onSelect,
    onBack,
    toolbar = undefined,
    children,
  } = $props();

  let menuEl = $state(null);
  let barH = $state(54);
  const drawer = $derived(ui.isDrawerViewport);
  const open = $derived(drawer && ui.mobileMenuOpen);
  const barTitle = $derived(title || t(activeMenuLabel(menu, active)) || name);

  function pick(id) {
    const leave = maySwitchSection(menu, active, id, confirmLeave);
    if (drawer) ui.mobileMenuOpen = false;
    if (leave) onSelect?.(id);
  }

  function goBack() {
    if (drawer) ui.mobileMenuOpen = false;
    onBack?.();
  }

  async function openMenu() {
    ui.mobileMenuOpen = true;
    await tick();
    menuEl?.querySelector('button')?.focus();
  }
</script>

{#snippet entry(item, deep = false)}
  {@const on = deep ? item.id === active : menuItemActive(item, active)}
  <button
    type="button"
    class={deep ? 'as-item as-child' : 'as-item'}
    class:active={on}
    aria-current={on ? (deep || !(item.children?.length > 1) ? 'page' : 'true') : undefined}
    onclick={() => pick(item.id)}
  >
    {#if item.icon && !deep}<span class="as-ic"><item.icon size={15} /></span>{/if}
    <span class="as-lbl">{t(item.label)}</span>
    {#if item.badge > 0}<span class="as-badge tnum" class:alert={item.alert}>{item.badge.toLocaleString()}</span>{/if}
  </button>
  {#if !deep && on && item.children?.length > 1}
    <div class="as-children">
      {#each item.children as child (child.id + child.label)}
        {@render entry(child, true)}
      {/each}
    </div>
  {/if}
{/snippet}

<div class="as-shell" style="--as-accent: {accent}; --as-bar-h: {barH || 54}px;">
  <div class="as-rail">
    <aside class="as-menu" class:open bind:this={menuEl} inert={drawer && !open ? true : undefined}>
      <div class="as-head">
        <button type="button" class="as-back" onclick={goBack} title={t('Back to Vibarr')}>
          <ArrowLeft size={14} />
          <span>Vibarr</span>
        </button>
        {#if open}
          <button type="button" class="as-close" aria-label={t('Close menu')} onclick={() => (ui.mobileMenuOpen = false)}><X size={18} /></button>
        {/if}
      </div>
      <div class="as-brand">
        {#if AppIcon}<span class="as-brand-ic"><AppIcon size={15} /></span>{/if}
        <span class="as-brand-name">{name}</span>
      </div>
      <nav class="as-nav" aria-label={name}>
        {#each menu.items as item (item.id + item.label)}
          {@render entry(item)}
        {/each}
      </nav>
      {#if menu.settings}
        <div class="as-foot">
          {@render entry(menu.settings)}
        </div>
      {/if}
    </aside>
  </div>

  <div class="as-main" tabindex="-1">
    <header class="as-bar" bind:clientHeight={barH}>
      <div class="as-bar-left">
        {#if drawer}
          <button type="button" class="as-menu-btn" aria-label={t('Open app menu')} aria-expanded={open} onclick={openMenu}>
            <Menu size={17} />
          </button>
        {/if}
        <h1 class="as-title">{barTitle}</h1>
      </div>
      {#if toolbar}
        <div class="as-tools">{@render toolbar()}</div>
      {/if}
    </header>
    {@render children?.()}
  </div>
</div>

<style>
  .as-shell {
    --as-w: 224px;
    display: grid;
    grid-template-columns: var(--as-w) minmax(0, 1fr);
    width: 100%;
    min-height: 100vh;
    min-width: 0;
  }
  .as-rail {
    position: relative;
    background: var(--sidebar-bg);
    border-right: 1px solid rgba(var(--as-accent), 0.18);
  }
  .as-menu {
    position: sticky;
    top: 0;
    display: flex;
    flex-direction: column;
    height: 100dvh;
    overflow-y: auto;
    overflow-x: hidden;
    padding: 12px 0 14px;
    color: var(--sidebar-text);
    scrollbar-width: thin;
    scrollbar-color: rgba(255, 255, 255, 0.08) transparent;
  }
  .as-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0 10px 0 10px;
  }
  .as-back {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    height: 32px;
    padding: 0 12px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.15s ease, border-color 0.15s ease, color 0.15s ease;
  }
  .as-back:hover {
    border-color: rgba(var(--as-accent), 0.55);
    background: rgba(var(--as-accent), 0.14);
    color: #fff;
  }
  .as-close {
    width: 38px;
    height: 38px;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.7);
    color: #e2e8f0;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .as-brand {
    position: relative;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 14px 20px 13px;
    margin-bottom: 6px;
  }
  .as-brand::after {
    content: '';
    position: absolute;
    bottom: 0;
    left: 18px;
    right: 18px;
    height: 1px;
    background: linear-gradient(90deg, transparent, rgba(var(--as-accent), 0.4), transparent);
  }
  .as-brand-ic {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    display: inline-grid;
    place-items: center;
    flex-shrink: 0;
    background: rgba(var(--as-accent), 0.2);
    border: 1px solid rgba(var(--as-accent), 0.45);
    color: rgb(var(--as-accent));
  }
  .as-brand-name {
    font-size: 1rem;
    font-weight: 700;
    color: #f8fafc;
    letter-spacing: 0.01em;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .as-nav {
    display: flex;
    flex-direction: column;
    gap: 1px;
  }
  .as-foot {
    margin-top: auto;
    padding-top: 10px;
    border-top: 1px solid rgba(148, 163, 184, 0.08);
    display: flex;
    flex-direction: column;
    gap: 1px;
  }
  .as-item {
    position: relative;
    display: flex;
    align-items: center;
    width: calc(100% - 20px);
    min-height: 36px;
    padding: 0 12px;
    margin: 1px 10px;
    border-radius: 8px;
    border: none;
    background: transparent;
    color: rgba(203, 213, 225, 0.78);
    font-size: 13px;
    font-weight: 500;
    text-align: left;
    cursor: pointer;
    transition: background 0.18s ease, color 0.18s ease;
  }
  .as-item:hover {
    background: rgba(var(--as-accent), 0.08);
    color: #e2e8f0;
  }
  .as-item.active {
    background: rgba(var(--as-accent), 0.13);
    color: #f1f5f9;
    font-weight: 600;
  }
  .as-item.active::before {
    content: '';
    position: absolute;
    left: 0;
    top: 7px;
    bottom: 7px;
    width: 3px;
    border-radius: 0 4px 4px 0;
    background: rgb(var(--as-accent));
    box-shadow: 0 0 8px rgba(var(--as-accent), 0.45);
  }
  .as-child {
    min-height: 32px;
    padding-left: 43px;
    font-size: 12.5px;
  }
  .as-child.active {
    background: transparent;
    color: rgb(var(--as-accent));
  }
  .as-child.active::before { top: 9px; bottom: 9px; left: 30px; width: 2px; }
  .as-children {
    display: flex;
    flex-direction: column;
    gap: 1px;
    padding: 1px 0 4px;
  }
  .as-ic {
    width: 22px;
    height: 22px;
    margin-right: 9px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    color: rgba(148, 163, 184, 0.75);
  }
  .as-item:hover .as-ic,
  .as-item.active .as-ic { color: rgb(var(--as-accent)); }
  .as-lbl {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .as-badge {
    margin-left: 8px;
    min-width: 20px;
    height: 18px;
    padding: 0 6px;
    border-radius: 999px;
    display: inline-grid;
    place-items: center;
    background: rgba(var(--as-accent), 0.2);
    color: #e2e8f0;
    font-size: 0.68rem;
    font-weight: 700;
  }
  .as-badge.alert { background: #dc2626; color: #fff; }

  .as-main {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .as-main:focus { outline: none; }
  .as-bar {
    position: sticky;
    top: 0;
    z-index: 25;
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px 12px;
    min-height: 54px;
    padding: 8px 20px;
    background: rgba(11, 18, 32, 0.94);
    backdrop-filter: blur(16px);
    -webkit-backdrop-filter: blur(16px);
    border-bottom: 1px solid rgba(var(--as-accent), 0.2);
    box-shadow: 0 4px 20px rgba(0, 0, 0, 0.28);
    box-sizing: border-box;
  }
  .as-bar-left {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }
  .as-title {
    margin: 0;
    font-size: 1rem;
    font-weight: 700;
    color: #f8fafc;
    letter-spacing: -0.01em;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .as-tools {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    min-width: 0;
  }
  .as-menu-btn {
    width: 38px;
    height: 38px;
    flex-shrink: 0;
    border-radius: 10px;
    border: 1px solid rgba(var(--as-accent), 0.4);
    background: rgba(var(--as-accent), 0.12);
    color: #e2e8f0;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }

  /* Phones and narrow tablets: the menu slides in like the main Vibarr menu. */
  @media (max-width: 900px) {
    .as-shell {
      display: block;
      min-height: 0;
    }
    .as-rail { display: contents; }
    .as-menu {
      position: fixed;
      top: 0;
      left: 0;
      bottom: 0;
      z-index: 80;
      width: 272px;
      max-width: 82vw;
      height: 100dvh;
      max-height: none;
      padding-bottom: calc(14px + env(safe-area-inset-bottom, 0px));
      background: var(--sidebar-bg);
      border-right: 1px solid rgba(var(--as-accent), 0.18);
      transform: translateX(-105%);
      transition: transform 0.2s ease;
    }
    .as-menu.open {
      transform: translateX(0);
      box-shadow: 12px 0 36px rgba(0, 0, 0, 0.65);
    }
    .as-menu { padding-left: env(safe-area-inset-left, 0px); }
    .as-item { min-height: 44px; font-size: 14px; }
    .as-child { min-height: 40px; }
    .as-back { height: 40px; }
    .as-close, .as-menu-btn { width: 40px; height: 40px; }
    /* One row on phones: the title gives way (ellipsis) and the tools never wrap below it. */
    .as-bar {
      flex-wrap: nowrap;
      min-height: 56px;
      padding: 8px 12px;
    }
    .as-bar-left { flex: 1 1 auto; }
    .as-tools { flex-wrap: nowrap; flex-shrink: 1; min-width: 0; overflow-x: auto; scrollbar-width: none; }
    .as-tools::-webkit-scrollbar { display: none; }
  }
  /* Phone held sideways: keep the bar short so the page keeps most of the height. */
  @media (max-width: 900px) and (max-height: 500px) {
    .as-bar { min-height: 48px; padding-top: 4px; padding-bottom: 4px; }
    .as-item { min-height: 40px; }
  }
</style>
