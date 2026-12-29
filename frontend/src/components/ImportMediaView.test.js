import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import de from '../lib/locales/de.js';
import * as view from './ImportMediaView.svelte';

const row = (rel_path, already_imported = false) => ({ rel_path, already_imported });

describe('Import Media scan', () => {
  it('asks for the largest scan the server allows', () => {
    const body = view.scanRequest({ sub_path: 'TV', include_creators: false, offline: true });
    expect(body).toEqual({ sub_path: 'TV', include_creators: false, offline: true, max_files: 20000 });
  });

  it('lists files that still need importing before the ones already in the library', () => {
    const rows = view.newFilesFirst([row('a', true), row('b'), row('c', true), row('d')]);
    expect(rows.map((r) => r.rel_path)).toEqual(['b', 'd', 'a', 'c']);
  });
});

describe('Import Media with several library folders', () => {
  const roots = [
    { id: 'main', path: '/data/media' },
    { id: 'disk2', path: '/mnt/disk2/' },
  ];

  it('scans the chosen library folder', () => {
    expect(view.scanTarget(roots, 'disk2', '')).toEqual({ root_id: 'disk2', sub_path: '' });
    expect(view.scanTarget(roots, 'disk2', 'TV')).toEqual({ root_id: 'disk2', sub_path: 'TV' });
  });

  it('finds the library folder a browsed path is in', () => {
    expect(view.scanTarget(roots, 'main', '/mnt/disk2/TV')).toEqual({ root_id: 'disk2', sub_path: 'TV' });
    expect(view.scanTarget(roots, 'main', '/mnt/disk2')).toEqual({ root_id: 'disk2', sub_path: '' });
    expect(view.scanTarget(roots, 'disk2', '/data/media/Movies')).toEqual({ root_id: 'main', sub_path: 'Movies' });
    expect(view.scanTarget(roots, 'main', '/mnt/disk20/TV')).toEqual({ root_id: 'main', sub_path: 'mnt/disk20/TV' });
  });

  it('imports into the folder that was scanned', () => {
    expect(view.importRequest('disk2', [{ rel_path: 'a' }])).toEqual({ root_id: 'disk2', items: [{ rel_path: 'a' }] });
  });
});

describe('Import Media when not every title was looked up', () => {
  const source = readFileSync(new URL('./ImportMediaView.svelte', import.meta.url), 'utf8');
  const start = source.indexOf("{#if tmdbStatus === 'partial'}");

  it('says how to match the rest', () => {
    expect(start).toBeGreaterThan(-1);
    const key = source.slice(start, source.indexOf('{/if}', start)).match(/t\('([^']+)'\)/)?.[1];
    expect(key).toMatch(/import .* then scan again/i);
    expect(de[key]).toBeTruthy();
  });
});
