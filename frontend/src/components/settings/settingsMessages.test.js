import { describe, it, expect } from 'vitest';
import { readFileSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (path) => readFileSync(fileURLToPath(new URL(path, import.meta.url)), 'utf8');
const localeDir = new URL('../../lib/locales/', import.meta.url);
const locales = {};
for (const file of readdirSync(fileURLToPath(localeDir))) {
  if (file.endsWith('.js') && !file.endsWith('.test.js')) {
    locales[file] = (await import(/* @vite-ignore */ fileURLToPath(new URL(file, localeDir)))).default;
  }
}

const panels = [
  'DownloadClientDrawer', 'ExternalCoolOffCard', 'IndexersSettings',
  'McpSettings', 'ReverseProxyCard', 'TwoFactorCard',
];

const shown = /onNotice\?\.\(|\b(err|loadError|hostingLoadError|mcpTestOutput) = |detail: |<h3>\{|^\s+[?:] [`t]/;

// English left in a line once the translated texts are taken out.
function untranslated(line) {
  const rest = line.replace(/\btf?\((?:[\w.]+ \|\| )?(['"])(?:(?!\1)[^\\]|\\.)*\1/g, '');
  return /['"`][^'"`]*[A-Za-z]{2} [A-Za-z]{2}|`[A-Z][a-z]+:? \$\{|" [a-z]{2,}/.test(rest);
}

describe('messages on the settings pages', () => {
  it.each(panels)('%s translates every message it shows', (panel) => {
    const lines = read(`./${panel}.svelte`).split('\n').filter((l) => shown.test(l));
    expect(lines.length).toBeGreaterThan(0);
    expect(lines.filter(untranslated)).toEqual([]);
  });

  it.each(panels)('%s has its messages in every language', (panel) => {
    const keys = [...read(`./${panel}.svelte`).matchAll(/\btf?\((?:[\w.]+ \|\| )?'((?:[^'\\]|\\.)+)'/g)]
      .map((m) => m[1].replace(/\\'/g, "'"));
    expect(Object.keys(locales)).toHaveLength(17);
    const missing = Object.entries(locales)
      .flatMap(([file, map]) => keys.filter((k) => !map[k]).map((k) => `${file}: ${k}`));
    expect(missing).toEqual([]);
  });
});
