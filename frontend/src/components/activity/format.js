import { t, fmtNum, uiLocale } from '../../lib/i18n.svelte.js';

export function itemKey(it) {
  return `${it.client_id}:${it.external_id}`;
}

export function formatSpeed(kbps, speedInBits) {
  const k = Number(kbps) || 0;
  if (k <= 0.05) return speedInBits ? '0 Mbps' : '0 KB/s';
  if (speedInBits) {
    const mbps = (k * 8) / 1000;
    return `${fmtNum(mbps, mbps >= 100 ? 0 : 1)} Mbps`;
  }
  if (k >= 1024) return `${fmtNum(k / 1024, 2)} MB/s`;
  return `${fmtNum(k)} KB/s`;
}

export function fmtSizeMB(mb) {
  const m = Number(mb) || 0;
  if (m >= 1024) return `${fmtNum(m / 1024, 2)} GB`;
  return `${fmtNum(Math.max(0, m))} MB`;
}

export function fmtETA(sec) {
  const s = Math.floor(Number(sec) || 0);
  if (s <= 0) return '—';
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const r = s % 60;
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${r}s`;
  return `${r}s`;
}

export function fmtBytesHuman(bytes) {
  const b = Number(bytes) || 0;
  if (b >= 1024 ** 3) return `${fmtNum(b / (1024 ** 3), 2)} GB`;
  if (b >= 1024 ** 2) return `${fmtNum(b / (1024 ** 2), 1)} MB`;
  if (b >= 1024) return `${fmtNum(b / 1024)} KB`;
  return `${b} B`;
}

// Server timestamps may carry nanoseconds; show them as a short local date and time.
export function fmtWhen(ts) {
  if (!ts) return '';
  const dt = new Date(String(ts).replace(/(\.\d{3})\d+/, '$1'));
  if (Number.isNaN(dt.getTime())) return String(ts);
  const sameDay = dt.toDateString() === new Date().toDateString();
  return sameDay
    ? dt.toLocaleTimeString(uiLocale(), { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : dt.toLocaleString(uiLocale(), { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

// Fills {name} placeholders in a translated sentence.
export function fill(text, values) {
  return text.replace(/\{(\w+)\}/g, (m, k) => (k in values ? String(values[k]) : m));
}

// One plain word for where a download is right now.
export function statusWord(it) {
  if (it.stalled) return 'Stalled';
  if (it.state === 'error') return 'Error';
  if (it.paused) return 'Paused';
  if (it.state === 'unpacking') return 'Unpacking';
  if (it.state === 'checking') return /repair|par/i.test(it.status || '') ? 'Repairing' : 'Verifying';
  if (it.state === 'downloading') return 'Downloading';
  return 'Waiting';
}

// Index of the card-view step a download is working on; -1 while it waits for its turn or is paused.
export function downloadStage(it) {
  if (it.paused) return -1;
  if (it.state === 'unpacking') return 3;
  if (it.state === 'checking') return /repair|par/i.test(it.status || '') ? 2 : 1;
  if (it.state === 'downloading') return 0;
  return -1;
}

// True when downloads are paused and nothing else is downloading, waiting or unpacking.
export function allDownloadsPaused(stats) {
  if (!stats) return false;
  const paused = stats.paused_count || 0;
  if (paused === 0) return false;
  const working = (stats.downloading_count || 0) + (stats.unpacking_count || 0);
  const waiting = (stats.active_count || 0) - working - paused - (stats.seeding_count || 0);
  return working === 0 && waiting <= 0;
}

// Reports whether a failure string is already a full, human-readable sentence from Vibarr
// (e.g. built-in Usenet early-abort / disk-brake notices) so we don't repeat it twice.
export function isPlainExplanation(reason) {
  const s = (reason || '').trim();
  if (!s) return false;
  if (/^(Too many |Paused|Blocked|Your disk|This release|The files|This download|Quarantined)/i.test(s)) {
    return true;
  }
  // Raw client text starts lower-case; Vibarr's own sentences start with a capital.
  return /^[A-Z]/.test(s) && s.length >= 65 && /\s/.test(s) && /[.!?]/.test(s);
}

export function failureHeadline(reason) {
  const s = (reason || '').trim();
  if (isPlainExplanation(s)) return t(s);
  return t(explainFailure(s));
}

// Turns a download client's raw failure text into one sentence a newcomer can act on.
function explainFailure(reason) {
  const r = (reason || '').toLowerCase();
  if (/^removed from /.test(r)) return 'You removed this download before it finished. Use Find another release if you still want this title.';
  if (/^nothing to import: .*already in the library/.test(r)) return 'These episodes are already in your library in the same or better quality, so nothing was imported. To use this download anyway, delete them from the library and import it again.';
  if (/looks unmounted|folder .*cannot be reached/.test(r)) return 'A folder Vibarr needs cannot be reached, so nothing was imported. Reconnect the drive or share, then try again.';
  if (/password|encrypt/.test(r)) return 'This release is locked with a password, so it cannot be unpacked. Remove it and block it so a different release is picked next time.';
  if (/media file|truncated|header signature|not a (real|valid) video/.test(r)) return 'The downloaded file is damaged or is not a real video, so it was not added to your library. Remove it and block it so a different release is picked next time.';
  if (/\b(disk)?space\b|enospc|disk full/.test(r)) return 'Your disk ran out of space before this finished. Free up some space, then try again.';
  if (/missing|incomplete|article|dmca|health/.test(r)) return 'Too many pieces of this release are missing on your Usenet provider, so it cannot be completed. Remove it and block it so a different release is picked next time.';
  if (/par2|repair/.test(r)) return 'This download arrived damaged and could not be repaired. Remove it and block it so a different release is picked next time.';
  if (/crc|corrupt|unpack|extract|\b(un)?rar\d*\b|archive/.test(r)) return 'The files arrived damaged and could not be unpacked. Remove it and block it so a different release is picked next time.';
  if (/executable|malware|\.exe|blocked/.test(r)) return 'This release contained a file type that is not safe, so it was blocked before it reached your library.';
  return 'This download did not finish. Remove it and block it so a different release is picked next time.';
}

// History rows a later import made obsolete, keyed by download id: "replaced" for an older import of
// the same movie version or episode, "fixed" for a failure that a later download imported.
export function supersededDownloads(rows) {
  const out = new Map();
  const newestImport = new Map();
  const sorted = [...(rows || [])].sort((a, b) => (Number(b.id) || 0) - (Number(a.id) || 0));
  for (const d of sorted) {
    const key = d.slot_id ? `s:${d.slot_id}` : d.episode_id ? `e:${d.episode_id}` : '';
    if (!key) continue;
    if (newestImport.has(key)) {
      if (d.state === 'imported') out.set(d.id, 'replaced');
      else if (d.state === 'failed' || d.state === 'blocked') out.set(d.id, 'fixed');
    }
    if (d.state === 'imported' && !newestImport.has(key)) newestImport.set(key, d.id);
  }
  return out;
}
