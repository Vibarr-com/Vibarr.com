import { describe, it, expect } from 'vitest';
import { supersededDownloads } from './format.js';

describe('history rows replaced by a later download', () => {
  const rows = [
    { id: 94, state: 'imported', title_id: 27, episode_id: 370 },
    { id: 92, state: 'failed', title_id: 27, episode_id: 370 },
    { id: 91, state: 'failed', title_id: 27, episode_id: 369 },
    { id: 90, state: 'imported', title_id: 16, slot_id: 9 },
    { id: 89, state: 'imported', title_id: 16, slot_id: 9 },
    { id: 88, state: 'imported', title_id: 26, slot_id: 19 },
    { id: 87, state: 'failed', title_id: 24, slot_id: 18 },
    { id: 86, state: 'imported', title_id: 24, slot_id: 18 },
    { id: 85, state: 'imported' },
  ];
  const out = supersededDownloads(rows);

  it('marks an older import of the same version or episode as replaced', () => {
    expect(out.get(89)).toBe('replaced');
    expect(out.has(90)).toBe(false);
    expect(out.has(88)).toBe(false);
  });

  it('marks a failure that a later import fixed', () => {
    expect(out.get(92)).toBe('fixed');
  });

  it('leaves failures with no later import and rows with no target alone', () => {
    expect(out.has(91)).toBe(false);
    expect(out.has(87)).toBe(false);
    expect(out.has(86)).toBe(false);
    expect(out.has(85)).toBe(false);
  });
});
