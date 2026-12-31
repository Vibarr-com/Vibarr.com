// @ts-check
import { apiGet, apiPost, apiErrorMessage, ApiError } from '../api/client.js';
import { readSetupStep } from '../setupProgress.js';
import { downloaderReadiness } from '../setupReadiness.js';

/**
 * @typedef {{
 *   hosting_mode: 'personal' | 'household', media_scope: 'both' | 'movies' | 'tv' | 'none',
 *   delivery_mode: 'both' | 'ondemand' | 'download',
 *   server_announcement: string, support_link_url: string,
 *   support_link_label: string, download_mode: string, download_mode_source: string, torrents_enabled: boolean,
 *   usenet_enabled: boolean, stack_mode: string, downloader_mode: string, module_requests: boolean,
 *   requests_for_members: boolean, module_media_convert: boolean, module_sports_creators: boolean,
 *   module_web_player: boolean, module_iptv: boolean, module_queue_guard: boolean, module_creators: boolean,
 *   module_sports: boolean, module_cleanup: boolean, player_auto_fullscreen: boolean,
 *   ui_shell_mode: 'classic' | 'desktop', desktop_locked_off: boolean, owner_reset_file_enabled: boolean, setup_completed: boolean,
 *   desktop_pinned_apps: any[], desktop_prefs: Record<string, any>, desktop_notes: string,
 *   feature_locks: Record<string, boolean>,
 * }} WorkspaceProfile
 */

/** @type {Readonly<WorkspaceProfile>} */
export const DEFAULT_WORKSPACE_PROFILE = Object.freeze({
  hosting_mode: 'personal',
  media_scope: 'both',
  delivery_mode: 'both',
  server_announcement: '',
  support_link_url: '',
  support_link_label: '',
  download_mode: 'usenet',
  download_mode_source: 'default',
  torrents_enabled: false,
  usenet_enabled: true,
  stack_mode: 'vibarr',
  downloader_mode: 'builtin',
  module_requests: true,
  requests_for_members: false,
  module_media_convert: false,
  module_sports_creators: false,
  module_web_player: true,
  module_iptv: false,
  module_queue_guard: true,
  module_creators: false,
  module_sports: false,
  module_cleanup: false,
  player_auto_fullscreen: true,
  ui_shell_mode: 'classic',
  desktop_locked_off: false,
  owner_reset_file_enabled: false,
  setup_completed: false,
  desktop_pinned_apps: [],
  desktop_prefs: {},
  desktop_notes: '',
  feature_locks: {},
});


// Older releases saved standalone / bridge / companion; map them to current stack modes.
const LEGACY_STACK_MODES = /** @type {Record<string, string>} */ ({ standalone: 'vibarr', bridge: 'mixed', companion: 'apps_only' });

const str = (/** @type {unknown} */ v) => (typeof v === 'string' ? v : '');

/**
 * Turn saved settings into the flags the shell uses to decide which pages and sections exist.
 *
 * @param {Record<string, any>} s
 * @returns {WorkspaceProfile}
 */
export function normalizeWorkspaceSettings(s) {
  const dm = s.download_mode || 'usenet';
  const stack = LEGACY_STACK_MODES[s.stack_mode] || s.stack_mode || 'vibarr';
  const bool = (/** @type {string} */ key, /** @type {boolean} */ fallback) => (typeof s[key] === 'boolean' ? s[key] : fallback);
  const rawScope = typeof s.media_scope === 'string' ? s.media_scope.toLowerCase() : 'both';
  /** @type {'both' | 'movies' | 'tv' | 'none'} */
  const mediaScope = rawScope === 'movies' || rawScope === 'tv' || rawScope === 'none' ? rawScope : 'both';
  const rawDelivery = typeof s.delivery_mode === 'string' ? s.delivery_mode.toLowerCase() : 'both';
  /** @type {'both' | 'ondemand' | 'download'} */
  const deliveryMode = rawDelivery === 'ondemand' || rawDelivery === 'download' ? rawDelivery : 'both';
  return {
    hosting_mode: s.hosting_mode === 'household' || s.requests_for_members === true ? 'household' : 'personal',
    media_scope: mediaScope,
    delivery_mode: deliveryMode,
    server_announcement: str(s.server_announcement),
    support_link_url: str(s.support_link_url),
    support_link_label: str(s.support_link_label),
    download_mode: dm,
    download_mode_source: s.download_mode_source || 'default',
    torrents_enabled: s.torrents_enabled ?? (dm === 'torrent' || dm === 'both'),
    usenet_enabled: s.usenet_enabled ?? (dm === 'usenet' || dm === 'both'),
    stack_mode: stack,
    downloader_mode: s.downloader_mode || (dm === 'torrent' ? 'external' : 'builtin'),
    module_requests: s.module_requests !== false,
    requests_for_members: s.requests_for_members === true,
    module_media_convert: s.module_media_convert === true,
    module_sports_creators: s.module_sports_creators === true,
    module_web_player: s.module_web_player !== false,
    module_iptv: s.module_iptv === true,
    // Queue Guard defaults on except in 3rd-Party Apps Only; split flags fall back to the combined one.
    module_queue_guard: bool('module_queue_guard', stack !== 'apps_only'),
    module_creators: bool('module_creators', s.module_sports_creators === true),
    module_sports: bool('module_sports', s.module_sports_creators === true),
    module_cleanup: s.module_cleanup === true,
    player_auto_fullscreen: s.player_auto_fullscreen !== false,
    ui_shell_mode: s.ui_shell_mode === 'desktop' ? 'desktop' : 'classic',
    desktop_locked_off: s.desktop_locked_off === true,
    owner_reset_file_enabled: s.owner_reset_file_enabled === true,
    setup_completed: s.setup_completed === true,
    desktop_pinned_apps: Array.isArray(s.desktop_pinned_apps) ? s.desktop_pinned_apps : [],
    desktop_prefs: s.desktop_prefs && typeof s.desktop_prefs === 'object' ? s.desktop_prefs : {},
    desktop_notes: str(s.desktop_notes),
    feature_locks: s.feature_locks && typeof s.feature_locks === 'object' ? s.feature_locks : {},
  };
}

const REQUEST_ROUTES = [
  'requests-discover', 'requests-tv', 'requests-movies', 'requests-smarthunt', 'requests-smarthunt-config',
  'requests-personal-blacklist', 'requests-global-blacklist', 'requests-queue',
  'requests-users', 'requests-options',
];
const APPS_ONLY_HIDDEN = [
  'media-collection', 'media-tv', 'media-import', 'config-indexers', 'config-clients', 'config-folders', 'config-profiles',
];

/**
 * Pages switched off by the workspace profile for this role.
 *
 * @param {WorkspaceProfile} p
 * @param {string | undefined} role
 * @returns {Set<string>}
 */
export function computeHiddenRoutes(p, role) {
  /** @type {string[]} */
  const h = [];
  const scope = p.media_scope || 'both';
  if (scope === 'none') {
    h.push(
      ...REQUEST_ROUTES,
      'media-collection', 'media-tv', 'media-queue', 'media-history',
      'media-blocklist', 'media-logs', 'media-import', 'media-calendar',
      'config-indexers', 'config-clients', 'config-profiles', 'config-migration',
      'guard-stalled', 'guard-malware', 'guard-seeding',
    );
  } else {
    if (!p.module_requests) h.push(...REQUEST_ROUTES);
    else if (!p.requests_for_members && role === 'owner') h.push('requests-queue', 'requests-users', 'requests-global-blacklist');
    if (scope === 'movies') h.push('media-tv', 'requests-tv');
    if (scope === 'tv') h.push('requests-movies');
  }
  if (!p.module_media_convert) h.push('convert-queue', 'convert-gpus');
  if (!p.module_sports) h.push('media-events');
  if (!p.module_creators) h.push('media-channels');
  if (!p.module_queue_guard) h.push('guard-stalled', 'guard-malware', 'guard-seeding');
  if (!p.module_cleanup) h.push('guard-storage');
  if (!p.module_web_player) h.push('media-player');
  if (!p.module_iptv) h.push('media-iptv');
  if (p.stack_mode === 'apps_only') h.push(...APPS_ONLY_HIDDEN);
  if (!p.torrents_enabled) h.push('guard-seeding');
  return new Set(h);
}

/**
 * The setup step an owner must finish before Request / + Library buttons work, or null when ready.
 *
 * @param {{ role?: string, profile: WorkspaceProfile, externalApps?: any[], indexers?: any[], downloadClients?: any[], summary?: any }} ctx
 * @returns {{ route: string, label: string, hint: string } | null}
 */
export function setupActionFor({ role, profile, externalApps = [], indexers = [], downloadClients = [], summary = null }) {
  if (role !== 'owner') return null;
  if (profile?.media_scope === 'none') return null;
  const mode = profile?.stack_mode || 'vibarr';
  const hasApp = externalApps.some((a) => {
    const kind = (a.app_type || '').toLowerCase();
    return kind === 'radarr' || kind === 'sonarr';
  });
  const hasIndexer = indexers.length > 0 || (summary?.ops?.indexers?.total ?? 0) > 0;
  const hasClient = downloaderReadiness({ ops: summary?.ops, downloadClients }).any;

  if (mode === 'apps_only') {
    if (hasApp) return null;
    return {
      route: 'config-migration',
      label: 'Connect Radarr / Sonarr',
      hint: 'Connect Radarr or Sonarr first before requesting or adding titles to your library.',
    };
  }
  if (mode === 'mixed' && hasApp) return null;
  if (!hasIndexer) {
    return {
      route: 'config-indexers',
      label: 'Set Up Indexers',
      hint: 'Connect at least one indexer and download client first before requesting or adding titles.',
    };
  }
  if (!hasClient) {
    const useBuiltIn = (profile?.downloader_mode || 'builtin') !== 'external' && profile?.usenet_enabled !== false;
    return {
      route: 'config-clients',
      label: useBuiltIn ? 'Add Usenet Provider' : 'Add Downloader',
      hint: useBuiltIn
        ? 'Add your Usenet provider login to Vibarr’s Built-In Downloader before adding titles.'
        : 'Connect a download client before adding titles to your library.',
    };
  }
  return null;
}

/** Sign-in state, the signed-in user and the workspace profile that shapes the shell. */
export class Session {
  loading = $state(true);
  setupRequired = $state(false);
  setupTokenRequired = $state(false);
  /** The setup token from the link Vibarr printed or opened at its first start. */
  linkedSetupToken = '';
  desktopDisabledByEnv = $state(false);
  setupResumeStep = $state(0);
  authenticated = $state(false);
  authMode = $state('login');
  bypassActive = $state(false);
  noAuthActive = $state(false);
  forceLoginScreen = $state(false);
  devResetEnabled = $state(false);
  /** @type {any} */
  user = $state(null);
  /** @type {WorkspaceProfile} */
  profile = $state({ ...DEFAULT_WORKSPACE_PROFILE });
  showSmartHuntHome = $state(true);
  /** Plain flag: optional-module pages are only judged once saved settings have arrived. */
  profileLoaded = false;
  /** Plain flag: a sign-out the server never received. */
  signOutPending = false;
  /** @type {Promise<boolean> | null} */
  #signingOut = null;

  role = $derived(this.user?.role);
  isOwner = $derived(this.user?.role === 'owner');
  /** The lock signs the cookie session out, so it only holds when nothing else signs this browser in again. */
  desktopLockAllowed = $derived(
    !['local_bypass', 'no_auth', 'proxy_auth'].includes(this.authMode)
    && (!this.user?.auth_method || this.user.auth_method === 'session'),
  );
  hiddenRoutes = $derived(computeHiddenRoutes(this.profile, this.user?.role));

  /** @param {Record<string, any> | null | undefined} saved */
  applySettings(saved) {
    if (!saved) return;
    this.profileLoaded = true;
    if (typeof saved.auth_mode === 'string' && saved.auth_mode) {
      this.authMode = saved.auth_mode;
    }
    this.showSmartHuntHome = saved.show_smart_hunt_home !== false;
    this.profile = normalizeWorkspaceSettings(saved);
  }

  /** Read the sign-in status; returns true when a user is signed in. */
  async fetchStatus() {
    /** @type {any} */
    let data = null;
    // A lost or gateway-failed status read is retried, so a signed-in user is not sent to the sign-in screen.
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        data = await apiGet('/api/v1/auth/status');
        break;
      } catch (err) {
        if (err instanceof ApiError && err.status < 500) {
          data = err.body;
          break;
        }
        if (attempt < 2) await new Promise((resolve) => setTimeout(resolve, 700 * (attempt + 1)));
      }
    }
    data = data || {};
    this.setupRequired = Boolean(data.setup_required);
    this.setupTokenRequired = Boolean(data.setup_token_required);
    this.desktopDisabledByEnv = Boolean(data.desktop_disabled_by_env);
    this.authenticated = Boolean(data.authenticated);
    this.authMode = typeof data.auth_mode === 'string' && data.auth_mode ? data.auth_mode : 'login';
    this.bypassActive = Boolean(data.bypass_active);
    this.noAuthActive = Boolean(data.no_auth_active);
    if (!this.bypassActive) this.forceLoginScreen = false;
    this.user = data.user ?? null;
    this.setupResumeStep = this.authenticated && this.user?.role === 'owner' ? readSetupStep() : 0;
    this.devResetEnabled = Boolean(data.dev_reset_enabled);
    return this.authenticated;
  }

  /**
   * @param {{ username: string, password: string, totp_code: string }} creds
   * @returns {Promise<{ ok: boolean, requires2FA?: boolean, error?: string, recoveredWithKey?: boolean }>}
   */
  async login(creds) {
    try {
      if (this.signOutPending) await this.logout();
      const data = await apiPost('/api/v1/auth/login', creds);
      return { ok: true, recoveredWithKey: Boolean(data?.recovered_with_key) };
    } catch (err) {
      const body = err instanceof ApiError ? err.body || {} : {};
      return {
        ok: false,
        requires2FA: Boolean(body.requires_2fa || body.code === 'totp_required'),
        error: err instanceof ApiError ? apiErrorMessage(err, 'Invalid credentials') : 'Cannot reach the Vibarr server.',
      };
    }
  }

  /** @returns {Promise<{ ok: boolean, error?: string }>} */
  async devReset() {
    try {
      await apiPost('/api/v1/auth/dev-reset');
      return { ok: true };
    } catch (err) {
      return { ok: false, error: apiErrorMessage(err, 'Reset failed') };
    }
  }

  /**
   * End the session on the server. Resolves false when the server did not answer: the session may still be
   * open there, so the sign-out stays pending and is sent again.
   *
   * @returns {Promise<boolean>}
   */
  logout() {
    this.#signingOut ||= apiPost('/api/v1/auth/logout')
      .then(() => true, (err) => err instanceof ApiError && err.status < 500)
      .then((ended) => {
        this.signOutPending = !ended;
        this.#signingOut = null;
        return ended;
      });
    return this.#signingOut;
  }
}

export const session = new Session();
