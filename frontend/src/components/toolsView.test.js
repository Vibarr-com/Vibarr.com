import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./ToolsView.svelte', import.meta.url), 'utf8');

const reply = (body) => ({ ok: true, json: async () => body });

/** Runs the screen's own library loader against the given server answers. */
async function load({ files, labels, roots }) {
  const start = source.indexOf('  async function loadMediaLab()');
  const body = source.slice(start, source.indexOf('\n  }\n', start) + 4);
  const answers = {
    '/api/v1/player/library': reply({ media_dir: '/media', root_labels: labels, files }),
    '/api/v1/media/transcodes?limit=50': reply([]),
    '/api/v1/media/library-browse': reply({ folders: [] }),
    '/api/v1/library/roots': roots ? reply({ roots }) : { ok: false, json: async () => ({}) },
  };
  const run = new Function('fetch', 'user', 'onNotice', 't', `
    let mediaLabLoadSeq = 0, transcodeLoadSeq = 0, mediaDir = '', libraryFiles = [], otherFoldersHidden = false, mainRootId = '';
    let transcodes = [], rootFolders = [], selectedFolder = '', advFolder = '';
    ${body}
    return loadMediaLab().then(() => ({ libraryFiles, otherFoldersHidden, mainRootId }));
  `);
  return run(async (url) => answers[url], { role: 'owner' }, () => {}, (s) => s);
}

const main = { rel_path: 'Dune (2021)/Dune (2021).mkv', root_id: 'root-a', size: 1 };
const second = { rel_path: 'Dune (2021)/Dune (2021).mkv', root_id: 'root-b', size: 2 };
const labels = { 'root-a': 'Main library', 'root-b': 'Drive 2' };
const roots = [{ id: 'root-a', is_main: true }, { id: 'root-b', is_main: false }];

describe('files offered for conversion', () => {
  it('lists only the main library folder, the one conversions run in', async () => {
    expect(await load({ files: [main, second], labels, roots })).toEqual({ libraryFiles: [main], otherFoldersHidden: true, mainRootId: 'root-a' });
  });

  it('lists nothing from the second folder when the main one is empty', async () => {
    expect((await load({ files: [second], labels, roots })).libraryFiles).toEqual([]);
  });

  it('offers no file when it cannot tell which folder is the main one', async () => {
    expect((await load({ files: [main, second], labels, roots: null })).libraryFiles).toEqual([]);
  });

  it('lists every file when there is one folder', async () => {
    expect(await load({ files: [main], labels: { 'root-a': 'Main library' }, roots: null })).toEqual({ libraryFiles: [main], otherFoldersHidden: false, mainRootId: '' });
  });
});

describe('space saved so far', () => {
  const start = source.indexOf('  const totalSavedBytes = $derived.by(');
  const code = source.slice(start, source.indexOf('\n  );\n', start) + 5).replace('$derived.by(', '((f) => f())(');
  const saved = (transcodes) => new Function('transcodes', `${code}\nreturn totalSavedBytes;`)(transcodes);
  const done = { state: 'completed', size_before_bytes: 60, size_after_bytes: 20, replace_original: true };

  it('counts a conversion that replaced its original', () => {
    expect(saved([done])).toBe(40);
  });

  it('counts nothing for a test sample, a safe copy or a kept original', () => {
    expect(saved([
      { ...done, replace_original: false, sample_duration_s: 30 },
      { ...done, sample_duration_s: 30 },
      { ...done, replace_original: false },
      { ...done, outcome: 'original_kept' },
    ])).toBe(0);
  });
});
