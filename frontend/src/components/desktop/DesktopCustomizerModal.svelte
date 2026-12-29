<script>
  import { t } from '../../lib/i18n.svelte.js';
  import {
    X, Palette, LayoutGrid, Globe, Lock, Upload, Trash2, Plus, ShieldCheck, Check,
  } from '@lucide/svelte';
  import {
    WALLPAPER_GRADIENTS, SOLID_SWATCHES, PINNED_APP_PRESETS,
    saveCustomWallpaperFile, clearCustomWallpaper, safeExternalUrl,
  } from './desktopConfig.js';

  let {
    open = false,
    initialTab = 'wallpaper', // 'wallpaper' | 'widgets' | 'pinned' | 'security'
    prefs = {},
    pinnedApps = [],
    customWallpaper = '',
    featureLocks = {},
    onClose,
    onSavePrefs,
    onSavePinnedApps,
    onCustomWallpaperChange,
    onLockNow,
  } = $props();

  let tab = $state('wallpaper');
  let uploadError = $state('');
  let pinnedError = $state('');
  let newLabel = $state('');
  let newUrl = $state('');
  let newIcon = $state('globe');

  $effect(() => {
    if (open) {
      tab = initialTab || 'wallpaper';
      uploadError = '';
      pinnedError = '';
    }
  });

  const widgetDefs = [
    { key: 'search', label: 'Quick Search Bar' },
    { key: 'watchers', label: 'Who is Watching Now' },
    { key: 'downloads', label: 'Live Downloads Queue' },
    { key: 'drives', label: 'Drives, Cloud & Storage Forecast' },
    { key: 'notes', label: 'Owner Sticky Notes' },
    { key: 'continue_watching', label: 'Continue Watching' },
    { key: 'pinned', label: 'Connected Apps & Pinned Shortcuts' },
    { key: 'health', label: 'Server Health & Quick Jump' },
  ];

  const iconChoices = ['globe', 'server', 'home', 'chat', 'film', 'tv', 'cloud', 'shield', 'harddrive', 'code', 'music', 'folder'];
  const lockOptions = [
    { value: 0, label: 'Off (Manual lock only)' },
    { value: 1, label: '1 minute' },
    { value: 5, label: '5 minutes (Default)' },
    { value: 10, label: '10 minutes' },
    { value: 15, label: '15 minutes' },
    { value: 30, label: '30 minutes' },
    { value: 60, label: '60 minutes' },
  ];

  function patchPrefs(partial) {
    onSavePrefs?.({ ...prefs, ...partial });
  }

  function toggleWidget(key) {
    const nextW = { ...(prefs.widgets || {}), [key]: !(prefs.widgets?.[key] !== false) };
    patchPrefs({ widgets: nextW });
  }

  async function onUploadFile(e) {
    const file = e.currentTarget.files?.[0];
    uploadError = '';
    if (!file) return;
    const res = await saveCustomWallpaperFile(file);
    if (!res.ok) {
      uploadError = t(res.error);
      return;
    }
    onCustomWallpaperChange?.(res.dataUrl);
    patchPrefs({ wallpaper_mode: 'custom' });
  }

  function removeCustomImage() {
    clearCustomWallpaper();
    onCustomWallpaperChange?.('');
    if (prefs.wallpaper_mode === 'custom') {
      patchPrefs({ wallpaper_mode: 'gradient' });
    }
  }

  function addPinnedApp(e) {
    e.preventDefault();
    pinnedError = '';
    const lbl = newLabel.trim();
    const u = newUrl.trim();
    if (!lbl || lbl.length > 40) {
      pinnedError = t('Enter a short label (1–40 characters).');
      return;
    }
    if (!safeExternalUrl(u)) {
      pinnedError = t('Enter a valid http:// or https:// URL without embedded credentials.');
      return;
    }
    if (pinnedApps.length >= 16) {
      pinnedError = t('You can pin at most 16 web apps.');
      return;
    }
    const id = 'pin-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 6);
    onSavePinnedApps?.([...pinnedApps, { id, label: lbl, url: u, icon: newIcon }]);
    newLabel = '';
    newUrl = '';
    newIcon = 'globe';
  }

  function applyPreset(preset) {
    newLabel = preset.label;
    newUrl = preset.url;
    newIcon = preset.icon;
  }

  function removePinned(id) {
    onSavePinnedApps?.(pinnedApps.filter((p) => p.id !== id));
  }
</script>

{#if open}
  <div class="dcm-overlay" role="dialog" aria-modal="true" aria-label={t('Customize Desktop Mode')}>
    <div class="dcm-modal">
      <header class="dcm-head">
        <div>
          <h2>{t('Customize Desktop')}</h2>
          <p>{t('Wallpapers, widgets, pinned web apps, and automatic screen lock.')}</p>
        </div>
        <button type="button" class="dcm-x" onclick={() => onClose?.()} aria-label={t('Close')}>
          <X size={16} />
        </button>
      </header>

      <nav class="dcm-tabs" aria-label={t('Desktop customization sections')}>
        <button type="button" class:active={tab === 'wallpaper'} onclick={() => { tab = 'wallpaper'; }}><Palette size={14} /> {t('Wallpaper')}</button>
        <button type="button" class:active={tab === 'widgets'} onclick={() => { tab = 'widgets'; }}><LayoutGrid size={14} /> {t('Widgets & Dock')}</button>
        <button type="button" class:active={tab === 'pinned'} onclick={() => { tab = 'pinned'; }}><Globe size={14} /> {t('Pinned Apps')}</button>
        <button type="button" class:active={tab === 'security'} onclick={() => { tab = 'security'; }}><Lock size={14} /> {t('Auto-Lock & Security')}</button>
      </nav>

      <div class="dcm-body">
        {#if tab === 'wallpaper'}
          <div class="dcm-sec">
            <p class="dcm-kicker">{t('BACKGROUND MODE')}</p>
            <div class="dcm-mode-row">
              {#each [
                { id: 'fanart', label: 'Cinema Fanart' },
                { id: 'gradient', label: 'Vibarr Gradients' },
                { id: 'solid', label: 'Solid Color' },
                { id: 'custom', label: 'Custom Image' },
              ] as m (m.id)}
                <button
                  type="button"
                  class="dcm-seg-btn"
                  class:active={prefs.wallpaper_mode === m.id}
                  onclick={() => patchPrefs({ wallpaper_mode: m.id })}
                >{t(m.label)}</button>
              {/each}
            </div>
          </div>

          {#if prefs.wallpaper_mode === 'gradient'}
            <div class="dcm-sec">
              <p class="dcm-kicker">{t('VIBARR PRESETS')}</p>
              <div class="dcm-grad-grid">
                {#each WALLPAPER_GRADIENTS as g (g.id)}
                  <button
                    type="button"
                    class="dcm-grad-card"
                    class:active={prefs.wallpaper_preset === g.id}
                    onclick={() => patchPrefs({ wallpaper_mode: 'gradient', wallpaper_preset: g.id })}
                  >
                    <span class="dcm-grad-preview" style="background: {g.css};"></span>
                    <span>{t(g.label)}</span>
                  </button>
                {/each}
              </div>
            </div>
          {:else if prefs.wallpaper_mode === 'solid'}
            <div class="dcm-sec">
              <p class="dcm-kicker">{t('SOLID COLOR')}</p>
              <div class="dcm-swatches">
                {#each SOLID_SWATCHES as sw (sw.color)}
                  <button
                    type="button"
                    class="dcm-swatch"
                    class:active={prefs.wallpaper_color?.toLowerCase() === sw.color.toLowerCase()}
                    style="background: {sw.color};"
                    title={sw.label}
                    aria-label={sw.label}
                    onclick={() => patchPrefs({ wallpaper_mode: 'solid', wallpaper_color: sw.color })}
                  >
                    {#if prefs.wallpaper_color?.toLowerCase() === sw.color.toLowerCase()}<Check size={13} />{/if}
                  </button>
                {/each}
                <label class="dcm-color-pick">
                  <span>{t('Custom Hex')}</span>
                  <input
                    id="desktop-wallpaper-hex"
                    name="desktop_wallpaper_hex"
                    type="color"
                    value={prefs.wallpaper_color || '#0b1220'}
                    onchange={(e) => patchPrefs({ wallpaper_mode: 'solid', wallpaper_color: e.currentTarget.value })}
                  />
                </label>
              </div>
            </div>
          {:else if prefs.wallpaper_mode === 'custom'}
            <div class="dcm-sec">
              <p class="dcm-kicker">{t('UPLOAD CUSTOM BACKGROUND (PNG, JPEG, OR WEBP)')}</p>
              <div class="dcm-upload-row">
                <label class="dcm-upload-btn" for="desktop-custom-wallpaper-file">
                  <Upload size={14} /> {t('Choose Image (max 2.5 MB)')}
                </label>
                <input
                  id="desktop-custom-wallpaper-file"
                  name="desktop_custom_wallpaper_file"
                  type="file"
                  accept="image/png,image/jpeg,image/webp"
                  class="dcm-hidden-file"
                  onchange={onUploadFile}
                />
                {#if customWallpaper}
                  <button type="button" class="dcm-danger-btn" onclick={removeCustomImage}>
                    <Trash2 size={13} /> {t('Remove')}
                  </button>
                {/if}
              </div>
              {#if uploadError}<p class="dcm-err">{uploadError}</p>{/if}
            </div>
          {/if}

          <div class="dcm-sliders">
            <label class="dcm-slider-row" for="desktop-blur-range">
              <span>{t('Background Blur')}: <strong class="tnum">{prefs.wallpaper_blur ?? 10}px</strong></span>
              <input
                id="desktop-blur-range"
                name="desktop_blur_range"
                type="range"
                min="0"
                max="24"
                value={prefs.wallpaper_blur ?? 10}
                onchange={(e) => patchPrefs({ wallpaper_blur: Number(e.currentTarget.value) })}
              />
            </label>
            <label class="dcm-slider-row" for="desktop-dim-range">
              <span>{t('Backdrop Dimming')}: <strong class="tnum">{prefs.wallpaper_dim ?? 58}%</strong></span>
              <input
                id="desktop-dim-range"
                name="desktop_dim_range"
                type="range"
                min="20"
                max="90"
                value={prefs.wallpaper_dim ?? 58}
                onchange={(e) => patchPrefs({ wallpaper_dim: Number(e.currentTarget.value) })}
              />
            </label>
          </div>

        {:else if tab === 'widgets'}
          <div class="dcm-sec">
            <p class="dcm-kicker">{t('DESKTOP HOME WIDGETS')}</p>
            <div class="dcm-toggle-grid">
              {#each widgetDefs as w (w.key)}
                <label class="dcm-check-row" for={`desktop-widget-${w.key}`}>
                  <input
                    id={`desktop-widget-${w.key}`}
                    name={`desktop_widget_${w.key}`}
                    type="checkbox"
                    checked={prefs.widgets?.[w.key] !== false}
                    onchange={() => toggleWidget(w.key)}
                  />
                  <span>{t(w.label)}</span>
                </label>
              {/each}
            </div>
          </div>

          <div class="dcm-sec">
            <p class="dcm-kicker">{t('DOCK & AMBIENT MODE')}</p>
            <div class="dcm-toggle-grid">
              <label class="dcm-check-row" for="desktop-auto-hide-dock">
                <input
                  id="desktop-auto-hide-dock"
                  name="desktop_auto_hide_dock"
                  type="checkbox"
                  checked={prefs.auto_hide_dock === true}
                  onchange={(e) => patchPrefs({ auto_hide_dock: e.currentTarget.checked })}
                />
                <span>{t('Auto-hide floating dock until hover')}</span>
              </label>
              <label class="dcm-check-row" for="desktop-zen-mode">
                <input
                  id="desktop-zen-mode"
                  name="desktop_zen_mode"
                  type="checkbox"
                  checked={prefs.zen_mode === true}
                  onchange={(e) => patchPrefs({ zen_mode: e.currentTarget.checked })}
                />
                <span>{t('Zen Mode (hide desktop widgets)')}</span>
              </label>
            </div>
          </div>

        {:else if tab === 'pinned'}
          {#if featureLocks?.disable_pinned_apps}
            <p class="dcm-warn-box">{t('Pinned Web Apps are disabled by server environment flag (VIBARR_DISABLE_PINNED_APPS=ON).')}</p>
          {:else}
            <div class="dcm-sec">
              <p class="dcm-kicker">{t('QUICK PRESETS')}</p>
              <div class="dcm-preset-row">
                {#each PINNED_APP_PRESETS as pr (pr.label)}
                  <button type="button" class="dcm-preset-chip" onclick={() => applyPreset(pr)}>
                    <Plus size={11} /> {pr.label}
                  </button>
                {/each}
              </div>
            </div>

            <form class="dcm-pin-form" onsubmit={addPinnedApp}>
              <input id="desktop-pin-label" name="desktop_pin_label" type="text" maxlength="40" bind:value={newLabel} placeholder={t('App label (e.g. Home NAS)')} />
              <input id="desktop-pin-url" name="desktop_pin_url" type="url" maxlength="512" bind:value={newUrl} placeholder="https://…" />
              <select id="desktop-pin-icon" name="desktop_pin_icon" bind:value={newIcon}>
                {#each iconChoices as ic (ic)}
                  <option value={ic}>{ic}</option>
                {/each}
              </select>
              <button type="submit" class="dcm-primary-btn"><Plus size={14} /> {t('Pin')}</button>
            </form>
            {#if pinnedError}<p class="dcm-err">{pinnedError}</p>{/if}

            <div class="dcm-pin-list">
              {#each pinnedApps as p (p.id)}
                <div class="dcm-pin-row">
                  <div>
                    <strong>{p.label}</strong>
                    <code>{p.url}</code>
                  </div>
                  <button type="button" class="dcm-danger-btn" onclick={() => removePinned(p.id)} aria-label={t('Remove')}>
                    <Trash2 size={13} />
                  </button>
                </div>
              {:else}
                <p class="dcm-muted">{t('No pinned web apps yet.')}</p>
              {/each}
            </div>
          {/if}

        {:else if tab === 'security'}
          <div class="dcm-sec">
            <p class="dcm-kicker">{t('AUTOMATIC INACTIVITY SCREEN LOCK')}</p>
            <p class="dcm-muted">{t('Desktop Mode automatically locks after inactivity and requires your owner password to resume.')}</p>
            <div class="dcm-lock-row">
              <select
                id="desktop-inactivity-lock"
                name="desktop_inactivity_lock"
                value={String(prefs.inactivity_lock_min ?? 5)}
                onchange={(e) => patchPrefs({ inactivity_lock_min: Number(e.currentTarget.value) })}
              >
                {#each lockOptions as opt (opt.value)}
                  <option value={String(opt.value)}>{t(opt.label)}</option>
                {/each}
              </select>
              <button type="button" class="dcm-primary-btn" onclick={() => { onClose?.(); onLockNow?.(); }}>
                <Lock size={14} /> {t('Lock Now')}
              </button>
            </div>
          </div>

          <div class="dcm-sec">
            <p class="dcm-kicker">{t('DOCKER / SERVER FEATURE LOCKS (ON / OFF)')}</p>
            <p class="dcm-muted">{t('Administrators can permanently disable optional surfaces with simple environment variables (ON or OFF, case-insensitive):')}</p>
            <div class="dcm-env-list">
              <code>VIBARR_DISABLE_DESKTOP=ON</code>
              <code>VIBARR_DISABLE_PINNED_APPS=ON</code>
              <code>VIBARR_DISABLE_CLOUD_DRIVES=ON</code>
              <code>VIBARR_DISABLE_MCP=ON</code>
              <code>VIBARR_DISABLE_IPTV=ON</code>
              <code>VIBARR_DISABLE_EXCHANGE=ON</code>
            </div>
            <div class="dcm-sec-note">
              <ShieldCheck size={14} />
              <span>{t('Desktop Mode is strictly Owner-only on desktop screens and never exposed to household members or child-safe accounts.')}</span>
            </div>
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .dcm-overlay {
    position: fixed;
    inset: 0;
    z-index: 120;
    background: rgba(3, 7, 18, 0.72);
    backdrop-filter: blur(12px);
    display: grid;
    place-items: center;
    padding: 20px;
  }
  .dcm-modal {
    width: min(680px, 100%);
    max-height: 86vh;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    border-radius: 18px;
    background: rgba(11, 18, 34, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 28px 80px rgba(0, 0, 0, 0.7);
  }
  .dcm-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    padding: 18px 20px 12px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .dcm-head h2 { margin: 0; font-size: 1.08rem; color: #f8fafc; }
  .dcm-head p { margin: 3px 0 0; font-size: 0.8rem; color: #94a3b8; }
  .dcm-x {
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1;
    width: 30px;
    height: 30px;
    border-radius: 8px;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .dcm-tabs {
    display: flex;
    gap: 6px;
    padding: 10px 20px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.12);
    flex-wrap: wrap;
  }
  .dcm-tabs button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 7px 11px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    font-size: 0.78rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dcm-tabs button.active {
    border-color: rgba(129, 140, 248, 0.6);
    background: rgba(99, 102, 241, 0.24);
    color: #fff;
  }
  .dcm-body {
    padding: 18px 20px 22px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .dcm-sec { display: flex; flex-direction: column; gap: 9px; }
  .dcm-kicker {
    margin: 0;
    font-size: 0.68rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    color: #a5b4fc;
  }
  .dcm-muted { margin: 0; font-size: 0.8rem; color: #94a3b8; line-height: 1.45; }
  .dcm-mode-row { display: grid; grid-template-columns: repeat(4, 1fr); gap: 8px; }
  .dcm-seg-btn {
    padding: 8px 10px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.72);
    color: #cbd5e1;
    font-size: 0.78rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dcm-seg-btn.active {
    border-color: rgba(129, 140, 248, 0.65);
    background: rgba(99, 102, 241, 0.26);
    color: #fff;
  }
  .dcm-grad-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(110px, 1fr)); gap: 9px; }
  .dcm-grad-card {
    padding: 6px;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(15, 23, 42, 0.7);
    color: #e2e8f0;
    font-size: 0.74rem;
    font-weight: 600;
    display: flex;
    flex-direction: column;
    gap: 6px;
    cursor: pointer;
  }
  .dcm-grad-card.active { border-color: #818cf8; box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.35); }
  .dcm-grad-preview { height: 48px; border-radius: 7px; display: block; }
  .dcm-swatches { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
  .dcm-swatch {
    width: 34px;
    height: 34px;
    border-radius: 9px;
    border: 2px solid rgba(255, 255, 255, 0.16);
    color: #fff;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .dcm-swatch.active { border-color: #818cf8; }
  .dcm-color-pick {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 4px 10px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.7);
    color: #cbd5e1;
    font-size: 0.76rem;
  }
  .dcm-upload-row { display: flex; align-items: center; gap: 10px; }
  .dcm-upload-btn {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 9px 14px;
    border-radius: 10px;
    background: linear-gradient(135deg, #6366f1, #38bdf8);
    color: #fff;
    font-size: 0.8rem;
    font-weight: 700;
    cursor: pointer;
  }
  .dcm-hidden-file { position: absolute; width: 1px; height: 1px; opacity: 0; pointer-events: none; }
  .dcm-sliders { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
  .dcm-slider-row {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 0.78rem;
    color: #cbd5e1;
  }
  .dcm-toggle-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 8px; }
  .dcm-check-row {
    display: flex;
    align-items: center;
    gap: 9px;
    padding: 9px 11px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.68);
    border: 1px solid rgba(148, 163, 184, 0.16);
    color: #e2e8f0;
    font-size: 0.8rem;
    cursor: pointer;
  }
  .dcm-preset-row { display: flex; flex-wrap: wrap; gap: 6px; }
  .dcm-preset-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 5px 9px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.3);
    background: rgba(99, 102, 241, 0.14);
    color: #c7d2fe;
    font-size: 0.74rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dcm-pin-form {
    display: grid;
    grid-template-columns: 1fr 1.4fr 110px auto;
    gap: 8px;
  }
  .dcm-pin-form input, .dcm-pin-form select, .dcm-lock-row select {
    padding: 8px 10px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.82);
    color: #f8fafc;
    font-size: 0.8rem;
  }
  .dcm-primary-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 8px 13px;
    border-radius: 9px;
    border: none;
    background: linear-gradient(135deg, #6366f1, #38bdf8);
    color: #fff;
    font-size: 0.8rem;
    font-weight: 700;
    cursor: pointer;
  }
  .dcm-danger-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 7px 10px;
    border-radius: 8px;
    border: 1px solid rgba(244, 63, 94, 0.35);
    background: rgba(244, 63, 94, 0.14);
    color: #fda4af;
    font-size: 0.76rem;
    cursor: pointer;
  }
  .dcm-pin-list { display: flex; flex-direction: column; gap: 7px; }
  .dcm-pin-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 9px 11px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.68);
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .dcm-pin-row strong { display: block; font-size: 0.82rem; color: #f1f5f9; }
  .dcm-pin-row code { font-size: 0.72rem; color: #94a3b8; }
  .dcm-lock-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .dcm-env-list {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: 6px;
  }
  .dcm-env-list code {
    padding: 6px 9px;
    border-radius: 7px;
    background: rgba(15, 23, 42, 0.85);
    border: 1px solid rgba(129, 140, 248, 0.22);
    color: #a5b4fc;
    font-size: 0.73rem;
  }
  .dcm-sec-note {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    padding: 10px 12px;
    border-radius: 10px;
    background: rgba(16, 185, 129, 0.12);
    border: 1px solid rgba(52, 211, 153, 0.3);
    color: #a7f3d0;
    font-size: 0.76rem;
    line-height: 1.4;
  }
  .dcm-warn-box {
    margin: 0;
    padding: 11px 12px;
    border-radius: 10px;
    background: rgba(245, 158, 11, 0.14);
    border: 1px solid rgba(251, 191, 36, 0.36);
    color: #fde68a;
    font-size: 0.8rem;
  }
  .dcm-err { margin: 0; color: #fda4af; font-size: 0.78rem; }
</style>
