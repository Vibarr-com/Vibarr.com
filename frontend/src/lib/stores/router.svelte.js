// @ts-check
import {
  Search, FolderOpen, Scale, ArrowLeftRight, CalendarClock, ShieldCheck, Recycle,
  Bell, Users, Lock, KeyRound, Stethoscope, DatabaseBackup, Terminal, History,
} from '@lucide/svelte';
import { session as defaultSession } from './workspace.svelte.js';
import { confirmLeave } from '../unsavedGuard.js';

/** @typedef {import('./workspace.svelte.js').WorkspaceProfile} WorkspaceProfile */

export const ROUTE_TITLES = /** @type {Record<string, string>} */ ({
  'home': 'Home',
  'requests-discover': 'Discover',
  'requests-tv': 'TV Shows',
  'requests-movies': 'Movies',
  'requests-smarthunt': 'Smart Hunt',
  'requests-smarthunt-config': 'Smart Hunt Configuration',
  'requests-personal-blacklist': 'My Hidden Titles',
  'requests-global-blacklist': 'Hidden for Everyone',
  'requests-queue': 'Requests',
  'requests-users': 'Household Users',
  'requests-notifications': 'Notifications & Webhooks',
  'requests-options': 'Request Options',
  'media-collection': 'Library',
  'media-events': 'Sports & Events',
  'media-channels': 'Creator Channels',
  'media-tv': 'TV Shows',
  'media-player': 'Watch',
  'media-iptv': 'Live TV (IPTV)',
  'media-calendar': 'Release Calendar',
  'media-queue': 'Download Queue',
  'media-blocklist': 'Release Blocklist',
  'media-history': 'Activity History',
  'media-logs': 'Event Log',
  'config-indexers': 'Indexers',
  'config-folders': 'Root Folders & Paths',
  'media-import': 'Import Media',
  'config-profiles': 'Quality Profiles',
  'media-convert': 'Verify & Convert (GPU)',
  'guard-stalled': 'Queue Guard · Stalled & Swap',
  'guard-malware': 'Queue Guard · Malware Shield',
  'guard-seeding': 'Queue Guard · Seeding Cleanup',
  'guard-storage': 'Storage Cleanup',
  'convert-queue': 'Media Convert · Convert & Queue',
  'convert-gpus': 'Media Convert · GPU & Workers',
  'system-general': 'General Settings',
  'system-doctor': 'System Doctor',
  'system-scheduling': 'Scheduling',
  'config-migration': '3rd-Party Apps',
  'system-mcp': 'AI / MCP & Keys',
  'system-backups': 'Backup / Restore',
  'system-logs': 'Live Logs Console',
  'system-security': '2FA & Privacy',
});

export const OWNER_ONLY_ROUTES = new Set([
  'requests-users', 'requests-notifications', 'requests-options', 'requests-global-blacklist',
  'media-collection', 'media-tv', 'media-events', 'media-channels', 'media-calendar',
  'media-queue', 'media-blocklist', 'media-logs', 'config-profiles',
  'media-history', 'config-indexers', 'config-folders', 'media-import', 'media-convert',
  'guard-stalled', 'guard-malware', 'guard-seeding', 'guard-storage',
  'convert-queue', 'convert-gpus',
  'system-general', 'system-doctor', 'system-scheduling', 'config-migration', 'system-mcp', 'system-backups', 'system-logs',
]);

// Older bookmarks and internal links keep working after configuration pages moved.
export const LEGACY_ROUTE_ALIASES = /** @type {Record<string, string>} */ ({
  'media-indexers': 'config-indexers',
  'media-clients': 'media-queue?tab=settings',
  'media-roots': 'config-folders',
  'media-folders': 'config-folders',
  'media-profiles': 'config-profiles',
  'system-migration': 'config-migration',
  'apps-swaparr': 'guard-stalled',
  'system-cleanup': 'guard-storage',
  'media-convert': 'convert-queue',
  'apps-radarr': 'config-migration',
  'apps-sonarr': 'config-migration',
  'apps-prowlarr': 'config-migration',
  'apps-lidarr': 'config-migration',
  'apps-readarr': 'config-migration',
  'config-clients': 'media-queue?tab=settings',
});

/**
 * Where a retired settings page lives now. VPN moved into Downloads; without torrents that page only
 * linked to Notifications.
 *
 * @param {string} route
 * @param {{ torrentsEnabled?: boolean }} ctx
 */
function legacyTarget(route, { torrentsEnabled = true }) {
  if (route === 'config-vpn' || route === 'system-vpn') return torrentsEnabled ? 'media-queue?tab=settings&sub=vpn' : 'requests-notifications';
  return Object.hasOwn(LEGACY_ROUTE_ALIASES, route) ? LEGACY_ROUTE_ALIASES[route] : '';
}

// Advanced configuration pages: on a phone they show a "best on desktop" pill above every control.
export const DESKTOP_CONFIG_ROUTES = new Set([
  'requests-users', 'requests-notifications', 'requests-options',
  'config-indexers', 'config-folders', 'config-profiles', 'media-import',
  'guard-stalled', 'guard-malware', 'guard-seeding', 'guard-storage',
  'convert-queue', 'convert-gpus',
  'system-general', 'system-doctor', 'system-scheduling', 'config-migration',
  'system-mcp', 'system-backups', 'system-logs',
]);

export const LIBRARY_ROUTES = new Set(['media-collection', 'media-tv']);
export const HOOK_ROUTES = new Set(['requests-notifications']);
export const OPTIMIZER_ROUTES = new Set(['config-profiles', 'convert-queue', 'convert-gpus', 'system-doctor']);

const EAGER_ROUTES = new Set([
  'home', 'requests-discover', 'requests-smarthunt', 'requests-smarthunt-config', 'requests-movies', 'requests-tv',
  'requests-personal-blacklist', 'requests-global-blacklist', 'requests-users',
  'requests-notifications', 'requests-options', 'config-folders', 'requests-queue',
  'media-queue', 'media-blocklist', 'media-logs', 'media-collection', 'media-tv',
  'media-events', 'media-channels', 'media-import', 'media-calendar',
  'guard-stalled', 'guard-malware', 'guard-seeding', 'system-scheduling',
  'guard-storage', 'media-history',
]);

/**
 * Which on-demand view bundle a route needs, or null for views shipped in the main bundle.
 *
 * @param {string} route
 * @returns {'player' | 'iptv' | 'activity' | 'tools' | 'logs' | 'backups' | 'settings' | null}
 */
export function lazyViewFor(route) {
  if (route === 'media-player') return 'player';
  if (route === 'media-iptv') return 'iptv';
  if (route === 'requests-queue' || route === 'media-queue' || route === 'media-blocklist' || route === 'media-logs') return 'activity';
  if (OPTIMIZER_ROUTES.has(route)) return 'tools';
  if (route === 'system-logs') return 'logs';
  if (route === 'system-backups') return 'backups';
  return EAGER_ROUTES.has(route) ? null : 'settings';
}

/**
 * The sidebar group (and sub-group) that should be open for a route.
 *
 * @param {string} target
 * @param {WorkspaceProfile} p
 * @returns {{ group: string, subGroup: string } | null} null keeps the current groups
 */
export function sidebarGroupFor(target, p) {
  if (target === 'home' || target.startsWith('convert-')) return { group: '', subGroup: '' };
  if (target === 'requests-users' || target === 'requests-notifications' || target === 'requests-options') {
    return { group: 'settings', subGroup: '' };
  }
  if (target.startsWith('requests-')) return { group: 'requests', subGroup: target.includes('blacklist') ? 'blacklist' : '' };
  if (target === 'media-player' || target === 'media-iptv') {
    return { group: '', subGroup: '' };
  }
  if (target === 'media-queue' || target === 'media-blocklist' || target === 'media-logs') {
    return { group: 'activity', subGroup: '' };
  }
  if (target === 'media-history') return { group: 'settings', subGroup: '' };
  if (target.startsWith('media-')) {
    const calendarOnly = p.stack_mode === 'apps_only' && !p.module_sports && !p.module_creators && target === 'media-calendar';
    return { group: calendarOnly ? '' : 'media', subGroup: '' };
  }
  if (target.startsWith('guard-') || target.startsWith('config-') || target.startsWith('system-')) {
    return { group: 'settings', subGroup: '' };
  }
  return null;
}

/**
 * Resolve a location hash to the page to show.
 *
 * @param {string} hash e.g. "#media-player?path=a.mkv"
 * @param {{ role?: string, hiddenRoutes: Set<string>, profileLoaded: boolean, torrentsEnabled?: boolean }} ctx role is undefined when nobody is signed in
 * @returns {{ joinCode: string } | { joinCode: '', route: string, params: Record<string, string>, replaceHash: string | null }}
 */
export function resolveHash(hash, { role, hiddenRoutes, profileLoaded, torrentsEnabled = true }) {
  const full = (hash || '#home').replace(/^#/, '') || 'home';
  if (full.startsWith('join/')) {
    const raw = full.slice(5).split('?')[0] || '';
    try {
      return { joinCode: decodeURIComponent(raw) };
    } catch {
      return { joinCode: raw };
    }
  }
  const [rawHashRoute, qs] = full.split('?');
  const [aliasRoute, aliasQs] = (legacyTarget(rawHashRoute, { torrentsEnabled }) || rawHashRoute).split('?');
  const rawRoute = aliasRoute;
  /** @type {Record<string, string>} */
  const params = {};
  for (const part of [aliasQs, qs]) {
    if (!part) continue;
    for (const [k, v] of new URLSearchParams(part).entries()) params[k] = v;
  }
  const query = new URLSearchParams(params).toString();
  let replaceHash = rawRoute !== rawHashRoute ? '#' + rawRoute + (query ? '?' + query : '') : null;
  let route = Object.hasOwn(ROUTE_TITLES, rawRoute) ? rawRoute : 'home';
  if (role !== undefined && role !== 'owner' && OWNER_ONLY_ROUTES.has(route)) route = 'home';
  if (profileLoaded && hiddenRoutes.has(route)) {
    route = 'home';
    replaceHash = '#home';
  }
  return { joinCode: '', route, params, replaceHash };
}

/**
 * Settings categories (each renders as top-of-page tabs) for the current workspace profile.
 *
 * @param {WorkspaceProfile} p
 */
export function settingsCategoriesFor(p) {
  const noMediaAuto = p.media_scope === 'none';
  const sources = [];
  if (noMediaAuto) {
    sources.push({ route: 'config-folders', label: 'Root Folders & Paths', icon: FolderOpen });
  } else {
    if (p.stack_mode !== 'apps_only') {
      sources.push(
        { route: 'config-indexers', label: 'Indexers', icon: Search },
        { route: 'config-folders', label: 'Root Folders & Paths', icon: FolderOpen },
        { route: 'config-profiles', label: 'Quality Profiles', icon: Scale },
      );
    }
    sources.push({ route: 'config-migration', label: '3rd-Party Apps', icon: ArrowLeftRight });
  }

  /** @type {{ route: string, label: string, icon: any, match?: string[] }[]} */
  const automation = [{ route: 'system-scheduling', label: 'Scheduling', icon: CalendarClock }];
  if (!noMediaAuto && p.module_queue_guard) {
    automation.push({ route: 'guard-stalled', match: ['guard-stalled', 'guard-malware', 'guard-seeding'], label: 'Queue Guard', icon: ShieldCheck });
  }
  if (p.module_cleanup) automation.push({ route: 'guard-storage', label: 'Storage Cleanup', icon: Recycle });
  automation.push({ route: 'requests-notifications', label: 'Notifications', icon: Bell });
  if (!noMediaAuto && p.module_requests && p.requests_for_members) {
    automation.push({ route: 'requests-users', label: 'Users', icon: Users });
  }
  const security = [
    { route: 'system-security', label: '2FA & Privacy', icon: Lock },
    { route: 'system-mcp', label: 'AI / MCP & Keys', icon: KeyRound },
  ];
  const maintenance = [
    { route: 'system-doctor', label: 'System Doctor', icon: Stethoscope },
    { route: 'system-backups', label: 'Backup / Restore', icon: DatabaseBackup },
    { route: 'system-logs', label: 'Live Logs', icon: Terminal },
    { route: 'media-history', label: 'Activity History', icon: History },
  ];
  return { sources, automation, security, maintenance };
}

/**
 * @param {{ route: string, match?: string[] }[]} list
 * @param {string} route
 */
export function isCategoryActive(list, route) {
  return list.some((item) => item.route === route || (item.match && item.match.includes(route)));
}

/** Hash routing for the shell: current page, its query parameters and the open sidebar group. */
export class Router {
  route = $state('home');
  /** @type {Record<string, string>} */
  params = $state({});
  joinInviteCode = $state('');
  openGroup = $state('');
  openSubGroup = $state('');
  /** Called before every navigation and when the page changes. */
  onNavigate = () => {};
  onRouteChange = () => {};

  #session = defaultSession;
  #shownHash = '';

  constructor(session = defaultSession) {
    this.#session = session;
  }

  categories = $derived(settingsCategoriesFor(this.#session.profile));
  /** @param {string} r */
  settingsTabsFor(r) {
    if (!this.#session.isOwner || !r) return [];
    return Object.values(this.categories).find((list) => isCategoryActive(list, r)) || [];
  }
  activeSettingsTabs = $derived(this.settingsTabsFor(this.route));

  sync = () => {
    const s = this.#session;
    const res = resolveHash(window.location.hash, {
      role: s.user ? String(s.user.role ?? '') : undefined, hiddenRoutes: s.hiddenRoutes, profileLoaded: s.profileLoaded,
      torrentsEnabled: !s.profileLoaded || s.profile.torrents_enabled !== false,
    });
    if (!('route' in res)) {
      // The invite page replaces the whole shell, so unsaved edits on the open page get the same question.
      if (!this.joinInviteCode && this.#shownHash && !confirmLeave()) {
        if (typeof history !== 'undefined') history.replaceState(null, '', this.#shownHash);
        return;
      }
      this.joinInviteCode = res.joinCode;
      return;
    }
    this.joinInviteCode = '';
    if (this.route !== res.route && this.#shownHash && !confirmLeave()) {
      if (typeof history !== 'undefined') history.replaceState(null, '', this.#shownHash);
      return;
    }
    if (res.replaceHash && typeof history !== 'undefined' && window.location.hash !== res.replaceHash) {
      history.replaceState(null, '', res.replaceHash);
    }
    this.params = res.params;
    if (this.route !== res.route) this.onRouteChange();
    this.route = res.route;
    this.#shownHash = window.location.hash || '#home';
    const groups = sidebarGroupFor(res.route, s.profile);
    if (groups) {
      this.openGroup = groups.group;
      this.openSubGroup = groups.subGroup;
    }
  };

  /**
   * @param {string} target
   * @param {Record<string, string> | null} [query]
   */
  navigate = (target, query = null) => {
    this.onNavigate();
    let hash = '#' + target;
    if (query && Object.keys(query).length > 0) hash += '?' + new URLSearchParams(query).toString();
    if (window.location.hash !== hash) window.location.hash = hash;
    else this.sync();
  };

  /**
   * Closed group: open only it and go to its first page. Open group: collapse it and stay put.
   *
   * @param {string} groupId
   * @param {string} defaultRoute
   */
  toggleGroup(groupId, defaultRoute) {
    this.openSubGroup = '';
    if (this.openGroup === groupId) {
      this.openGroup = '';
    } else {
      this.openGroup = groupId;
      this.navigate(defaultRoute);
    }
  }

  /** @param {string} subId */
  toggleSubGroup(subId) {
    this.openSubGroup = this.openSubGroup === subId ? '' : subId;
  }
}

export const router = new Router();
