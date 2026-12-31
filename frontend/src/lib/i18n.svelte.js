// Lightweight reactive UI translator for Vibarr.
// Source code stays 100% English; non-English locale tables load lazily on demand
// so English sessions ship zero translation payload, and switching back to "en"
// restores original English text via WeakMap.

import { pickBrowserLang } from './browserLang.js';
import { translateServerText } from './serverText.js';

export const LANGUAGES = [
  { code: 'en', flag: '🇺🇸', short: 'EN', name: 'English' },
  { code: 'es', flag: '🇪🇸', short: 'ES', name: 'Español' },
  { code: 'fr', flag: '🇫🇷', short: 'FR', name: 'Français' },
  { code: 'de', flag: '🇩🇪', short: 'DE', name: 'Deutsch' },
  { code: 'pt', flag: '🇧🇷', short: 'PT', name: 'Português' },
  { code: 'it', flag: '🇮🇹', short: 'IT', name: 'Italiano' },
  { code: 'nl', flag: '🇳🇱', short: 'NL', name: 'Nederlands' },
  { code: 'ja', flag: '🇯🇵', short: 'JA', name: '日本語' },
  { code: 'zh-CN', flag: '🇨🇳', short: 'ZH', name: '简体中文' },
  { code: 'zh-TW', flag: '🇹🇼', short: '繁中', name: '繁體中文' },
  { code: 'ru', flag: '🇷🇺', short: 'RU', name: 'Русский' },
  { code: 'pl', flag: '🇵🇱', short: 'PL', name: 'Polski' },
  { code: 'ko', flag: '🇰🇷', short: 'KO', name: '한국어' },
  { code: 'tr', flag: '🇹🇷', short: 'TR', name: 'Türkçe' },
  { code: 'sv', flag: '🇸🇪', short: 'SV', name: 'Svenska' },
  { code: 'cs', flag: '🇨🇿', short: 'CS', name: 'Čeština' },
  { code: 'uk', flag: '🇺🇦', short: 'UK', name: 'Українська' },
  { code: 'hu', flag: '🇭🇺', short: 'HU', name: 'Magyar' },
];

const SUPPORTED_CODES = LANGUAGES.map((l) => l.code);

const LOADERS = {
  es: () => import('./locales/es.js'),
  fr: () => import('./locales/fr.js'),
  de: () => import('./locales/de.js'),
  pt: () => import('./locales/pt.js'),
  it: () => import('./locales/it.js'),
  nl: () => import('./locales/nl.js'),
  ja: () => import('./locales/ja.js'),
  'zh-CN': () => import('./locales/zh-CN.js'),
  'zh-TW': () => import('./locales/zh-TW.js'),
  ru: () => import('./locales/ru.js'),
  pl: () => import('./locales/pl.js'),
  ko: () => import('./locales/ko.js'),
  tr: () => import('./locales/tr.js'),
  sv: () => import('./locales/sv.js'),
  cs: () => import('./locales/cs.js'),
  uk: () => import('./locales/uk.js'),
  hu: () => import('./locales/hu.js'),
};

const DICT = Object.create(null);
const LOWER_DICT = Object.create(null);
const inflight = Object.create(null);

const STORAGE_KEY = 'vibarr_lang';

function readInitialLang() {
  try {
    const saved = localStorage.getItem(STORAGE_KEY);
    if (saved && LANGUAGES.some((l) => l.code === saved)) return saved;
  } catch {}
  try {
    const prefs = navigator.languages?.length ? navigator.languages : [navigator.language];
    return pickBrowserLang(prefs, LANGUAGES.map((l) => l.code));
  } catch {
    return 'en';
  }
}

const initialLang = readInitialLang();
if (typeof document !== 'undefined') document.documentElement.lang = initialLang;
let currentLang = $state(initialLang);
let dictRev = $state(0);

const originalTextMap = new WeakMap();
const lastTranslatedMap = new WeakMap();
const originalAttrMap = new WeakMap(); // Element -> { placeholder?, title?, 'aria-label'?, 'out:<attr>'? }

export function registerLocale(code, entries) {
  if (!code || code === 'en') return;
  if (!entries) {
    delete DICT[code];
    delete LOWER_DICT[code];
    dictRev += 1;
    return;
  }
  DICT[code] = Object.assign(Object.create(null), entries);
  const lower = Object.create(null);
  for (const [k, v] of Object.entries(entries)) {
    lower[k.toLowerCase()] = v;
  }
  LOWER_DICT[code] = lower;
  dictRev += 1;
}

function ensureLocale(code) {
  if (!code || code === 'en' || DICT[code]) return Promise.resolve();
  if (inflight[code]) return inflight[code];
  const load = LOADERS[code];
  if (!load) return Promise.resolve();

  const p = load()
    .then((mod) => {
      const entries = mod?.default || mod || {};
      registerLocale(code, entries);
      delete inflight[code];
      if (currentLang === code && typeof document !== 'undefined' && document.body) {
        applyDomTranslation(document.body, code);
      }
    })
    .catch(() => {
      delete inflight[code];
      if (typeof window !== 'undefined') {
        window.dispatchEvent(new Event('vite:preloadError'));
      }
    });
  inflight[code] = p;
  return p;
}

if (initialLang !== 'en') {
  void ensureLocale(initialLang);
}

export function getLang() {
  return currentLang;
}

export function getLangMeta() {
  return LANGUAGES.find((l) => l.code === currentLang) || LANGUAGES[0];
}

export function setLang(code) {
  if (!LANGUAGES.some((l) => l.code === code)) return;
  currentLang = code;
  try {
    localStorage.setItem(STORAGE_KEY, code);
  } catch {}
  if (typeof document !== 'undefined') {
    document.documentElement.lang = code;
    if (code === 'en' || DICT[code]) {
      applyDomTranslation(document.body, code);
    } else {
      void ensureLocale(code);
    }
  } else if (code !== 'en' && !DICT[code]) {
    void ensureLocale(code);
  }
}

function formatLookupHit(langCode, raw, hit) {
  // Preserve ALL-CAPS styling when the English source text was uppercase.
  if (raw.length > 1 && raw === raw.toUpperCase() && raw !== raw.toLowerCase()) {
    try {
      return hit.toLocaleUpperCase(langCode);
    } catch {
      return hit.toUpperCase();
    }
  }
  return hit;
}

function lookup(langCode, raw) {
  if (!raw || langCode === 'en') return null;
  const table = DICT[langCode];
  if (!table) return null;
  if (table[raw]) return table[raw];

  const lower = LOWER_DICT[langCode];
  const hit = lower?.[raw.toLowerCase()];
  if (hit) {
    return formatLookupHit(langCode, raw, hit);
  }

  if (/\s{2,}|\n/.test(raw)) {
    const collapsed = raw.replace(/\s+/g, ' ').trim();
    if (collapsed) {
      if (table[collapsed]) return table[collapsed];
      const collapsedHit = lower?.[collapsed.toLowerCase()];
      if (collapsedHit) return formatLookupHit(langCode, collapsed, collapsedHit);
    }
  }

  const server = translateServerText(raw, (k) => lookup(langCode, k), (n, d) => fmtNum(n, d));
  if (server) return server;

  // Translate compound headings joined by " · " (e.g. "Queue Guard · Storage Cleanup") segment by segment.
  if (raw.includes(' · ')) {
    const parts = raw.split(' · ');
    let changed = false;
    const mapped = parts.map((p) => {
      const tr = lookup(langCode, p);
      if (tr) {
        changed = true;
        return tr;
      }
      return p;
    });
    if (changed) return mapped.join(' · ');
  }
  return null;
}

/** Locale for dates and numbers: the browser's regional variant of the chosen language, else the language. */
export function uiLocale() {
  const code = currentLang;
  const codeLow = code.toLowerCase();
  const hasRegion = codeLow.includes('-');
  try {
    const prefs = navigator.languages?.length ? navigator.languages : [navigator.language];
    for (const raw of prefs) {
      if (typeof raw !== 'string' || !raw.trim()) continue;
      const bcp = raw.trim().replace(/_/g, '-');
      const low = bcp.toLowerCase();
      if (hasRegion) {
        if (low === codeLow || low.startsWith(codeLow + '-')) return bcp;
        if (bcp.includes('-') && pickBrowserLang([bcp], SUPPORTED_CODES) === code) return bcp;
      } else if (low === codeLow || low.startsWith(codeLow + '-')) {
        return bcp;
      }
    }
  } catch {}
  return code;
}

const numFormats = new Map();
/** Format a number for the chosen language with exactly `decimals` decimals. */
// "5m ago" in English, the chosen language's short relative time otherwise.
export function timeAgo(seconds) {
  const s = Math.max(0, Math.floor(Number(seconds) || 0));
  const [n, unit, short] = s < 60 ? [s, 'second', 's']
    : s < 3600 ? [Math.floor(s / 60), 'minute', 'm']
    : s < 86400 ? [Math.floor(s / 3600), 'hour', 'h']
    : [Math.floor(s / 86400), 'day', 'd'];
  if (currentLang === 'en') return `${n}${short} ago`;
  try {
    return new Intl.RelativeTimeFormat(uiLocale(), { numeric: 'always', style: 'short' }).format(-n, unit);
  } catch {
    return `${n}${short} ago`;
  }
}

export function fmtNum(n, decimals = 0) {
  const loc = uiLocale();
  const key = loc + '|' + decimals;
  let f = numFormats.get(key);
  if (!f) {
    try {
      f = new Intl.NumberFormat(loc, { minimumFractionDigits: decimals, maximumFractionDigits: decimals });
    } catch {
      f = new Intl.NumberFormat('en', { minimumFractionDigits: decimals, maximumFractionDigits: decimals });
    }
    numFormats.set(key, f);
  }
  return f.format(Number(n) || 0);
}

/** Name of a country ('region') or language code in the chosen language; `fallback` when unknown. */
export function displayName(code, type, fallback = code) {
  try {
    return new Intl.DisplayNames([uiLocale()], { type, fallback: 'none' }).of(code) || t(fallback);
  } catch {
    return t(fallback);
  }
}

const pluralRules = new Map();

/** Select a localized plural form ({ one, few, many, other }) for `count` using Intl.PluralRules. */
export function plural(count, forms = {}) {
  if (!forms || typeof forms !== 'object') return '';
  const num = Number(count);
  const n = Number.isFinite(num) ? num : 0;
  const loc = uiLocale();
  let pr = pluralRules.get(loc);
  if (!pr) {
    try {
      pr = new Intl.PluralRules(loc);
    } catch {
      pr = new Intl.PluralRules('en');
    }
    pluralRules.set(loc, pr);
  }
  const cat = pr.select(n);
  const raw = forms[cat] ?? forms.other ?? forms.one ?? '';
  if (!raw) return '';
  return t(raw).replace(/\{(n|count)\}/g, () => {
    if (Number.isInteger(n)) return fmtNum(n, 0);
    try {
      return new Intl.NumberFormat(loc).format(n);
    } catch {
      return String(n);
    }
  });
}

/** Translate a sentence and fill its {name} placeholders. */
export function tf(text, values = {}) {
  return t(text).replace(/\{(\w+)\}/g, (all, k) => (k in values ? String(values[k]) : all));
}

export function t(text) {
  if (!text || currentLang === 'en') return text;
  // Subscribe Svelte templates/deriveds to async locale loads.
  void dictRev;
  if (!DICT[currentLang]) {
    void ensureLocale(currentLang);
    return text;
  }
  return lookup(currentLang, text) ?? text;
}

function translateString(langCode, orig) {
  const trimmed = orig.trim();
  if (!trimmed) return null;

  const direct = lookup(langCode, trimmed);
  if (direct) {
    const idx = orig.indexOf(trimmed);
    return orig.slice(0, idx) + direct + orig.slice(idx + trimmed.length);
  }

  const table = DICT[langCode];
  if (!table) return null;

  // Text that starts with a separator ("· Rejected for …", "— Ready") translates its core.
  const sep = /^([·—–•|]\s+)(.+)$/s.exec(trimmed);
  if (sep) {
    const core = lookup(langCode, sep[2]);
    if (core) {
      const idx = orig.indexOf(trimmed);
      return orig.slice(0, idx) + sep[1] + core + orig.slice(idx + trimmed.length);
    }
  }

  // Pattern: "197 GB Free"
  if (trimmed.endsWith(' GB Free') && table['Free']) {
    return orig.replace('Free', table['Free']);
  }

  // Pattern: "0 ready · 0 missing"
  if (table['ready'] && table['missing'] && /^\d+\s+ready\s+·\s+\d+\s+missing$/.test(trimmed)) {
    return orig.replace('ready', table['ready']).replace('missing', table['missing']);
  }

  // Pattern: 'Results for “...”' / 'Matches for “...”'
  if (table['Results for'] && trimmed.startsWith('Results for ')) {
    return orig.replace('Results for', table['Results for']);
  }
  if (table['Matches for'] && trimmed.startsWith('Matches for ')) {
    return orig.replace('Matches for', table['Matches for']);
  }

  return null;
}

const SKIP_TAGS = new Set(['SCRIPT', 'STYLE', 'CODE', 'PRE', 'TEXTAREA', 'SELECT', 'OPTION']);
const HEADING_TAGS = new Set(['STRONG', 'H1', 'H2', 'H3', 'H4']);

// A heading whose tooltip repeats its own text shows a name (a movie, a person), not an interface word.
function isNameHeading(el) {
  if (!HEADING_TAGS.has(el.tagName) || !el.hasAttribute('title')) return false;
  const text = (el.textContent || '').trim();
  return text !== '' && text === (el.getAttribute('title') || '').trim();
}

export function applyDomTranslation(root, langCode = currentLang) {
  if (!root || typeof document === 'undefined') return;
  const scope = root.nodeType === 3 ? root.parentElement : root;
  if (!scope) return;
  const isEnglish = langCode === 'en';
  if (!isEnglish && !DICT[langCode]) {
    void ensureLocale(langCode);
    return;
  }

  // 1. Translate visible text nodes while preserving reactive Svelte updates.
  const walker = document.createTreeWalker(scope, NodeFilter.SHOW_TEXT);
  let node;
  while ((node = walker.nextNode())) {
    const parent = node.parentElement;
    if (!parent || SKIP_TAGS.has(parent.tagName) || parent.tagName === 'INPUT' || parent.closest('[data-no-i18n]') || isNameHeading(parent)) {
      continue;
    }
    const curVal = node.nodeValue || '';
    let orig = originalTextMap.get(node);
    const lastOut = lastTranslatedMap.get(node);

    // If Svelte reactively replaced this text node with a brand-new string, refresh the English baseline.
    if (orig === undefined || (curVal !== lastOut && curVal !== orig)) {
      if (!curVal.trim()) continue;
      orig = curVal;
      originalTextMap.set(node, orig);
    }

    if (isEnglish) {
      if (curVal !== orig) node.nodeValue = orig;
      originalTextMap.delete(node);
      lastTranslatedMap.delete(node);
      continue;
    }

    const next = translateString(langCode, orig);
    if (next && next !== curVal) {
      node.nodeValue = next;
      lastTranslatedMap.set(node, next);
    } else if (!next && curVal !== orig) {
      node.nodeValue = orig;
      lastTranslatedMap.delete(node);
    }
  }

  // 2. Translate input placeholders and button tooltips (title attributes).
  const attrSelector = 'input[placeholder], textarea[placeholder], [title], [aria-label]';
  const attrEls = [];
  if (typeof scope.matches === 'function' && scope.matches(attrSelector)) {
    attrEls.push(scope);
  }
  if (typeof scope.querySelectorAll === 'function') {
    for (const el of scope.querySelectorAll(attrSelector)) {
      attrEls.push(el);
    }
  }
  for (const el of attrEls) {
    if (el.closest('[data-no-i18n]') || isNameHeading(el)) continue;
    let saved = originalAttrMap.get(el);
    if (!saved) {
      saved = {};
      originalAttrMap.set(el, saved);
    }
    for (const attr of ['placeholder', 'title', 'aria-label']) {
      if (!el.hasAttribute(attr)) continue;
      const cur = el.getAttribute(attr) || '';
      // A value the component set itself (not our last translation) becomes the new English source.
      if (saved[attr] === undefined || (cur !== saved[attr] && cur !== saved['out:' + attr])) {
        saved[attr] = cur;
      }
      const origAttr = saved[attr];
      if (isEnglish) {
        if (cur !== origAttr) el.setAttribute(attr, origAttr);
      } else {
        const nextAttr = translateString(langCode, origAttr) || origAttr;
        if (cur !== nextAttr) {
          el.setAttribute(attr, nextAttr);
        }
        saved['out:' + attr] = nextAttr;
      }
    }
  }
}

export function roleLabel(role) {
  if (role === 'kid') return 'child';
  return role || 'member';
}
