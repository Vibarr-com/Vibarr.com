// Messages the server sends in English (download pauses and failures, request progress, release
// verdicts). Each template is also the translation key; {name} marks a value filled in by the server.
// The English text stays the API's fallback, so API users keep the exact wording.
export const SERVER_TEMPLATES = [
  // Built-in Usenet downloader: pauses and early stops
  'Paused: {reason} Press Resume once it is fixed.',
  'Paused: {reason} Your progress is saved and Vibarr will try again automatically.',
  'Paused by Low-Disk Safety Brake before {phase} ({free} GB free < {floor} GB floor). Free up space on the Staging drive or lower the Low-Disk Safety Brake in Settings > General; the download resumes on its own once there is room.',
  'Paused: no working Usenet provider is set up ({error}). Add or switch one on under Settings → Downloaders, then press Resume.',
  'Too many parts of this release are missing on your Usenet provider ({missing} of {total} checked so far), and this release has no repair (PAR2) files. It was probably taken down or is older than your provider keeps posts. Vibarr stopped early instead of downloading the rest.',
  'Too many parts of this release are missing on your Usenet provider ({missing} of {total} checked so far), more than its repair files could ever fix. It was probably taken down or is older than your provider keeps posts. Vibarr stopped early instead of downloading the rest.',
  '{message} Your provider said: "{reply}".',
  'None of the {n} download clients could take this release ({reasons}).',
  'No {protocol} client is switched on, so new downloads wait in the queue.',
  'Removed from {client}',
  // Request progress (members see these on their requests)
  'Needs attention in {app}',
  'Importing in {app}',
  'Unpacking in {client} ({pct}%)',
  'Paused in {client} · {pct}%',
  'Downloading {pct}% via {client}',
  'Queued in {client} · {pct}%',
  'Warning in {app} · {pct}%',
  'Downloading {pct}% ({app})',
  'Stalled in {client}',
  'Ready in Library ({ready}/{total} eps)',
  '{ready} of {total} ready',
  'Downloading {pct}%',
  'Unpacking ({pct}%)',
  'Paused · {pct}%',
  'Queued · {pct}%',
  // Release verdicts ("Explain why")
  'Accepted (score {score}) for {profile}',
  'Rejected for {profile}',
  'Rejected: {reason}',
  'release is marked {flag}',
  "Rejected: the release name states no resolution; profile '{profile}' needs {allowed}",
  "Rejected: resolution {resolution} is not allowed by profile '{profile}' (needs {allowed})",
  'Matches target resolution ({resolution})',
  'Rejected: {size} GB exceeds profile limit of {limit} GB',
  'Rejected: {size} GB exceeds pack limit of {limit} GB ({per} GB x {pack})',
  'Within pack limit: {size} GB of {limit} GB ({per} GB x {pack})',
  'season pack, ~{n} episodes assumed',
  '{n} episodes',
  'Suspiciously tiny file ({size} GB) for {resolution} — possible sample or fake',
  'Suspiciously small 4K Remux ({size} GB)',
  'Preferred source tier #{n} ({source})',
  'Includes {hdr}',
  'Includes {hdr} (dynamic HDR10+ fallback)',
  'Includes {hdr} (compatible HDR fallback)',
  'Lossless object audio ({audio})',
  'Lossless surround audio ({audio})',
  'Streaming object audio ({audio})',
  'Surround audio ({audio})',
  'Efficient direct-play codec ({codec})',
  'Deprioritized {resolution} HEVC/x265 re-encode (Avoid HD x265 rule prefers x264)',
  'Low-bitrate micro-encode group ({group}) — deprioritized on quality profiles',
  'Streaming source ({service})',
  'High-bitrate streaming source ({service})',
  'Tier-1 streaming source ({service})',
  'Matches preferred protocol ({protocol})',
  'Matches preferred language ({languages})',
  'Release language ({languages}) does not match profile preference',
  'Single-language dubbed/foreign release ({languages})',
  // Indexer searches
  'every indexer search failed ({error})',
  // Sign-in and abuse limits
  'Too many failed login attempts. Try again in {n} seconds.',
  'Too many attempts. Try again in {n} seconds.',
  'Too many failed verification attempts. Try again in {n} seconds.',
  'Too many verification attempts. Try again in {n} seconds.',
  'Too many setup token attempts. Try again in {n} seconds.',
  'Too many signup attempts. Try again in {n} seconds.',
  'Too many invite checks. Try again in {n} seconds.',
];

// The server always fills these with a number, or with one of a few HDR formats. Anything else is
// someone's title or chat line that happens to read like a message.
const NUMERIC = new Set(['n', 'pct', 'ready', 'total', 'missing', 'free', 'floor', 'score', 'size', 'limit', 'per']);
const HDR = '(?:DV|HDR10\\+?|HLG)';

function valuePattern(name) {
  if (NUMERIC.has(name)) return '(-?\\d+(?:\\.\\d+)?)';
  if (name === 'hdr') return `(${HDR}(?: \\+ ${HDR})*)`;
  return '(.+?)';
}

/** @typedef {{ tpl: string, re: RegExp, names: string[], lit: number }} Compiled */

/** @type {Map<string, Compiled[]>} */
const byPrefix = new Map();
/** @type {Compiled[]} */
const openStart = [];

function escapeRe(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function prefixKey(s) {
  return s.slice(0, 6).toLowerCase();
}

for (const tpl of SERVER_TEMPLATES) {
  const names = [];
  const parts = tpl.split(/\{(\w+)\}/);
  let src = '^';
  let lit = 0;
  for (let i = 0; i < parts.length; i++) {
    if (i % 2) {
      names.push(parts[i]);
      src += valuePattern(parts[i]);
    } else {
      src += escapeRe(parts[i]);
      lit += parts[i].length;
    }
  }
  const c = { tpl, re: new RegExp(src + '$', 's'), names, lit };
  if (parts[0].length >= 6) {
    const k = prefixKey(parts[0]);
    if (!byPrefix.has(k)) byPrefix.set(k, []);
    byPrefix.get(k).push(c);
  } else {
    openStart.push(c);
  }
}
// Most specific template first.
for (const list of byPrefix.values()) list.sort((a, b) => b.lit - a.lit);
openStart.sort((a, b) => b.lit - a.lit);

/**
 * Translate a server message by template. `translate` looks up a key (returns null when missing),
 * `formatNumber` formats a number with the given number of decimals for the chosen language.
 *
 * @param {string} raw
 * @param {(key: string) => string | null} translate
 * @param {(n: number, decimals: number) => string} formatNumber
 * @param {number} [depth]
 * @returns {string | null}
 */
export function translateServerText(raw, translate, formatNumber, depth = 0) {
  if (!raw || raw.length < 6 || depth > 3) return null;
  const candidates = [...(byPrefix.get(prefixKey(raw)) || []), ...openStart];
  for (const c of candidates) {
    const m = c.re.exec(raw);
    if (!m) continue;
    const tr = translate(c.tpl);
    if (!tr) continue;
    const values = Object.create(null);
    c.names.forEach((name, i) => {
      const v = m[i + 1];
      if (NUMERIC.has(name)) {
        const dot = v.indexOf('.');
        values[name] = formatNumber(Number(v), dot < 0 ? 0 : v.length - dot - 1);
      } else {
        values[name] = translate(v) ?? translateServerText(v, translate, formatNumber, depth + 1) ?? v;
      }
    });
    return tr.replace(/\{(\w+)\}/g, (all, k) => (k in values ? values[k] : all));
  }
  return null;
}
