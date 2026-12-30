import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const localeFiles = import.meta.glob(['../lib/locales/*.js', '!../lib/locales/*.test.js'], { eager: true, import: 'default' });

const scriptOf = (name) => {
  const src = fs.readFileSync(fileURLToPath(new URL(`./${name}.svelte`, import.meta.url)), 'utf8');
  return src.slice(0, src.lastIndexOf('</script>'));
};

describe.each(['SportsEventsView', 'SmartHuntSettingsView', 'ToolsView', 'TmdbPicker'])('%s messages', (name) => {
  const script = scriptOf(name);

  it('go through the translator', () => {
    const rest = script.replace(/\btf?\(\s*'[^'\n]*'/g, 'x(');
    const raw = [...rest.matchAll(/(['"`])[A-Z][^'"`\n]*\.\1/g)].map((m) => m[0]);
    expect(raw).toEqual([]);
  });

  it('are translated in every language', () => {
    const keys = [...script.matchAll(/\btf?\(\s*'([^'\n]*[.?])'/g)].map((m) => m[1]);
    expect(keys.length).toBeGreaterThan(0);
    expect(Object.keys(localeFiles).length).toBe(17);
    for (const [file, map] of Object.entries(localeFiles)) {
      expect(keys.filter((k) => !map[k]), file).toEqual([]);
    }
  });
});
