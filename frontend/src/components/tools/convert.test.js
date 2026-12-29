import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { outputContainer, streamSelection, tickAudio, tickedAudio, tickedSubs } from './convert.js';

const audio = [{ index: 1, language: 'eng' }, { index: 2, language: 'jpn' }];
const subtitles = [
  { index: 3, codec: 'subrip', language: 'eng', image_based: false },
  { index: 4, codec: 'hdmv_pgs_subtitle', language: 'eng', image_based: true },
];
const mkv = { id: 'custom-mkv', container: 'mkv' };
const mp4 = { id: 'custom-mp4', container: 'mp4' };
const clean = { id: 'strip-non-english', container: 'mkv', audio_action: 'keep_eng_only', subtitle_mode: 'english_only' };
const oneTrack = { id: '1080p-h264-compat', container: 'mp4' };
const pick = (over) => streamSelection({ audio, subtitles, selectedAudio: {}, selectedSubs: {}, preset: mkv, ...over });
const indexes = (list) => list.map((s) => s.index);

describe('inspector track selection', () => {
  it('names every ticked track even when nothing was changed', () => {
    expect(pick({})).toEqual({ blocked: '', body: { audio_streams: [1, 2], subtitle_streams: [3, 4] } });
    expect(pick({ preset: mp4 })).toEqual({ blocked: '', body: { audio_streams: [1, 2], subtitle_streams: [3] } });
  });

  it('names the tracks that are shown as ticked, for every profile and every set of ticks', () => {
    const tickSets = [{}, { 1: false }, { 2: false }, { 1: true, 2: true }, { 1: false, 2: true }];
    const subSets = [{}, { 3: false }, { 4: true }, { 3: true, 4: true }];
    for (const preset of [mkv, mp4, clean, oneTrack, undefined]) {
      for (const selectedAudio of tickSets) {
        for (const selectedSubs of subSets) {
          const got = pick({ preset, selectedAudio, selectedSubs });
          if (got.blocked) continue;
          const shownSubs = indexes(tickedSubs(subtitles, selectedSubs, preset, outputContainer(preset, '')));
          expect(got.body.audio_streams).toEqual(indexes(tickedAudio(audio, selectedAudio, preset)));
          expect(got.body.subtitle_streams ?? []).toEqual(shownSubs);
        }
      }
    }
  });

  it('unticks other languages on screen for an English-only profile, and keeps one the user ticks', () => {
    const subs = [{ index: 3, language: 'jpn' }, { index: 4, language: 'jpn', forced: true }, { index: 5, language: 'eng' }];
    expect(indexes(tickedAudio(audio, {}, clean))).toEqual([1]);
    expect(indexes(tickedSubs(subs, {}, clean, 'mkv'))).toEqual([4, 5]);
    expect(pick({ preset: clean, subtitles: subs }).body).toEqual({ audio_streams: [1], subtitle_streams: [4, 5] });
    expect(pick({ preset: clean, subtitles: subs, selectedAudio: { 2: true } }).body.audio_streams).toEqual([1, 2]);
  });

  it('keeps every track ticked when an English-only profile finds no English audio', () => {
    expect(pick({ preset: clean, audio: [{ index: 1, language: 'jpn' }], subtitles: [] }).body).toEqual({ audio_streams: [1] });
  });

  it('shows one ticked track for the profile that writes only one', () => {
    const tracks = [{ index: 1 }, { index: 2, default: true }, { index: 3 }];
    expect(indexes(tickedAudio(tracks, {}, oneTrack))).toEqual([2]);
    expect(indexes(tickedAudio(tracks, { 1: true, 3: true }, oneTrack))).toEqual([1]);
    let ticks = tickAudio({}, 3, true, oneTrack);
    expect(indexes(tickedAudio(tracks, ticks, oneTrack))).toEqual([3]);
    ticks = tickAudio(ticks, 1, true, oneTrack);
    expect(indexes(tickedAudio(tracks, ticks, oneTrack))).toEqual([1]);
    expect(pick({ preset: oneTrack, audio: tracks, subtitles: [], selectedAudio: ticks }).body).toEqual({ audio_streams: [1] });
    expect(tickAudio({ 1: true }, 2, true, mkv)).toEqual({ 1: true, 2: true });
  });

  it('never shows an image subtitle as kept in an MP4', () => {
    expect(indexes(tickedSubs(subtitles, { 4: true }, mp4, 'mp4'))).toEqual([3]);
    expect(indexes(tickedSubs(subtitles, {}, mkv, 'mkv'))).toEqual([3, 4]);
  });

  it('refuses an empty list, which the server reads as keep all', () => {
    expect(pick({ selectedAudio: { 1: false, 2: false } })).toEqual({ blocked: 'audio', body: {} });
    expect(pick({ selectedSubs: { 3: false, 4: false } })).toEqual({ blocked: 'subs', body: {} });
    expect(pick({ preset: mp4, selectedSubs: { 3: false } }).blocked).toBe('subs');
  });

  it('needs no subtitle list when the profile keeps none by itself', () => {
    expect(pick({ preset: { container: 'mkv', subtitle_mode: 'drop' } })).toEqual({ blocked: '', body: { audio_streams: [1, 2] } });
    expect(pick({ preset: mp4, subtitles: [subtitles[1]] })).toEqual({ blocked: '', body: { audio_streams: [1, 2] } });
  });

  it('knows the container a "same as source" profile writes', () => {
    expect(outputContainer({ container: 'same' }, 'Movies/a.MP4')).toBe('mp4');
    expect(outputContainer({ container: 'same' }, 'Movies/a.mkv')).toBe('mkv');
    expect(outputContainer(mp4, 'Movies/a.mkv')).toBe('mp4');
  });
});

const read = (name) => readFileSync(new URL(name, import.meta.url), 'utf8');

/** Runs one function of a screen's script with the given surroundings. Returns the requests it sent, and what it left in `env`. */
async function requestsOf(file, name, args, env) {
  const source = read(file);
  const start = source.indexOf(`  async function ${name}(`);
  expect(start).toBeGreaterThan(0);
  const code = source.slice(start, source.indexOf('\n  }\n', start) + 4);
  const sent = [];
  const scope = {
    fetch: async (url, opts) => {
      sent.push({ url, body: JSON.parse(opts.body) });
      return { ok: true, json: async () => ({}) };
    },
    onNotice: () => {},
    t: (s) => s,
    tf: (s) => s,
    baseName: (s) => s,
    friendlyPresetName: (s) => s,
    reloadTranscodes: async () => {},
    onOpenQueue: () => {},
    ...env,
  };
  const call = `${code}\nreturn ${name}(${JSON.stringify(args).slice(1, -1)}).then(() => ({ ${Object.keys(env)} }));`;
  sent.after = await new Function(...Object.keys(scope), call)(...Object.values(scope));
  return sent;
}

describe('convert requests', () => {
  const inspector = {
    selectedRel: 'Dune.mkv', optPreset: 'strip-non-english', hwFamily: 'auto', mainRootId: 'root-a',
    replaceOriginal: true, confirmReplace: true, confirmReplaceTimer: null,
    inspecting: false, queueing: false, canConvert: true,
  };

  it('replaces an original only with the ticked tracks named', async () => {
    const [req] = await requestsOf('./ConvertInspector.svelte', 'startTranscode', [], { ...inspector, trackRequest: { ...pick({}).body, expected_size_bytes: 60 }, inspectResult: { audio } });
    expect(req.url).toBe('/api/v1/media/transcodes');
    expect(req.body).toMatchObject({ rel_path: 'Dune.mkv', root_id: 'root-a', replace_original: true, audio_streams: [1, 2], subtitle_streams: [3, 4], expected_size_bytes: 60 });
  });

  it('forgets the tracks of a file that is about to be replaced', async () => {
    const env = { ...inspector, trackRequest: pick({}).body, inspectResult: { audio } };
    expect((await requestsOf('./ConvertInspector.svelte', 'startTranscode', [], env)).after.inspectResult).toBeNull();
    expect((await requestsOf('./ConvertInspector.svelte', 'startTranscode', [], { ...env, replaceOriginal: false })).after.inspectResult).toEqual({ audio });
  });

  it('starts nothing while the tracks are not on screen', async () => {
    expect(await requestsOf('./ConvertInspector.svelte', 'startTranscode', [], { ...inspector, canConvert: false, trackRequest: {} })).toHaveLength(0);
  });

  it('starts, previews and samples with the shown tracks and the size of the inspected file', () => {
    const source = read('./ConvertInspector.svelte');
    const expr = source.match(/const trackRequest = \$derived\((.+)\);\n/)[1];
    const request = (inspectResult) => new Function('selection', 'inspectResult', `return (${expr});`)(pick({}), inspectResult);
    expect(request({ size_bytes: 60 })).toEqual({ audio_streams: [1, 2], subtitle_streams: [3, 4], expected_size_bytes: 60 });
    expect(source).toContain('runDryRunPlan(selectedRel, optPreset, trackRequest)');
    expect(source).toContain('queueSampleTestFile(selectedRel, optPreset, 30, trackRequest)');
  });

  const tools = {
    hwFamily: 'auto', mainRootId: 'root-a', firstPreviewMatch: null, libraryFiles: [], convRule: { target_preset: 'p', replace_original: true },
    dryRunBusy: false, dryRunResult: null, dryRunError: '', sampleQueueing: false, testQueueing: false, confirm: () => true,
  };

  it('previews and samples the same tracks the conversion keeps', async () => {
    const tracks = pick({}).body;
    const [plan] = await requestsOf('../ToolsView.svelte', 'runDryRunPlan', ['Dune.mkv', 'p', tracks], tools);
    const [sample] = await requestsOf('../ToolsView.svelte', 'queueSampleTestFile', ['Dune.mkv', 'p', 30, tracks], tools);
    expect(plan.body).toMatchObject({ root_id: 'root-a', ...tracks });
    expect(sample.body).toMatchObject({ root_id: 'root-a', replace_original: false, ...tracks });
  });

  it('names the library folder in every other convert request', async () => {
    const [one] = await requestsOf('../ToolsView.svelte', 'queueSafeTestFile', ['Dune.mkv'], tools);
    const [batch] = await requestsOf('./ConvertEasyMode.svelte', 'queueSelectedConversion', [], {
      ...tools, effectiveTargets: [{ rel_path: 'Dune.mkv' }], selectedFiles: [], batchQueueing: false,
      confirmBatchReplace: true, confirmBatchTimer: null, selectedRelMap: {}, MAX_BATCH: 25,
    });
    const [draft] = await requestsOf('./ConvertProfileModal.svelte', 'runModalDryRun', [], {
      ...tools, cpDryRunFile: 'Dune.mkv', cpDryRunning: false, cpDryResult: null, cpDryError: '', buildDraftConvertPreset: () => ({ name: 'x' }),
    });
    const [inspect] = await requestsOf('./ConvertInspector.svelte', 'inspectFile', ['Dune.mkv'], {
      ...inspector, inspectSeq: 0, inspectResult: null, selectedAudio: {}, selectedSubs: {},
    });
    for (const req of [one, batch, draft, inspect]) expect(req.body).toMatchObject({ rel_path: 'Dune.mkv', root_id: 'root-a' });
  });

  it('sends no folder when the main one is unknown', async () => {
    const [one] = await requestsOf('../ToolsView.svelte', 'queueSafeTestFile', ['Dune.mkv'], { ...tools, mainRootId: '' });
    expect(one.body).not.toHaveProperty('root_id');
  });
});
