// Picks the first of the browser's preferred languages that Vibarr has a translation for.
const ZH_HANT_SUBTAGS = new Set(['tw', 'hk', 'mo', 'hant']);

export function pickBrowserLang(tags, supported) {
  const byLower = new Map();
  for (const s of Array.isArray(supported) ? supported : []) {
    if (s) byLower.set(String(s).toLowerCase(), s);
  }
  for (const tag of Array.isArray(tags) ? tags : []) {
    const norm = String(tag || '').trim().replace(/_/g, '-').toLowerCase();
    if (!norm) continue;
    if (byLower.has(norm)) return byLower.get(norm);

    const parts = norm.split('-').filter(Boolean);
    const base = parts[0];
    if (base === 'zh') {
      const sub = parts.slice(1);
      // The script subtag wins over the region: zh-Hans-HK is Simplified.
      const isHant = !sub.includes('hans') && sub.some((p) => ZH_HANT_SUBTAGS.has(p));
      if (isHant && byLower.has('zh-tw')) return byLower.get('zh-tw');
      if (!isHant && byLower.has('zh-cn')) return byLower.get('zh-cn');
    }
    if (base && byLower.has(base)) return byLower.get(base);
  }
  return 'en';
}
