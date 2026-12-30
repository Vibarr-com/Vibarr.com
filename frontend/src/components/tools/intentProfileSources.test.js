import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./IntentProfileBuilder.svelte', import.meta.url), 'utf8');

function tick(start, ...clicks) {
  const all = source.match(/const ALL_SOURCES = [^;]*;/)[0];
  const fn = source.match(/\n  function toggleSource\(s\) \{[\s\S]*?\n  \}\n/)[0];
  return new Function('pbSources', 'clicks', `${all}${fn}clicks.forEach(toggleSource); return pbSources;`)(start, clicks);
}

describe('preferred sources in the profile builder', () => {
  it('puts a newly ticked source at its place in the quality order, not last', () => {
    expect(tick(['web-dl', 'bluray'], 'remux')).toEqual(['remux', 'web-dl', 'bluray']);
    expect(tick([], 'hdtv', 'web-dl', 'remux', 'bluray')).toEqual(['remux', 'bluray', 'web-dl', 'hdtv']);
  });

  it('gives the same order back after unticking and ticking again', () => {
    expect(tick(['remux', 'bluray', 'web-dl'], 'bluray', 'bluray')).toEqual(['remux', 'bluray', 'web-dl']);
  });

  it('shows the place of each ticked source, so a saved order can be seen', () => {
    expect(source).toMatch(/\{pbSources\.indexOf\(s\) \+ 1\}/);
    expect(source).toContain("t('1 = first choice')");
  });
});
