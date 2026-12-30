import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { isDerivedCopy } from './convert.js';

const source = readFileSync(new URL('./ConvertEasyMode.svelte', import.meta.url), 'utf8');

/** Runs the screen's own queue button against a server that remembers what it has queued. */
function screen({ files, ticked = [], refuse = [], inCodec = [] }) {
  const start = source.indexOf('  async function queueSelectedConversion()');
  const body = source.slice(start, source.indexOf('\n  }\n', start) + 4);
  const sent = [];
  const queued = [];
  const notices = [];
  const fetch = async (url, init) => {
    const req = JSON.parse(init.body);
    sent.push(req);
    if (refuse.includes(req.rel_path)) return { ok: false, status: 400 };
    if (req.skip_done && queued.includes(req.rel_path)) return { ok: false, status: 409, json: async () => ({ detail: 'already queued' }) };
    if (req.skip_already_target && inCodec.includes(req.rel_path)) return { ok: false, status: 409, json: async () => ({ detail: 'Already encoded in HEVC / x265' }) };
    queued.push(req.rel_path);
    return { ok: true, status: 201 };
  };
  const press = new Function('fetch', 't', 'onNotice', 'reloadTranscodes', 'onOpenQueue', 'state', `
    let { files, selectedRelMap } = state;
    let selectedFiles = files.filter((f) => selectedRelMap[f.rel_path]);
    let effectiveTargets = selectedFiles.length > 0 ? selectedFiles : files;
    let batchQueueing = false, confirmBatchReplace = true, confirmBatchTimer = null;
    const convRule = { target_preset: 'p', replace_original: true, skip_already_target: true };
    const hwFamily = 'auto', mainRootId = 'main';
    ${source.match(/const MAX_BATCH = \d+;/)?.[0] || ''}
    ${body}
    return queueSelectedConversion().then(() => { state.selectedRelMap = selectedRelMap; });
  `);
  const state = { files, selectedRelMap: Object.fromEntries(ticked.map((rel) => [rel, true])) };
  return { press: () => press(fetch, (s) => s, (m) => notices.push(m), async () => {}, () => {}, state), sent, queued, notices, state };
}

const names = Array.from({ length: 30 }, (_, i) => `f${i}.mkv`);
const files = names.map((rel_path) => ({ rel_path }));

describe('converting a folder', () => {
  it('goes on with the files after the first ones on the next press', async () => {
    const s = screen({ files });
    await s.press();
    expect(s.queued).toEqual(names.slice(0, 25));
    expect(s.notices[0]).toContain('press again for the next files');
    await s.press();
    expect(s.queued).toEqual(names);
    expect(s.notices[1]).not.toContain('press again');
  });

  it('asks the server to leave out files that are done', async () => {
    const s = screen({ files: files.slice(0, 1) });
    await s.press();
    expect(s.sent[0]).toMatchObject({ skip_done: true, skip_already_target: true, replace_original: true });
  });

  it('names the setting that left out files in the target codec', async () => {
    const s = screen({ files: files.slice(0, 3), inCodec: ['f0.mkv', 'f1.mkv'] });
    await s.press();
    expect(s.notices[0]).toContain('Skip files already in target codec: 2');
    expect(s.notices[0]).not.toContain('nothing to convert');
  });

  it('keeps the ticks of files that are still to do', async () => {
    const s = screen({ files, ticked: names, refuse: ['f3.mkv'] });
    await s.press();
    expect(Object.keys(s.state.selectedRelMap)).toEqual(['f3.mkv', ...names.slice(26)]);
  });
});

describe('converted copies', () => {
  it('are recognised when they carry a number', () => {
    expect(isDerivedCopy({ name: 'A [Optimized].mp4' })).toBe(true);
    expect(isDerivedCopy({ name: 'A [Optimized 2].mp4' })).toBe(true);
    expect(isDerivedCopy({ name: 'A [Test Sample 3].mp4' })).toBe(true);
    expect(isDerivedCopy({ name: 'Optimized.mkv' })).toBe(false);
  });
});
