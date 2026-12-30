import { describe, it, expect } from 'vitest';
import {
  photoFileUrl,
  albumCoverUrl,
  buildPhotosLibraryQuery,
  buildPhotosRandomQuery,
  shuffleCopy,
} from './photosHelpers.js';

describe('photosHelpers', () => {
  it('builds photo file and download URLs safely', () => {
    expect(photoFileUrl(null)).toBe('');
    expect(photoFileUrl({ root_id: 'r1', rel_path: 'Trips/2026/beach day.jpg' }))
      .toBe('/api/v1/photos/file?root_id=r1&path=Trips%2F2026%2Fbeach+day.jpg');
    expect(photoFileUrl({ root_id: '', rel_path: 'cat.gif' }, { download: true }))
      .toBe('/api/v1/photos/file?path=cat.gif&download=1');
  });

  it('resolves album cover URLs from object or string', () => {
    expect(albumCoverUrl(null)).toBe('');
    expect(albumCoverUrl({ root_id: 'r2', cover: 'a/b.png' }))
      .toBe('/api/v1/photos/file?root_id=r2&path=a%2Fb.png');
    expect(albumCoverUrl({ root_id: 'r2', cover: { root_id: 'r3', rel_path: 'x.webp' } }))
      .toBe('/api/v1/photos/file?root_id=r3&path=x.webp');
  });

  it('builds library and random query strings', () => {
    const libQs = buildPhotosLibraryQuery({
      rootId: 'r1',
      album: 'Vacation',
      kind: 'gif',
      q: '  sunset  ',
      sort: 'random',
      seed: 42,
      offset: 120,
      limit: 60,
    });
    expect(libQs).toBe('root_id=r1&album=Vacation&kind=gif&q=sunset&sort=random&seed=42&offset=120&limit=60');

    const randQs = buildPhotosRandomQuery({ album: 'Pets', kind: 'all', count: 50, seed: 99 });
    expect(randQs).toBe('album=Pets&count=50&seed=99');
  });

  it('shuffles a copy without mutating the source array', () => {
    const orig = [1, 2, 3, 4, 5, 6];
    const out = shuffleCopy(orig);
    expect(out).not.toBe(orig);
    expect(orig).toEqual([1, 2, 3, 4, 5, 6]);
    expect([...out].sort((a, b) => a - b)).toEqual(orig);
  });
});
