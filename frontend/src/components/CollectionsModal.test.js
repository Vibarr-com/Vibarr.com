import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

const source = readFileSync(new URL('./CollectionsModal.svelte', import.meta.url), 'utf8');
const ast = parse(source, { modern: true });
const style = source.slice(source.indexOf('<style>'));

function functionSource(name) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
  return node ? source.slice(node.start, node.end) : '';
}

describe('entries of a franchise', () => {
  function keys(parts) {
    const ctx = vm.createContext({});
    vm.runInContext(functionSource('partKey'), ctx);
    return parts.map((p, i) => ctx.partKey(p, i));
  }

  it('gives every entry its own key when several have no TMDB id', () => {
    const got = keys([{ tmdb_id: 0, title: 'A' }, { tmdb_id: 0, title: 'B' }, { tmdb_id: 603, title: 'C' }]);
    expect(new Set(got).size).toBe(3);
  });

  it('keeps the key of an entry with a TMDB id stable when the list is filtered', () => {
    expect(keys([{ tmdb_id: 603 }])[0]).toBe(keys([{ tmdb_id: 1 }, { tmdb_id: 603 }])[1]);
  });

  it('lists entries by that key', () => {
    expect(source).toContain('{#each visibleParts as part, i (partKey(part, i))}');
  });

  it('does not offer a request for an entry that cannot be requested', () => {
    expect(source).toMatch(/\{:else if part\.tmdb_id > 0\}\s*<button[^>]*class="col-act amber"/);
    expect(source).not.toMatch(/\{:else\}\s*<button[^>]*class="col-act amber"/);
  });
});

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

describe('franchise window on a phone', () => {
  const phone = media('(max-width: 640px)');

  it.each(['.col-close', '.col-tab', '.col-act', '.back-btn', '.col-s-in'])('makes %s at least 40px tall', (sel) => {
    const rule = new RegExp(`${sel.replace('.', '\\.')}\\s*\\{[^}]*(min-)?height:\\s*40px`);
    expect(phone).toMatch(rule);
  });

  it('gives the filter box the full row and a font size that does not zoom the page', () => {
    expect(phone).toMatch(/\.col-search\s*\{[^}]*width:\s*100%/);
    expect(phone).toMatch(/\.col-s-in\s*\{[^}]*font-size:\s*16px/);
  });

  it('lets a long action label wrap instead of spilling out of its button', () => {
    expect(style).toMatch(/\.col-act\s*\{[^}]*min-height:\s*27px/);
    expect(style).not.toMatch(/\.col-act\s*\{[^}]*[^-]height:\s*27px/);
  });
});

describe('franchise window wording', () => {
  const codes = ['cs', 'de', 'es', 'fr', 'hu', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'sv', 'tr', 'uk', 'zh-CN', 'zh-TW'];
  const keys = [...new Set([...source.matchAll(/\btf?\(\s*'((?:[^'\\]|\\.)*)'/g)].map((m) => m[1]))];

  it.each(codes)('has every sentence of the window in %s', async (code) => {
    const table = (await import(`../lib/locales/${code}.js`)).default;
    expect(keys.length).toBeGreaterThan(20);
    expect(keys.filter((k) => typeof table[k] !== 'string' || !table[k])).toEqual([]);
  });
});
