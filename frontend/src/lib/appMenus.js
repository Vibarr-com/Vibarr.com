// @ts-check
import {
  Activity, Ban, CalendarClock, Compass, Cpu, Film, FolderOpen, GitBranch, HardDriveDownload, History, Image, Inbox,
  Layers, ListVideo, MessageSquare, Play, ScanSearch, Share2, Shield, SlidersHorizontal, Smartphone, Sparkles, Tv,
  Download,
} from '@lucide/svelte';

/**
 * @typedef {{ id: string, label: string, icon?: any, badge?: number, alert?: boolean }} AppMenuChild
 * @typedef {AppMenuChild & { children?: AppMenuChild[] }} AppMenuItem
 * @typedef {{ items: AppMenuItem[], settings: AppMenuItem | null, routed?: boolean }} AppMenu
 */

/**
 * True when `active` is the item itself or one of its children.
 *
 * @param {AppMenuItem | null | undefined} item
 * @param {string} active
 */
export function menuItemActive(item, active) {
  if (!item) return false;
  return item.id === active || Boolean(item.children?.some((c) => c.id === active));
}

/**
 * The label of the active section, for the app's title bar.
 *
 * @param {AppMenu} menu
 * @param {string} active
 */
export function activeMenuLabel(menu, active) {
  for (const item of [...menu.items, ...(menu.settings ? [menu.settings] : [])]) {
    const child = item.children?.find((c) => c.id === active);
    if (child) return child.label;
    if (item.id === active) return item.label;
  }
  return '';
}

/**
 * True when another section of an app may be opened: it is the open one, the menu's sections are pages of
 * their own (leaving a page asks by itself), or `confirm` agrees.
 *
 * @param {AppMenu | null | undefined} menu
 * @param {string} active
 * @param {string} id
 * @param {() => boolean} confirm
 */
export function maySwitchSection(menu, active, id, confirm) {
  if (id === active || menu?.routed) return true;
  return Boolean(confirm());
}

/**
 * @param {{ isOwner: boolean, requestsForMembers?: boolean, mediaScope?: string, pendingRequests?: number }} o
 * @returns {AppMenu}
 */
export function requestsMenu({ isOwner, requestsForMembers = false, mediaScope = 'both', pendingRequests = 0 }) {
  /** @type {AppMenuItem[]} */
  const items = [{ id: 'requests-discover', label: 'Discover', icon: Compass }];
  if (mediaScope !== 'tv') items.push({ id: 'requests-movies', label: 'Movies', icon: Film });
  if (mediaScope !== 'movies') items.push({ id: 'requests-tv', label: 'TV Shows', icon: Tv });
  if (isOwner) items.push({ id: 'requests-smarthunt', label: 'Smart Hunt', icon: Sparkles });
  if (!isOwner || requestsForMembers) {
    items.push({ id: 'requests-queue', label: isOwner ? 'Queue' : 'My Requests', icon: Inbox, badge: pendingRequests });
  }
  if (isOwner) {
    items.push(requestsForMembers
      ? {
        id: 'requests-global-blacklist', label: 'Hidden Titles', icon: Ban,
        children: [
          { id: 'requests-global-blacklist', label: 'Hidden for Everyone' },
          { id: 'requests-personal-blacklist', label: 'My Hidden Titles' },
        ],
      }
      : { id: 'requests-personal-blacklist', label: 'Hidden Titles', icon: Ban });
  } else {
    items.push({ id: 'requests-personal-blacklist', label: 'Hidden Titles', icon: Ban });
  }
  const settings = isOwner
    ? {
      id: 'requests-options', label: 'Settings', icon: SlidersHorizontal,
      children: [
        { id: 'requests-options', label: 'Request Options' },
        { id: 'requests-smarthunt-config', label: 'Smart Hunt' },
      ],
    }
    : null;
  return { items, settings, routed: true };
}

/**
 * @param {{ isOwner: boolean, torrentsEnabled?: boolean, queueCount?: number, historyCount?: number, messagesCount?: number, messagesAlert?: boolean }} o
 * @returns {AppMenu}
 */
export function downloadsMenu({ isOwner, torrentsEnabled = false, queueCount = 0, historyCount = 0, messagesCount = 0, messagesAlert = false }) {
  /** @type {AppMenuItem[]} */
  const items = [
    { id: 'downloads', label: 'Queue', icon: Download, badge: queueCount },
    { id: 'history', label: 'History', icon: History, badge: historyCount },
    { id: 'messages', label: 'Messages', icon: MessageSquare, badge: messagesCount, alert: messagesAlert },
  ];
  /** @type {AppMenuChild[]} */
  const children = [{ id: 'settings', label: 'Downloaders', icon: HardDriveDownload }];
  if (torrentsEnabled) children.push({ id: 'settings-vpn', label: 'VPN', icon: Shield });
  return { items, settings: isOwner ? { id: 'settings', label: 'Settings', icon: SlidersHorizontal, children } : null };
}

/**
 * @param {{ isOwner: boolean, channelCount?: number, sourceCount?: number }} o
 * @returns {AppMenu}
 */
export function liveTvMenu({ isOwner, channelCount = 0, sourceCount = 0 }) {
  /** @type {AppMenuItem[]} */
  const items = [
    { id: 'channels', label: 'Channels', icon: Tv, badge: channelCount },
    { id: 'guide', label: 'TV Guide', icon: CalendarClock },
  ];
  if (isOwner) items.push({ id: 'sources', label: 'Sources & EPG', icon: ListVideo, badge: sourceCount });
  return { items, settings: isOwner ? { id: 'settings', label: 'Settings', icon: SlidersHorizontal } : null };
}

/**
 * @param {{ isOwner: boolean, allowDevices?: boolean, canViewPhotos?: boolean, titleCount?: number, peerCount?: number }} o
 * @returns {AppMenu}
 */
export function watchMenu({ isOwner, allowDevices = true, canViewPhotos = isOwner, titleCount = 0, peerCount = 0 }) {
  /** @type {AppMenuItem[]} */
  const items = [{ id: 'library', label: 'Library', icon: Film, badge: titleCount }];
  if (canViewPhotos) items.push({ id: 'photos', label: 'Photos & GIFs', icon: Image });
  if (allowDevices) items.push({ id: 'devices', label: 'Devices', icon: Smartphone });
  if (isOwner) {
    items.push({ id: 'exchange', label: 'Exchange', icon: Share2, badge: peerCount });
    items.push({ id: 'stats', label: 'Statistics', icon: Activity });
  }
  return { items, settings: isOwner ? { id: 'settings', label: 'Settings', icon: SlidersHorizontal } : null };
}

/**
 * @param {{ activeJobs?: number, historyCount?: number, historyIssues?: number, libraryCount?: number }} o
 * @returns {AppMenu}
 */
export function convertMenu({ activeJobs = 0, historyCount = 0, historyIssues = 0, libraryCount = 0 }) {
  return {
    items: [
      { id: 'media', label: 'Queue', icon: Layers, badge: activeJobs },
      { id: 'history', label: 'History', icon: History, badge: historyCount, alert: historyIssues > 0 },
      { id: 'library', label: 'Library', icon: FolderOpen, badge: libraryCount },
      { id: 'flows', label: 'Flows', icon: GitBranch },
      { id: 'inspector', label: 'Inspector', icon: ScanSearch },
      { id: 'gpus', label: 'GPUs & Workers', icon: Cpu },
    ],
    settings: { id: 'settings', label: 'Settings', icon: SlidersHorizontal },
  };
}

/**
 * Links from Settings to each app's own settings page, for the apps that are switched on.
 *
 * @param {{ media_scope?: string, module_requests?: boolean, module_iptv?: boolean, module_web_player?: boolean, module_media_convert?: boolean }} p
 */
export function appSettingsLinks(p) {
  const scope = p.media_scope || 'both';
  /** @type {{ id: string, label: string, hint: string, icon: any, route: string, query: Record<string, string> }[]} */
  const out = [];
  if (scope !== 'none' && p.module_requests) {
    out.push({ id: 'requests', label: 'Requests', hint: 'Quotas, approval, quality defaults and Smart Hunt', icon: Compass, route: 'requests-options', query: {} });
  }
  if (scope !== 'none') {
    out.push({ id: 'downloads', label: 'Downloads', hint: 'Usenet providers, torrent client, routing, VPN', icon: Download, route: 'media-queue', query: { tab: 'settings' } });
  }
  if (p.module_iptv) out.push({ id: 'livetv', label: 'Live TV (IPTV)', hint: 'Household access, stream limits, playback', icon: Tv, route: 'media-iptv', query: { tab: 'settings' } });
  if (p.module_web_player) out.push({ id: 'watch', label: 'Watch', hint: 'Player, live transcoding, Watch on Demand', icon: Play, route: 'media-player', query: { tab: 'settings' } });
  if (p.module_media_convert) out.push({ id: 'convert', label: 'Media Convert', hint: 'Conversion rules and automation', icon: Cpu, route: 'convert-queue', query: { tab: 'settings' } });
  return out;
}
