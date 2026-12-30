import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./UpdateAvailableModal.svelte', import.meta.url)), 'utf8');

describe('update window layout', () => {
  it('wraps a summary that has no spaces instead of widening the window', () => {
    const rule = source.match(/\.up-summary p \{([^}]*)\}/)?.[1] || '';
    expect(rule).toMatch(/overflow-wrap:\s*anywhere/);
  });
});
