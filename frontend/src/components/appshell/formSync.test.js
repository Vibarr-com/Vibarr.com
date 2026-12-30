import { describe, it, expect } from 'vitest';
import { mergeUntouched } from './formSync.js';

describe('settings form kept in line with the server', () => {
  const loaded = { download_limit_kbps: 0, max_peers_per_torrent: 50, enable_pex: true };

  it('takes a value changed elsewhere for a field the user left alone', () => {
    const form = { ...loaded, max_peers_per_torrent: 88 };
    const live = { ...loaded, download_limit_kbps: 2048 };
    expect(mergeUntouched(form, loaded, live)).toEqual({ download_limit_kbps: 2048, max_peers_per_torrent: 88, enable_pex: true });
  });

  it('keeps the user edit when the same field also changed elsewhere', () => {
    const form = { ...loaded, download_limit_kbps: 500 };
    const live = { ...loaded, download_limit_kbps: 2048 };
    expect(mergeUntouched(form, loaded, live).download_limit_kbps).toBe(500);
  });

  it('leaves the form alone without a loaded or live copy and ignores unknown server fields', () => {
    const form = { ...loaded, enable_pex: false };
    expect(mergeUntouched(form, null, loaded)).toEqual(form);
    expect(mergeUntouched(form, loaded, null)).toEqual(form);
    expect(mergeUntouched(form, loaded, { ...loaded, extra: 1 })).toEqual(form);
  });
});
