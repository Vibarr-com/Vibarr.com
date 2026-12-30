import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const view = fs.readFileSync(fileURLToPath(new URL('./QueueGuardView.svelte', import.meta.url)), 'utf8');

describe('leaving Queue Guard with an unsaved policy', () => {
  it('registers its unsaved edits for as long as the screen is open', () => {
    expect(view).toContain("import { registerUnsaved } from '../lib/unsavedGuard.js';");
    const mount = view.slice(view.indexOf('onMount(() => {'));
    const body = mount.slice(0, mount.indexOf('});'));
    expect(body).toContain('loadAll();');
    expect(body).toContain('return registerUnsaved(policyDirty);');
  });

  it('compares the edited policy with the saved one field by field', () => {
    const start = view.indexOf('function policyDirty()');
    expect(start).toBeGreaterThan(-1);
    const src = view.slice(start, view.indexOf('\n  }\n', start) + 4);
    const policyDirty = new Function('cfg', 'savedCfg', `${src}\n return policyDirty();`);
    expect(policyDirty(null, null)).toBe(false);
    expect(policyDirty({ dry_run: true }, null)).toBe(false);
    const saved = { enabled: true, dry_run: true, max_strikes: 3, protect_categories: ['tv'] };
    expect(policyDirty({ protect_categories: ['tv'], max_strikes: 3, dry_run: true, enabled: true }, saved)).toBe(false);
    expect(policyDirty({ ...saved, dry_run: false }, saved)).toBe(true);
    expect(policyDirty({ ...saved, protect_categories: ['tv', 'movies'] }, saved)).toBe(true);
  });
});

describe('suggested extensions to block', () => {
  it('never offers file types that ordinary good downloads contain', () => {
    const suggested = view.match(/const SUGGESTED_EXTS = \[([^\]]*)\]/)[1];
    const example = view.match(/id="qg-extra-ext"[^>]* placeholder="([^"]*)"/)[1];
    for (const ext of ['.rar', '.zip', '.nfo']) {
      expect(suggested).not.toContain(`'${ext}'`);
      expect(example.split(/[\s,]+/)).not.toContain(ext);
    }
  });
});
