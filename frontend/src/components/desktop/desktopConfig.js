// @ts-check

export const CUSTOM_WALLPAPER_STORAGE_KEY = 'vibarr_desktop_custom_wallpaper_v1';
export const MAX_CUSTOM_WALLPAPER_BYTES = 2.5 * 1024 * 1024;
const ALLOWED_IMAGE_MIMES = new Set(['image/png', 'image/jpeg', 'image/webp']);

/**
 * What Desktop Mode may say about the VPN: 'on', 'off', 'unchecked', or '' when none is set up.
 * The server only keeps the status up to date while the kill switch is on.
 *
 * @param {{ kill_switch_enabled?: boolean, status?: string, provider?: string } | null | undefined} vpn
 */
export function vpnPillState(vpn) {
  if (!vpn || (!vpn.provider && !vpn.kill_switch_enabled)) return '';
  if (!vpn.kill_switch_enabled || !vpn.status || vpn.status === 'unknown') return 'unchecked';
  return vpn.status === 'connected' ? 'on' : 'off';
}

export const DEFAULT_DESKTOP_WIDGETS = Object.freeze({
  clock: true,
  icons: true,
  search: true,
  continue_watching: true,
  watchers: true,
  notes: true,
  downloads: true,
  drives: true,
  pinned: true,
  upcoming: true,
  health: true,
});

export const DEFAULT_DESKTOP_PREFS = Object.freeze({
  wallpaper_mode: 'fanart', // fanart | gradient | solid | custom
  wallpaper_preset: 'obsidian-indigo',
  wallpaper_color: '#0b1220',
  wallpaper_blur: 10,
  wallpaper_dim: 58,
  auto_hide_dock: false,
  zen_mode: false,
  floating_windows: false,
  inactivity_lock_min: 5,
  widgets: { ...DEFAULT_DESKTOP_WIDGETS },
});

export const WALLPAPER_GRADIENTS = [
  {
    id: 'obsidian-indigo',
    label: 'Vibarr Obsidian',
    css: 'radial-gradient(circle at 18% 18%, rgba(99, 102, 241, 0.34), transparent 46%), radial-gradient(circle at 82% 24%, rgba(56, 189, 248, 0.24), transparent 44%), radial-gradient(circle at 50% 90%, rgba(16, 185, 129, 0.16), transparent 50%), linear-gradient(145deg, #070c18 0%, #0d152a 52%, #091020 100%)',
  },
  {
    id: 'indigo-nebula',
    label: 'Indigo Nebula',
    css: 'radial-gradient(circle at 25% 20%, rgba(129, 140, 248, 0.42), transparent 48%), radial-gradient(circle at 75% 75%, rgba(236, 72, 153, 0.22), transparent 46%), linear-gradient(135deg, #0a0f1f 0%, #151b38 55%, #0b1220 100%)',
  },
  {
    id: 'emerald-aurora',
    label: 'Emerald Aurora',
    css: 'radial-gradient(circle at 20% 80%, rgba(16, 185, 129, 0.28), transparent 48%), radial-gradient(circle at 80% 15%, rgba(56, 189, 248, 0.28), transparent 45%), linear-gradient(145deg, #061018 0%, #0c1f29 52%, #08121d 100%)',
  },
  {
    id: 'nord-slate',
    label: 'Nord Frost',
    css: 'radial-gradient(circle at 30% 15%, rgba(96, 165, 250, 0.28), transparent 48%), radial-gradient(circle at 80% 80%, rgba(99, 102, 241, 0.22), transparent 50%), linear-gradient(155deg, #0f172a 0%, #1e293b 55%, #0b1120 100%)',
  },
  {
    id: 'amber-dusk',
    label: 'Gold Dusk',
    css: 'radial-gradient(circle at 22% 20%, rgba(245, 158, 11, 0.22), transparent 46%), radial-gradient(circle at 78% 72%, rgba(99, 102, 241, 0.3), transparent 50%), linear-gradient(140deg, #0b101d 0%, #171a2d 50%, #090e1a 100%)',
  },
];

export const SOLID_SWATCHES = [
  { color: '#0b1220', label: 'Vibarr Midnight' },
  { color: '#0f172a', label: 'Deep Slate' },
  { color: '#090d16', label: 'Obsidian' },
  { color: '#000000', label: 'AMOLED Black' },
  { color: '#111827', label: 'Carbon' },
  { color: '#13162b', label: 'Royal Indigo' },
  { color: '#0c1b22', label: 'Deep Teal' },
];

export const PINNED_APP_PRESETS = [
  { label: 'Unraid / NAS', url: 'https://tower.local', icon: 'server' },
  { label: 'Home Assistant', url: 'http://homeassistant.local:8123', icon: 'home' },
  { label: 'Discord Web', url: 'https://discord.com/app', icon: 'chat' },
  { label: 'Teams Web', url: 'https://teams.microsoft.com', icon: 'chat' },
  { label: 'Router Admin', url: 'http://192.168.1.1', icon: 'shield' },
];

export const SNAP_PRESETS = [
  { id: 'hunt', label: 'Hunt', desc: 'Discover + Live Downloads', left: 'requests-discover', right: 'media-queue' },
  { id: 'curate', label: 'Curate', desc: 'Collections + Calendar', left: 'media-collection', right: 'media-calendar' },
  { id: 'ops', label: 'Ops', desc: 'Root Folders + Live Logs', left: 'config-folders', right: 'system-logs' },
];

/**
 * Normalize saved desktop_prefs into a complete object.
 * @param {Record<string, any> | null | undefined} raw
 */
export function normalizeDesktopPrefs(raw) {
  const s = raw && typeof raw === 'object' ? raw : {};
  /** @type {Record<string, boolean>} */
  const widgets = { ...DEFAULT_DESKTOP_WIDGETS };
  if (s.widgets && typeof s.widgets === 'object') {
    for (const k of Object.keys(DEFAULT_DESKTOP_WIDGETS)) {
      if (typeof s.widgets[k] === 'boolean') widgets[k] = s.widgets[k];
    }
  }
  const mode = ['fanart', 'gradient', 'solid', 'custom'].includes(s.wallpaper_mode) ? s.wallpaper_mode : 'fanart';
  const color = typeof s.wallpaper_color === 'string' && /^#[0-9a-fA-F]{6}$/.test(s.wallpaper_color)
    ? s.wallpaper_color
    : DEFAULT_DESKTOP_PREFS.wallpaper_color;
  const blur = Number.isFinite(Number(s.wallpaper_blur)) ? Math.min(24, Math.max(0, Math.round(Number(s.wallpaper_blur)))) : 10;
  const dim = Number.isFinite(Number(s.wallpaper_dim)) ? Math.min(90, Math.max(20, Math.round(Number(s.wallpaper_dim)))) : 58;
  const lockMin = Number.isFinite(Number(s.inactivity_lock_min))
    ? Math.min(120, Math.max(0, Math.round(Number(s.inactivity_lock_min))))
    : 5;
  return {
    wallpaper_mode: mode,
    wallpaper_preset: typeof s.wallpaper_preset === 'string' && s.wallpaper_preset ? s.wallpaper_preset : 'obsidian-indigo',
    wallpaper_color: color,
    wallpaper_blur: blur,
    wallpaper_dim: dim,
    auto_hide_dock: s.auto_hide_dock === true,
    zen_mode: s.zen_mode === true,
    floating_windows: s.floating_windows === true,
    inactivity_lock_min: lockMin,
    widgets,
  };
}

/**
 * Read a safe custom wallpaper raster data URL from browser storage.
 * Only PNG, JPEG, or WebP data URLs are accepted (never SVG).
 * @returns {string}
 */
export function loadCustomWallpaper() {
  try {
    const raw = localStorage.getItem(CUSTOM_WALLPAPER_STORAGE_KEY) || '';
    if (/^data:image\/(png|jpeg|webp);base64,[A-Za-z0-9+/=]+$/.test(raw)) return raw;
  } catch {}
  return '';
}

/**
 * Validate and store a custom uploaded wallpaper raster image in browser storage.
 * @param {File} file
 * @returns {Promise<{ ok: true, dataUrl: string } | { ok: false, error: string }>}
 */
export function saveCustomWallpaperFile(file) {
  return new Promise((resolve) => {
    if (!file) {
      resolve({ ok: false, error: 'Choose an image file first.' });
      return;
    }
    if (!ALLOWED_IMAGE_MIMES.has(file.type)) {
      resolve({ ok: false, error: 'Only PNG, JPEG, or WebP images are supported (SVG is blocked for security).' });
      return;
    }
    if (file.size > MAX_CUSTOM_WALLPAPER_BYTES) {
      resolve({ ok: false, error: 'Wallpaper image must be 2.5 MB or smaller.' });
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      const dataUrl = String(reader.result || '');
      if (!/^data:image\/(png|jpeg|webp);base64,[A-Za-z0-9+/=]+$/.test(dataUrl)) {
        resolve({ ok: false, error: 'Invalid image data.' });
        return;
      }
      try {
        localStorage.setItem(CUSTOM_WALLPAPER_STORAGE_KEY, dataUrl);
        resolve({ ok: true, dataUrl });
      } catch {
        resolve({ ok: false, error: 'Browser storage is full. Try a smaller image.' });
      }
    };
    reader.onerror = () => resolve({ ok: false, error: 'Could not read image file.' });
    reader.readAsDataURL(file);
  });
}

export function clearCustomWallpaper() {
  try { localStorage.removeItem(CUSTOM_WALLPAPER_STORAGE_KEY); } catch {}
}

/**
 * Validate an external http(s) URL before rendering or saving a pinned app.
 * @param {string} raw
 */
export function isSafeHttpUrl(raw) {
  if (typeof raw !== 'string') return false;
  const s = raw.trim();
  if (!s || s.length > 512 || /\s/.test(s)) return false;
  try {
    const u = new URL(s);
    return (u.protocol === 'http:' || u.protocol === 'https:') && Boolean(u.host) && !u.username && !u.password;
  } catch {
    return false;
  }
}

export const safeExternalUrl = isSafeHttpUrl;
