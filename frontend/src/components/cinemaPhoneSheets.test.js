import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { compile } from 'svelte/compiler';

const read = (name) => fs.readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');
const player = read('./CinemaPlayer.svelte');
const library = read('./PlayerView.svelte');
const onDemand = read('./watch/OnDemandStreamModal.svelte');
const css = compile(player, { filename: 'CinemaPlayer.svelte', generate: 'client' }).css.code
  .replace(/\/\*[\s\S]*?\*\//g, '')
  .replace(/\.svelte-[a-z0-9]+/g, '')
  .replace(/:where\(\)/g, '');

function rulesFor(selector) {
  return [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)]
    .filter(([, sel]) => sel.split(/,(?![^(]*\))/).some((s) => s.trim() === selector))
    .map(([, , decl]) => decl)
    .join('\n');
}

function expectSheet(page, panel, backdrop) {
  const theater = Number(rulesFor('.cp-shell.cp-mobile-theater').match(/z-index:\s*(\d+)/)[1]);
  const sheet = rulesFor(`.cp-shell.cp-mobile-theater ~ ${panel}`);
  expect(sheet).toMatch(/position:\s*fixed/);
  expect(Number(sheet.match(/z-index:\s*(\d+)/)[1])).toBeGreaterThan(theater);
  expect(rulesFor('.cp-sheet-back')).toMatch(/display:\s*none/);
  expect(rulesFor(`.cp-shell.cp-mobile-theater:has(~ ${panel}) ${backdrop}`)).toMatch(/display:\s*block/);

  // The sheet is matched as a later sibling of the player, so the panel has to stay one.
  const from = page.indexOf('<CinemaPlayer');
  const at = page.indexOf(`class="${panel.slice(1)}"`, from);
  expect(at).toBeGreaterThan(from);
  const between = page.slice(page.indexOf('/>\n', from), at);
  const opened = (between.match(/<(div|form|section)\b/g) || []).length;
  const closed = (between.match(/<\/(div|form|section)>/g) || []).length;
  expect(opened - closed).toBe(1);
}

describe('panels opened from the full-screen phone player', () => {
  it('shows the issue form above the player, with a way to close it', () => {
    expectSheet(library, '.pl-issue-form', '.cp-back-issue');
    expect(player).toMatch(/class="cp-sheet-back cp-back-issue"[^>]*onclick=\{handleReportClick\}/);
  });

  it('shows the issue form of a streamed title above the player too', () => {
    expectSheet(onDemand, '.odm-issue-box', '.cp-back-issue');
  });

  it('shows the sleep timer choices above the player, with a way to close them', () => {
    expectSheet(library, '.pl-sleep-bar', '.cp-back-sleep');
    expect(player).toMatch(/class="cp-sheet-back cp-back-sleep"[^>]*onclick=\{\(\) => onOpenSleepTimer\(\)\}/);
  });

  it('shows why a report failed while the form is still open', () => {
    for (const note of ['.pl-cast-note:has(+ .pl-issue-form)', '.odm-info-note:has(+ .odm-issue-box)']) {
      expect(rulesFor(`.cp-shell.cp-mobile-theater ~ ${note}`)).toMatch(/position:\s*fixed/);
    }
  });
});
