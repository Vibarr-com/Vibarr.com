import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./SupportBundleModal.svelte', import.meta.url), 'utf8');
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

describe('support bundle window on a phone', () => {
  const phone = media('(max-width: 640px)');

  it('wraps the footer and lets a long download label break inside its button', () => {
    expect(phone).toMatch(/\.sb-footer\s*\{[^}]*flex-wrap:\s*wrap/);
    expect(phone).toMatch(/\.sb-footer button\s*\{[^}]*white-space:\s*normal[^}]*min-height:\s*40px/);
  });

  it('makes the close button and the tabs at least 40px tall', () => {
    expect(phone).toMatch(/\.sb-close\s*\{[^}]*width:\s*40px;\s*height:\s*40px/);
    expect(phone).toMatch(/\.sb-tab\s*\{[^}]*min-height:\s*40px/);
  });

  it('keeps the footer on screen when the screen is short', () => {
    expect(media('(max-height: 560px)')).toMatch(/\.sb-body\s*\{[^}]*min-height:\s*96px/);
  });
});

describe('support bundle doctor tab', () => {
  it('says so when there are no checks instead of showing a blank panel', () => {
    expect(source).toMatch(/\{:else\}\s*<div class="sb-empty">\{t\('No health checks to show\.'\)\}<\/div>\s*\{\/each\}/);
  });
});

describe('support bundle window wording', () => {
  const codes = ['cs', 'de', 'es', 'fr', 'hu', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'sv', 'tr', 'uk', 'zh-CN', 'zh-TW'];
  const keys = [
    ...new Set(
      [...source.matchAll(/(?:\bt\(\s*|label: |\|\| |apiErrorMessage\(err, )'((?:[^'\\]|\\.)*)'/g)].map((m) => m[1]).filter(Boolean)
    ),
  ];

  it.each(codes)('has every sentence of the window in %s', async (code) => {
    const table = (await import(`../lib/locales/${code}.js`)).default;
    expect(keys.length).toBeGreaterThan(20);
    expect(keys.filter((k) => typeof table[k] !== 'string' || !table[k])).toEqual([]);
  });
});
