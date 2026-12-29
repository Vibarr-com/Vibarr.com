import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./EditionPickerPill.svelte', import.meta.url)), 'utf8');

describe('edition picker on a touch screen', () => {
  it('makes each edition at least 40px tall, also in the compact bar', () => {
    const touch = source.match(/@media \(pointer: coarse\) \{([\s\S]*?)\n  \}/)?.[1] || '';
    expect(touch).toMatch(/\.epp-pill,\s*\.epp-bar\.compact \.epp-pill \{\s*min-height: 40px;/);
  });
});
