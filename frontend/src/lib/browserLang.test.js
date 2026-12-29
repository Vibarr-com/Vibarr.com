import { describe, expect, it } from 'vitest';
import { pickBrowserLang } from './browserLang.js';

const SUPPORTED = ['en', 'es', 'fr', 'de', 'pt', 'it', 'nl', 'ja'];

describe('pickBrowserLang', () => {
  it('uses the first browser language Vibarr speaks', () => {
    expect(pickBrowserLang(['de-DE', 'en-US'], SUPPORTED)).toBe('de');
    expect(pickBrowserLang(['pt-BR'], SUPPORTED)).toBe('pt');
    expect(pickBrowserLang(['ja'], SUPPORTED)).toBe('ja');
  });

  it('skips languages it does not speak and keeps the browser order', () => {
    expect(pickBrowserLang(['pl-PL', 'nl-NL', 'fr-FR'], SUPPORTED)).toBe('nl');
    expect(pickBrowserLang(['en-GB', 'fr-FR'], SUPPORTED)).toBe('en');
  });

  it('falls back to English for unknown or missing values', () => {
    expect(pickBrowserLang(['zh-CN'], SUPPORTED)).toBe('en');
    expect(pickBrowserLang([], SUPPORTED)).toBe('en');
    expect(pickBrowserLang(undefined, SUPPORTED)).toBe('en');
    expect(pickBrowserLang([null, ''], SUPPORTED)).toBe('en');
  });

  it('picks the Chinese script the browser asks for', () => {
    const both = ['en', 'pt', 'zh-CN', 'zh-TW'];
    expect(pickBrowserLang(['zh'], both)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-SG'], both)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-Hans-HK'], both)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-Hans-TW'], both)).toBe('zh-CN');
    expect(pickBrowserLang(['zh-Hant-CN'], both)).toBe('zh-TW');
    expect(pickBrowserLang(['zh-MO'], both)).toBe('zh-TW');
    expect(pickBrowserLang(['pt-PT', 'en'], both)).toBe('pt');
  });
});
