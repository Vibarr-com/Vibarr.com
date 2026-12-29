import { afterEach, describe, expect, it, vi } from 'vitest';
import { pickBrowserLang } from './browserLang.js';
import {
  LANGUAGES,
  getLang,
  plural,
  registerLocale,
  setLang,
  t,
  timeAgo,
  uiLocale,
} from './i18n.svelte.js';

const ALL_CODES = LANGUAGES.map((l) => l.code);

describe('supported languages and browser matching', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setLang('en');
  });

  it('registers all 18 supported interface languages with Brazilian flag for Portuguese', () => {
    expect(ALL_CODES).toEqual([
      'en', 'es', 'fr', 'de', 'pt', 'it', 'nl', 'ja',
      'zh-CN', 'zh-TW', 'ru', 'pl', 'ko', 'tr', 'sv', 'cs', 'uk', 'hu',
    ]);
    const pt = LANGUAGES.find((l) => l.code === 'pt');
    expect(pt).toEqual({ code: 'pt', flag: '🇧🇷', short: 'PT', name: 'Português' });
    for (const code of ALL_CODES) {
      setLang(code);
      expect(getLang()).toBe(code);
    }
  });

  it('distinguishes zh-TW and zh-CN variants before falling back to base language tags', () => {
    expect(pickBrowserLang(['zh-TW'], ALL_CODES)).toBe('zh-TW');
    expect(pickBrowserLang(['zh_TW'], ALL_CODES)).toBe('zh-TW');
    expect(pickBrowserLang(['zh-HK', 'en-US'], ALL_CODES)).toBe('zh-TW');
    expect(pickBrowserLang(['zh-Hant'], ALL_CODES)).toBe('zh-TW');
    expect(pickBrowserLang(['zh-Hant-HK'], ALL_CODES)).toBe('zh-TW');
    expect(pickBrowserLang(['zh-CN'], ALL_CODES)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-SG'], ALL_CODES)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-Hans'], ALL_CODES)).toBe('zh-CN');
    expect(pickBrowserLang(['zh'], ALL_CODES)).toBe('zh-CN');

    const basePairs = [
      ['es-MX', 'es'], ['fr-CA', 'fr'], ['de-AT', 'de'], ['pt-BR', 'pt'],
      ['it-CH', 'it'], ['nl-BE', 'nl'], ['ja-JP', 'ja'], ['ru-RU', 'ru'],
      ['pl-PL', 'pl'], ['ko-KR', 'ko'], ['tr-TR', 'tr'], ['sv-SE', 'sv'],
      ['cs-CZ', 'cs'], ['uk-UA', 'uk'], ['hu-HU', 'hu'], ['en-GB', 'en'],
    ];
    for (const [tag, expected] of basePairs) {
      expect(pickBrowserLang([tag], ALL_CODES)).toBe(expected);
    }
  });

  it('preserves regional BCP-47 subtags in uiLocale for zh-CN and zh-TW', () => {
    vi.stubGlobal('navigator', { languages: ['en-US'], language: 'en-US' });
    setLang('zh-TW');
    expect(uiLocale()).toBe('zh-TW');
    setLang('zh-CN');
    expect(uiLocale()).toBe('zh-CN');

    // Browser set to Simplified Chinese must not override explicit Traditional Chinese choice.
    vi.stubGlobal('navigator', { languages: ['zh-CN'], language: 'zh-CN' });
    setLang('zh-TW');
    expect(uiLocale()).toBe('zh-TW');

    // Compatible Traditional regional variant is preserved.
    vi.stubGlobal('navigator', { languages: ['zh-HK'], language: 'zh-HK' });
    setLang('zh-TW');
    expect(uiLocale()).toBe('zh-HK');
  });
});

describe('lookup normalization and locale-aware casing', () => {
  afterEach(() => {
    registerLocale('tr', null);
    registerLocale('pl', null);
    setLang('en');
  });

  it('uses locale-aware uppercase so Turkish dotted i becomes İ', () => {
    registerLocale('tr', {
      'Active Stream': 'izlenen yayın',
    });
    setLang('tr');
    expect(t('ACTIVE STREAM')).toBe('İZLENEN YAYIN');
  });

  it('collapses multi-line and repeated whitespace to match single-line dictionary keys', () => {
    registerLocale('pl', {
      'Welcome to Vibarr! Build your library with confidence.': 'Witamy w Vibarr! Buduj bibliotekę bez obaw.',
      'Active Stream': 'Aktywny strumień',
    });
    setLang('pl');
    expect(t('Welcome to Vibarr!\n   Build your library   with confidence.')).toBe(
      'Witamy w Vibarr! Buduj bibliotekę bez obaw.',
    );
    expect(t('ACTIVE\n   STREAM')).toBe('AKTYWNY STRUMIEŃ');
  });
});

describe('plural()', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setLang('en');
  });

  it('selects Slavic one/few/many/other forms and falls back cleanly in English and CJK', () => {
    vi.stubGlobal('navigator', { languages: ['en-US'], language: 'en-US' });
    setLang('pl');
    const plForms = { one: '{n} plik', few: '{n} pliki', many: '{n} plików', other: '{n} pliku' };
    expect(plural(1, plForms)).toBe('1 plik');
    expect(plural(3, plForms)).toBe('3 pliki');
    expect(plural(5, plForms)).toBe('5 plików');
    expect(plural(1.5, plForms)).toBe('1,5 pliku');

    setLang('ru');
    const ruForms = { one: '{n} день', few: '{n} дня', many: '{n} дней', other: '{n} дня' };
    expect(plural(1, ruForms)).toBe('1 день');
    expect(plural(21, ruForms)).toBe('21 день');
    expect(plural(2, ruForms)).toBe('2 дня');
    expect(plural(11, ruForms)).toBe('11 дней');

    setLang('en');
    expect(plural(1, { one: 'stream', other: 'streams' })).toBe('stream');
    expect(plural(4, { one: 'stream', other: 'streams' })).toBe('streams');
    expect(plural(4, { one: 'stream' })).toBe('stream');
    expect(plural(1, { other: 'streams' })).toBe('streams');

    setLang('zh-CN');
    expect(plural(1, { other: '{n} 个流' })).toBe('1 个流');
  });
});

describe('relative times', () => {
  afterEach(() => setLang('en'));

  it('keeps the short English wording', () => {
    setLang('en');
    expect(timeAgo(30)).toBe('30s ago');
    expect(timeAgo(125)).toBe('2m ago');
    expect(timeAgo(7200)).toBe('2h ago');
    expect(timeAgo(3 * 86400)).toBe('3d ago');
  });

  it('uses the chosen language', () => {
    setLang('de');
    expect(timeAgo(300)).toBe('vor 5 Min.');
    setLang('ja');
    expect(timeAgo(7200)).toBe('2 時間前');
  });
});
