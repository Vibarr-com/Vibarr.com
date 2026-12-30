export const WORKSPACE_TOOL_KEYS = ['module_requests', 'module_queue_guard', 'module_web_player', 'module_media_convert', 'module_creators', 'module_sports', 'module_cleanup'];

const STACK_LABELS = { vibarr: 'Vibarr Only', standalone: 'Vibarr Only', mixed: 'Mixed Use', bridge: 'Mixed Use', apps_only: '3rd-Party Apps Only', companion: '3rd-Party Apps Only' };
const PROTOCOL_LABELS = { usenet: 'Usenet Only (Recommended)', torrent: 'Torrents Only', both: 'Both (Usenet & Torrents)' };
const APPS_ONLY = '3rd-Party Apps Only';
const HANDLED_BY_APPS = 'Handled by your 3rd-party apps';

// The workspace profile (when loaded) wins over the saved settings for which protocols are on.
// Vibarr always uses its own built-in Usenet & BitTorrent engines.
export function effectiveDownloadModes(workspaceProfile, saved) {
  const torrentsEnabled = workspaceProfile ? Boolean(workspaceProfile.torrents_enabled) : Boolean(saved?.torrents_enabled);
  const usenetEnabled = workspaceProfile ? Boolean(workspaceProfile.usenet_enabled) : (saved?.usenet_enabled !== false);
  return { torrentsEnabled, usenetEnabled, downloaderMode: 'builtin' };
}

export function stackLabelFor(saved) {
  return STACK_LABELS[saved?.stack_mode] || 'Vibarr Only';
}

export function protocolLabelFor(saved) {
  return STACK_LABELS[saved?.stack_mode] === APPS_ONLY
    ? HANDLED_BY_APPS
    : PROTOCOL_LABELS[saved?.download_mode] || PROTOCOL_LABELS.usenet;
}

export function downloaderLabelFor(saved) {
  if (STACK_LABELS[saved?.stack_mode] === APPS_ONLY) return HANDLED_BY_APPS;
  if (saved?.download_mode === 'torrent') return 'Vibarr Built-In Torrents';
  if (saved?.download_mode === 'both') return 'Vibarr Built-In (Usenet & Torrents)';
  return 'Vibarr Built-In Usenet';
}

export function shownToolCountFor(saved) {
  return WORKSPACE_TOOL_KEYS.filter((k) => saved?.[k] === true).length;
}
