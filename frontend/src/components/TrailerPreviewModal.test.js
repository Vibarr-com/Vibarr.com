import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./TrailerPreviewModal.svelte', import.meta.url), 'utf8');
const style = source.slice(source.indexOf('<style>'));

/** Rules inside the first media block that starts with the given condition. */
function media(condition) {
  const start = style.indexOf(`@media ${condition} {`);
  if (start < 0) return '';
  let depth = 0;
  for (let i = style.indexOf('{', start); i < style.length; i++) {
    if (style[i] === '{') depth++;
    else if (style[i] === '}' && --depth === 0) return style.slice(start, i + 1);
  }
  return '';
}

describe('trailer preview on a small screen', () => {
  it('marks the stage as playing only while the player is shown', () => {
    expect(source).toMatch(/class="tpm-stage"\s+class:is-playing=\{playing\}/);
    expect(source).toContain('const playing = $derived(!loading && !errorMsg && Boolean(trailer) && consentGranted);');
  });

  it('lets the consent card grow so the load button is never cut off', () => {
    const narrow = media('(max-width: 900px)');
    expect(narrow).toMatch(/\.tpm-stage:not\(\.is-playing\)\s*\{[^}]*aspect-ratio:\s*auto/);
  });

  it('scrolls inside the window when the screen is short', () => {
    expect(style).toMatch(/\.tpm-dialog\s*\{[^}]*max-height:\s*calc\(100dvh - 32px\)[^}]*overflow-y:\s*auto/);
  });

  it('gives the close button and the YouTube link a 40px touch target', () => {
    const phone = media('(max-width: 640px)');
    expect(phone).toMatch(/\.tpm-close\s*\{[^}]*width:\s*40px;\s*height:\s*40px/);
    expect(phone).toMatch(/\.tpm-ext-link\s*\{[^}]*height:\s*40px/);
  });
});

describe('trailer preview wording', () => {
  const codes = ['cs', 'de', 'es', 'fr', 'hu', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'sv', 'tr', 'uk', 'zh-CN', 'zh-TW'];
  const keys = [...new Set([...source.matchAll(/\bt\(\s*'((?:[^'\\]|\\.)*)'\s*\)/g)].map((m) => m[1]))];

  it.each(codes)('has every sentence of the window in %s', async (code) => {
    const table = (await import(`../lib/locales/${code}.js`)).default;
    expect(keys.length).toBeGreaterThan(10);
    expect(keys.filter((k) => typeof table[k] !== 'string' || !table[k])).toEqual([]);
  });
});
