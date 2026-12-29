import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import de from '../lib/locales/de.js';

const source = fs.readFileSync(fileURLToPath(new URL('./CreatorChannelsView.svelte', import.meta.url)), 'utf8');
const script = source.slice(0, source.indexOf('</script>'));
const markup = source.slice(source.indexOf('</script>'), source.indexOf('<style>'));

describe('creator channels in another language', () => {
  it('every message goes through the translations', () => {
    const calls = [...script.matchAll(/onNotice\?\.\(\s*(\S{1,12})/g)].map((m) => m[1]);
    expect(calls.length).toBeGreaterThan(15);
    expect(calls.filter((c) => !/^(t|tf)\(/.test(c) && !c.startsWith('watchKind'))).toEqual([]);
  });

  it('every sentence handed to the translations exists in them', () => {
    const lower = new Set(Object.keys(de).map((k) => k.toLowerCase()));
    const used = [...source.matchAll(/\btf?\((?:[a-z.]+ \|\| )?'([^']+)'/g)].map((m) => m[1]);
    expect(used).toContain('Network error removing channel.');
    expect(used.filter((k) => !lower.has(k.toLowerCase()))).toEqual([]);
  });

  it('counts are whole translated sentences', () => {
    expect(markup.replace(/'[^'\n]*'/g, '')).not.toMatch(/\} (videos indexed|archived|indexed)\b/);
    expect(script).not.toMatch(/label: '\d+ videos/);
    for (const state of ['syncing', 'archiving', 'archived']) expect(de).toHaveProperty(state);
  });
});

describe('what following a creator does', () => {
  const wizard = fs.readFileSync(fileURLToPath(new URL('./WorkspaceModeWizard.svelte', import.meta.url)), 'utf8');

  it('does not promise downloads that only start with a press of Archive', () => {
    const intro = markup.match(/<p class="view-intro">([^<]*)<\/p>/)?.[1] || '';
    expect(intro).not.toMatch(/automatically/);
    expect(intro).toContain('press Archive');
    expect(de).toHaveProperty([intro]);
    const desc = wizard.match(/key: 'module_creators'[^\n]* desc: '([^']*)'/)?.[1] || '';
    expect(desc).not.toMatch(/auto/i);
    expect(de).toHaveProperty([desc]);
  });
});
