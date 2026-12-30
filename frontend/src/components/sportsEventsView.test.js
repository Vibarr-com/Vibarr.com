import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import de from '../lib/locales/de.js';

const read = (name) => fs.readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');

describe('what adding a sports event does', () => {
  it('leaves the search to the owner instead of promising one', () => {
    const intro = read('./SportsEventsView.svelte').match(/<p class="view-intro">([^<]*)<\/p>/)?.[1] || '';
    expect(intro).not.toContain('Vibarr searches');
    expect(intro).toContain('search your indexers, pick one');
    expect(de).toHaveProperty([intro]);
    const desc = read('./WorkspaceModeWizard.svelte').match(/key: 'module_sports'[^\n]* desc: '([^']*)'/)?.[1] || '';
    expect(desc).not.toMatch(/automatically/);
    expect(de).toHaveProperty([desc]);
  });
});
