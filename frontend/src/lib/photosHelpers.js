// @ts-check
import { apiUrl } from './base.js';

/**
 * Build the file URL for a photo or GIF item.
 *
 * @param {{ root_id?: string, rel_path?: string } | null | undefined} item
 * @param {{ download?: boolean }} [opts]
 * @returns {string}
 */
export function photoFileUrl(item, { download = false } = {}) {
  if (!item?.rel_path) return '';
  const params = new URLSearchParams();
  if (item.root_id) params.set('root_id', String(item.root_id));
  params.set('path', String(item.rel_path));
  if (download) params.set('download', '1');
  return apiUrl(`/api/v1/photos/file?${params.toString()}`);
}

/**
 * Resolve the cover image URL for an album summary.
 *
 * @param {{ root_id?: string, cover?: string | { root_id?: string, rel_path?: string } | null } | null | undefined} album
 * @returns {string}
 */
export function albumCoverUrl(album) {
  if (!album?.cover) return '';
  if (typeof album.cover === 'string') {
    return photoFileUrl({ root_id: album.root_id || '', rel_path: album.cover });
  }
  return photoFileUrl({
    root_id: album.cover.root_id || album.root_id || '',
    rel_path: album.cover.rel_path || '',
  });
}

/**
 * Build query string for GET /api/v1/photos/library.
 *
 * @param {{
 *   rootId?: string,
 *   album?: string,
 *   kind?: string,
 *   q?: string,
 *   sort?: string,
 *   seed?: number | string,
 *   offset?: number,
 *   limit?: number,
 * }} opts
 * @returns {string}
 */
export function buildPhotosLibraryQuery({
  rootId = '',
  album = '',
  kind = 'all',
  q = '',
  sort = 'newest',
  seed = '',
  offset = 0,
  limit = 120,
} = {}) {
  const params = new URLSearchParams();
  if (rootId) params.set('root_id', rootId);
  if (album) params.set('album', album);
  if (kind && kind !== 'all') params.set('kind', kind);
  if (q.trim()) params.set('q', q.trim());
  if (sort) params.set('sort', sort);
  if (seed !== '' && seed !== null && seed !== undefined) params.set('seed', String(seed));
  params.set('offset', String(Math.max(0, Number(offset) || 0)));
  params.set('limit', String(Math.max(1, Number(limit) || 120)));
  return params.toString();
}

/**
 * Build query string for GET /api/v1/photos/random.
 *
 * @param {{
 *   rootId?: string,
 *   album?: string,
 *   kind?: string,
 *   count?: number,
 *   seed?: number | string,
 * }} opts
 * @returns {string}
 */
export function buildPhotosRandomQuery({
  rootId = '',
  album = '',
  kind = 'all',
  count = 60,
  seed = '',
} = {}) {
  const params = new URLSearchParams();
  if (rootId) params.set('root_id', rootId);
  if (album) params.set('album', album);
  if (kind && kind !== 'all') params.set('kind', kind);
  params.set('count', String(Math.max(1, Number(count) || 60)));
  if (seed !== '' && seed !== null && seed !== undefined) params.set('seed', String(seed));
  return params.toString();
}

/**
 * Return a new Fisher-Yates shuffled copy of a list.
 *
 * @template T
 * @param {readonly T[]} list
 * @returns {T[]}
 */
export function shuffleCopy(list) {
  const out = [...list];
  for (let i = out.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [out[i], out[j]] = [out[j], out[i]];
  }
  return out;
}
