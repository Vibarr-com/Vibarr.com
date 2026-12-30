import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { registerUnsaved, hasUnsaved } from '../lib/unsavedGuard.js';

const view = fs.readFileSync(fileURLToPath(new URL('./RequestOptionsView.svelte', import.meta.url)), 'utf8');

describe('leaving Request Options with unsaved edits', () => {
  let remove = null;
  afterEach(() => {
    remove?.();
    remove = null;
  });

  it('registers its unsaved edits for as long as the screen is open', () => {
    const mount = view.slice(view.indexOf('onMount(() => {'));
    expect(mount.slice(0, mount.indexOf('});'))).toContain('return registerUnsaved(() => dirty);');
    expect(view).toContain("import { registerUnsaved } from '../lib/unsavedGuard.js';");
  });

  it('makes the leave question appear only while something is unsaved', () => {
    let dirty = false;
    remove = registerUnsaved(() => dirty);
    expect(hasUnsaved()).toBe(false);
    dirty = true;
    expect(hasUnsaved()).toBe(true);
    remove();
    remove = null;
    expect(hasUnsaved()).toBe(false);
  });
});
