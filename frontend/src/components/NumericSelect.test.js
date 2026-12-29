import { describe, it, expect } from 'vitest';
import { typedValue } from './NumericSelect.svelte';

describe('typing a custom number', () => {
  it('leaves the box alone until the digits reach the allowed range', () => {
    const seen = ['8', '80', '808', '8080'].map((raw) => typedValue(raw, 1024, 65535));
    expect(seen).toEqual([null, null, null, 8080]);
  });

  it('does not jump to the highest value while a year is being typed', () => {
    const seen = ['1', '19', '198', '1987'].map((raw) => typedValue(raw, 1900, 2100));
    expect(seen).toEqual([null, null, null, 1987]);
  });

  it('ignores an empty box, text and numbers above the range', () => {
    expect(typedValue('', 0, 10)).toBe(null);
    expect(typedValue('abc', 0, 10)).toBe(null);
    expect(typedValue('11', 0, 10)).toBe(null);
    expect(typedValue('10', 0, 10)).toBe(10);
  });
});
