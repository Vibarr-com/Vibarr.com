export const usenetProviderPresets = [
  { id: 'easynews', name: 'Easynews', host: 'news.easynews.com', port: 563, tls: true, conns: 12 },
  { id: 'newshosting', name: 'Newshosting', host: 'news.newshosting.com', port: 563, tls: true, conns: 16 },
  { id: 'eweka', name: 'Eweka', host: 'news.eweka.nl', port: 563, tls: true, conns: 12 },
  { id: 'usenetserver', name: 'UsenetServer', host: 'news.usenetserver.com', port: 563, tls: true, conns: 16 },
  { id: 'newsdemon', name: 'NewsDemon', host: 'news.newsdemon.com', port: 563, tls: true, conns: 12 },
];

export const nntpPortOptions = [
  { value: 563, label: '563 (SSL/TLS Recommended)' },
  { value: 443, label: '443 (Alt SSL/TLS)' },
  { value: 5630, label: '5630 (Alt SSL/TLS)' },
  { value: 119, label: '119 (Plain NNTP — unencrypted)' },
];

export const nntpConnOptions = [
  { value: 4, label: '4 connections (Light)' },
  { value: 8, label: '8 connections (Balanced)' },
  { value: 12, label: '12 connections (Recommended)' },
  { value: 16, label: '16 connections (Fast)' },
  { value: 20, label: '20 connections (High-speed)' },
  { value: 30, label: '30 connections (Very fast)' },
  { value: 50, label: '50 connections (Multi-gig)' },
  { value: 75, label: '75 connections (Ultra)' },
  { value: 95, label: '95 connections (High-cap provider)' },
  { value: 100, label: '100 connections (Max)' },
];

// Built-in Usenet providers store host, port, TLS and connection count in one nntp(s):// URL.
export function buildClientURL({ host, port, tls = true, conns = 12 }) {
  const h = (host || '').trim();
  const p = Number(port) || (tls ? 563 : 119);
  const n = Math.max(1, Math.min(100, Number(conns) || 12));
  return h ? `${tls ? 'nntps' : 'nntp'}://${h}:${p}?conns=${n}` : '';
}

// Form fields for editing a saved built-in Usenet provider.
export function editFormFor(c) {
  const form = { kind: 'vibarr_usenet', name: c.name, url: c.base_url, user: c.username || '', category: c.category || 'vibarr', tls: true, host: '', port: 563, conns: 12, enabled: c.enabled !== false };
  try {
    const u = new URL(c.base_url);
    form.tls = u.protocol !== 'nntp:';
    form.host = u.hostname || '';
    form.port = Number(u.port) || (form.tls ? 563 : 119);
    form.conns = Number(u.searchParams.get('conns')) || 12;
  } catch {}
  return form;
}

export function formatClientMeta(c) {
  if (c.kind === 'vibarr_usenet') {
    try {
      const u = new URL(c.base_url);
      const tls = u.protocol === 'nntps:' ? 'SSL/TLS' : 'Plain NNTP';
      const port = u.port || (u.protocol === 'nntps:' ? '563' : '119');
      const conns = u.searchParams.get('conns') || '12';
      return `${u.hostname}:${port} · ${tls} · ${conns} conns`;
    } catch {
      return c.base_url;
    }
  }
  if (c.kind === 'vibarr_torrent') {
    return 'Built-In BitTorrent Engine · VPN Guard';
  }
  return c.base_url || c.kind;
}

// True when a provider test failed because the username or password was rejected.
export function isAuthRejected(test) {
  return !!test && !test.ok &&
    /authentication failed|unauthori[sz]ed|invalid (username|password|credentials)|\b(401|481|482)\b/i.test(test.detail || '');
}

const KIND_LABELS = { vibarr_usenet: 'Built-In Usenet', vibarr_torrent: 'Built-In Torrents' };

/** English label for a downloader kind; pass it through t() to show it. */
export function clientKindLabel(kind) {
  return KIND_LABELS[kind] || String(kind || '').toUpperCase();
}

const RETIRED_CLIENT_LABELS = { sabnzbd: 'SABnzbd', nzbget: 'NZBGet', qbittorrent: 'qBittorrent', transmission: 'Transmission', deluge: 'Deluge' };
const RETIRED_TORRENT_KINDS = new Set(['qbittorrent', 'transmission', 'deluge']);

// Download app entries saved by an older version (SABnzbd, qBittorrent, …) that Vibarr no longer uses.
export function retiredClients(list) {
  return (list || [])
    .filter((c) => c && c.kind !== 'vibarr_usenet' && c.kind !== 'vibarr_torrent')
    .map((c) => {
      const kind = String(c.kind || '').toLowerCase();
      return { id: c.id, name: c.name, label: RETIRED_CLIENT_LABELS[kind] || c.kind, torrent: RETIRED_TORRENT_KINDS.has(kind) };
    });
}
