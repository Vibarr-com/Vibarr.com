import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const view = fs.readFileSync(fileURLToPath(new URL('./RootFoldersView.svelte', import.meta.url)), 'utf8');

describe('leaving Root Folders with unsaved folders', () => {
  it('registers its unsaved edits for as long as the screen is open', () => {
    expect(view).toContain("import { registerUnsaved } from '../lib/unsavedGuard.js';");
    const mount = view.slice(view.indexOf('onMount(() => {'));
    const body = mount.slice(0, mount.indexOf('\n  });'));
    expect(body).toContain('loadSettings()');
    expect(body).toContain('return registerUnsaved(() => dirty);');
  });
});

describe('Re-Check Paths', () => {
  it('checks the folders on screen instead of the click itself', () => {
    expect(view).not.toMatch(/onclick=\{validateBoth\}/);
    expect(view).toMatch(/onclick=\{\(\) => validateBoth\(\)\}/);
  });
});
