import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = (file) => readFileSync(fileURLToPath(new URL(`./${file}`, import.meta.url)), 'utf8');

// The page translator rewrites any text that equals a UI word, so a title such as "Up" or a
// folder called "Movies" must sit in an element it skips. Each pattern captures the attributes
// of the tag around one name.
const cases = {
  'LibraryView.svelte': [
    /<span([^>]*)>\{m\.title\}/g, /<strong([^>]*)>\{m\.title\}/g, /<h3([^>]*)>\{m\.title\}/g,
    /<span([^>]*)>\{sr\.title\}/g, /<strong([^>]*)>\{sr\.title\}/g, /<h3([^>]*)>\{sr\.title\}/g,
    /<p class="cd-overview"([^>]*)>/g, /<span class="slot-name"([^>]*)>/g, /<span class="ep-name"([^>]*)>/g,
  ],
  'IptvPanel.svelte': [
    /<strong([^>]*)>\{s\.name\}/g, /<strong([^>]*)>\{#if c\.is_favorite/g, /<span class="gtag"([^>]*)>/g,
    /<span class="now-title"([^>]*)>/g, /<span class="next"([^>]*)>/g, /<span class="g-name"([^>]*)>/g,
    /<strong([^>]*)>\{p\.title\}/g, /applyFilterChange\(\); \}\}([^>]*)>\{g\} /g, /<span([^>]*)>\{initials\(/g,
  ],
  'LibraryExchangeView.svelte': [
    /<strong([^>]*)>\{passPreview\.name\}/g, /<h4([^>]*)>\{peer\.name\}/g, /<strong([^>]*)>\{p\.label/g,
  ],
  'LibraryFolderModal.svelte': [
    /class="lf-row" onclick=\{\(\) => load\(dir\.path\)\}([^>]*)>/g, /onclick=\{\(\) => load\(bc\.path\)\}([^>]*)>/g,
    /<span([^>]*)>\{f\.name\}/g, /<code class="lf-sel"([^>]*)>/g,
  ],
  'LibraryFoldersPanel.svelte': [/<strong([^>]*)>\{r\.label\}/g],
};

describe('names from the library are never run through the page translator', () => {
  for (const [file, patterns] of Object.entries(cases)) {
    it(`${file} marks every name it shows`, () => {
      const page = source(file);
      for (const pattern of patterns) {
        const tags = [...page.matchAll(pattern)].map((m) => m[1]);
        expect(tags.length, `${pattern} is no longer in the page`).toBeGreaterThan(0);
        for (const attrs of tags) expect(attrs, String(pattern)).toContain('data-no-i18n');
      }
    });
  }

  it('still translates the names Vibarr gives a folder or a quality slot itself', () => {
    const page = source('LibraryView.svelte');
    const builtIn = page.match(/const BUILT_IN_SLOTS = (\[.*\]);/)[1].replaceAll("'", '"');
    expect(JSON.parse(builtIn)).toEqual(['Default', 'Best Available', 'Imported']);
    expect(page).toContain('class="slot-name" data-no-i18n={BUILT_IN_SLOTS.includes(sl.label) ? undefined : \'\'}>');
    expect(source('LibraryFoldersPanel.svelte')).toContain("data-no-i18n={r.label === 'Main library' ? undefined : ''}>{r.label}");
  });
});
