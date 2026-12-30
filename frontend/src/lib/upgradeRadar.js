// @ts-check

/** @param {string} raw */
function extractTierFromText(raw) {
  const s = String(raw || '').toLowerCase();
  /** @param {RegExp} re */
  const has = (re) => re.test(s);
  let res = 0;
  let resLabel = '';
  if (has(/(^|[^a-z0-9])(2160p|4k|uhd)([^a-z0-9]|$)/)) { res = 2160; resLabel = '2160p'; }
  else if (has(/(^|[^a-z0-9])1080p([^a-z0-9]|$)/)) { res = 1080; resLabel = '1080p'; }
  else if (has(/(^|[^a-z0-9])720p([^a-z0-9]|$)/)) { res = 720; resLabel = '720p'; }
  else if (has(/(^|[^a-z0-9])(480p|576p|dvdrip|dvd|sd|sdtv)([^a-z0-9]|$)/)) { res = 480; resLabel = '480p'; }

  let srcRank = 0;
  let srcLabel = '';
  if (has(/(^|[^a-z0-9])remux([^a-z0-9]|$)/)) { srcRank = 4; srcLabel = 'Remux'; }
  else if (has(/(^|[^a-z0-9])(bluray|blu-ray|bdrip|brrip)([^a-z0-9]|$)/)) { srcRank = 3; srcLabel = 'Blu-ray'; }
  else if (has(/(^|[^a-z0-9])(web-dl|webdl|webrip|web)([^a-z0-9]|$)/)) { srcRank = 2; srcLabel = 'WEB-DL'; }
  else if (has(/(^|[^a-z0-9])(hdtv|cam|ts|telesync)([^a-z0-9]|$)/)) { srcRank = 1; srcLabel = 'HDTV/SD'; }
  return { res, resLabel, srcRank, srcLabel };
}

// The measured quality is JSON from the file probe: read only its resolution and source fields, so the
// playback verdict ("remux", "direct_play") is never taken for the file's source.
/** @param {unknown} raw */
function measuredText(raw) {
  const text = String(raw || '').trim();
  if (!text.startsWith('{')) return text;
  try {
    const mq = JSON.parse(text);
    if (!mq || typeof mq !== 'object') return '';
    return [mq.resolution, mq.source].filter((v) => typeof v === 'string' && v !== 'unknown').join(' ');
  } catch {
    return text;
  }
}

/**
 * @param {string} measuredQuality
 * @param {string} filePath
 */
export function parseFileTier(measuredQuality, filePath) {
  const measured = extractTierFromText(measuredText(measuredQuality));
  // Match only the file basename (never parent mount/folder paths such as /mnt/sdb1 or Movies-4K).
  const baseName = String(filePath || '').split(/[\\/]/).pop() || '';
  const fromName = extractTierFromText(baseName);
  const res = measured.res || fromName.res;
  const resLabel = measured.resLabel || fromName.resLabel || 'Unknown';
  const srcRank = measured.srcRank || fromName.srcRank || 1;
  const srcLabel = measured.srcLabel || fromName.srcLabel || '';
  return { res, resLabel, srcRank, srcLabel };
}
