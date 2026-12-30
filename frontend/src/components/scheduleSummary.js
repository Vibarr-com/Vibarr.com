// Scheduled tasks report short key=value summaries; show them in plain words.
const fill = (text, vars) => Object.entries(vars).reduce((out, [k, v]) => out.replaceAll(`{${k}}`, String(v)), text);

const FIXED = {
  'swaparr disabled': 'Queue Guard is off',
  'skipped: low disk safety brake active': 'Skipped: low disk space',
  'skipped: queue paused': 'Skipped: downloads are paused',
  'creators disabled': 'Creator Channels are off',
  'no channels followed': 'No channels followed yet',
};

/**
 * @param {string} summary
 * @param {(s: string) => string} t
 */
export function friendlySummary(summary, t) {
  const s = (summary || '').trim();
  if (!s) return '';
  if (FIXED[s]) return t(FIXED[s]);
  let m = s.match(/^free=([\d.]+) GB brake=(true|false) import=\S+$/);
  if (m) {
    const out = [fill(t('{n} GB free'), { n: m[1] })];
    if (m[2] === 'true') out.push(t('Disk space brake on'));
    return out.join(' · ');
  }
  m = s.match(/^checked=(\d+) stalled=(\d+) swapped=(\d+) removed=(\d+) errors=(\d+)$/);
  if (m) {
    const out = [fill(t('{n} checked'), { n: m[1] })];
    if (+m[2]) out.push(fill(t('{n} stalled'), { n: m[2] }));
    if (+m[3]) out.push(fill(t('{n} swapped'), { n: m[3] }));
    if (+m[4]) out.push(fill(t('{n} removed'), { n: m[4] }));
    if (+m[5]) out.push(fill(t('{n} errors'), { n: m[5] }));
    return out.join(' · ');
  }
  m = s.match(/^skipped: quiet hours active (\(.*\))$/);
  if (m) return `${t('Skipped: quiet hours')} ${m[1]}`;
  return s;
}
