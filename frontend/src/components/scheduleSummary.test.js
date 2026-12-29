import { describe, it, expect } from 'vitest';
import { friendlySummary } from './scheduleSummary.js';

const id = (s) => s;

describe('scheduled task summaries', () => {
  it('turns raw key=value summaries into plain words', () => {
    expect(friendlySummary('free=1447.8 GB brake=false import=started', id)).toBe('1447.8 GB free');
    expect(friendlySummary('free=3.2 GB brake=true import=idle', id)).toBe('3.2 GB free · Disk space brake on');
    expect(friendlySummary('checked=4 stalled=1 swapped=1 removed=0 errors=0', id)).toBe('4 checked · 1 stalled · 1 swapped');
    expect(friendlySummary('checked=0 stalled=0 swapped=0 removed=2 errors=1', id)).toBe('0 checked · 2 removed · 1 errors');
  });

  it('does not show internal names', () => {
    expect(friendlySummary('swaparr disabled', id)).toBe('Queue Guard is off');
    expect(friendlySummary('skipped: low disk safety brake active', id)).toBe('Skipped: low disk space');
    expect(friendlySummary('skipped: queue paused', id)).toBe('Skipped: downloads are paused');
    expect(friendlySummary('skipped: quiet hours active (01:00–07:00)', id)).toBe('Skipped: quiet hours (01:00–07:00)');
  });

  it('passes other text through unchanged', () => {
    expect(friendlySummary('created vibarr-2026.db (512 KB)', id)).toBe('created vibarr-2026.db (512 KB)');
    expect(friendlySummary('', id)).toBe('');
  });
});
