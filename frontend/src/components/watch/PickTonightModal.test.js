import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./PickTonightModal.svelte', import.meta.url)), 'utf8');
const budgets = new Function(`return ${source.match(/const TIME_BUDGETS = (\[[\s\S]*?\n {2}\]);/)[1]}`)();

describe('time budgets', () => {
  // The server only takes a longest length, so no choice may promise a shortest one.
  it('never promises a minimum length', () => {
    expect(budgets.filter((b) => b.label.includes('+'))).toEqual([]);
    expect(budgets.find((b) => b.maxMin === 240).label).toBe('Movie up to 4h');
  });
});
