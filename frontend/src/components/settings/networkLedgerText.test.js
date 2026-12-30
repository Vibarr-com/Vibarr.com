import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./SecuritySettings.svelte', import.meta.url)), 'utf8');
const modules = import.meta.glob(['../../lib/locales/*.js', '!../../lib/locales/*.test.js'], { eager: true });
const text = source.match(/<h3>Network Ledger<\/h3>\s*<p class="sub">([^<]*)<\/p>/)?.[1] || '';

describe('network ledger text', () => {
  it('names every host contacted without any setup, in every language', () => {
    const maps = Object.entries(modules);
    expect(maps.length).toBe(17);
    const hosts = ['api.themoviedb.org', 'image.tmdb.org', 'itunes.apple.com', 'vibarr.com', 'github.com'];
    for (const host of hosts) expect(text).toContain(host);
    for (const [file, mod] of maps) {
      const said = /** @type {any} */ (mod).default[text] || '';
      for (const host of hosts) expect(said, file).toContain(host);
    }
  });

  it('calls the settings page what its heading says, in every language', () => {
    for (const [file, mod] of Object.entries(modules)) {
      const map = /** @type {any} */ (mod).default;
      expect(map[text], file).toContain(`→ ${map.General}`);
    }
  });

  it('says where the update check is switched off', () => {
    expect(text).toMatch(/check for updates, which you can switch off under Settings → General/);
  });
});
