import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { canSaveSmartHunt } from './SmartHuntSettingsView.svelte';

const view = fs.readFileSync(fileURLToPath(new URL('./SmartHuntSettingsView.svelte', import.meta.url)), 'utf8');

describe('saving Smart Hunt settings', () => {
  it('never saves a form that did not load the stored settings', () => {
    expect(canSaveSmartHunt({ loaded: false, saving: false })).toBe(false);
    expect(canSaveSmartHunt({ loaded: true, saving: true })).toBe(false);
    expect(canSaveSmartHunt({ loaded: true, saving: false })).toBe(true);
  });

  it('checks that before sending anything, and keeps the preview button off until then', () => {
    const save = view.slice(view.indexOf('async function save('));
    expect(save.slice(0, save.indexOf('saving = true;'))).toContain('if (!canSaveSmartHunt({ loaded, saving })) return;');
    const btn = view.slice(view.indexOf('(dirty ? save(false) : loadPreview(true))'));
    expect(btn.slice(0, btn.indexOf('>'))).toContain('!loaded');
  });
});

describe('leaving Smart Hunt settings with unsaved edits', () => {
  it('registers its unsaved edits for as long as the screen is open', () => {
    const mount = view.slice(view.indexOf('onMount(() => {'));
    expect(mount.slice(0, mount.indexOf('});'))).toContain('return registerUnsaved(() => dirty);');
    expect(view).toContain("import { registerUnsaved } from '../lib/unsavedGuard.js';");
  });

  it('asks before the browser tab closes too', () => {
    const win = view.slice(view.indexOf('<svelte:window'));
    expect(win.slice(0, win.indexOf('/>'))).toContain('onbeforeunload={(e) => { if (dirty)');
  });
});
