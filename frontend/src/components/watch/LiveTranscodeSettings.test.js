import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the panel's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./LiveTranscodeSettings.svelte', import.meta.url)), 'utf8');
const functions = parse(source, { modern: true }).instance.content.body
  .filter((n) => n.type === 'FunctionDeclaration')
  .map((n) => source.slice(n.start, n.end))
  .join('\n');

const saved = [
  { device_id: 'cuda:0', enabled: true, weight_pct: 80, max_streams: 6 },
  { device_id: 'cuda:1', enabled: false, weight_pct: 20, max_streams: 2 },
];

async function openPanel(gpus) {
  const fetch = vi.fn(async () => ({ ok: true, json: async () => ({ gpus, policy: { primary_gpu_id: 'cuda:0', gpu_allocations: saved } }) }));
  const ctx = vm.createContext({
    policy: {}, gpus: [], activeSessions: [], balancer: {}, loaded: false, loading: false, saving: false, loadSeq: 0, savedTimer: null,
    errMsg: '', savedMsg: '', ffmpegAvailable: true, toneMapAvailable: true, onNotice: vi.fn(), t: (s) => s, setTimeout: () => 0, clearTimeout: () => {}, fetch,
  });
  Object.defineProperty(ctx, 'hwGpus', { get: () => ctx.gpus });
  vm.runInContext(functions, ctx);
  await ctx.loadSettings();
  return { ctx, save: async () => { await ctx.saveSettings(); return JSON.parse(fetch.mock.lastCall[1].body); } };
}

describe('a graphics card that is missing for now', () => {
  it('keeps its saved settings when something else is saved', async () => {
    const { save } = await openPanel([]);
    const body = await save();
    expect(body.gpu_allocations).toEqual(saved);
    expect(body.primary_gpu_id).toBe('cuda:0');
  });

  it('is left alone by the split buttons while another card is present', async () => {
    const { ctx, save } = await openPanel([{ id: 'cuda:1', backend: 'nvenc', available: true }]);
    ctx.applySplitPreset('80-20');
    const body = await save();
    expect(body.gpu_allocations).toEqual([{ device_id: 'cuda:1', enabled: true, weight_pct: 100, max_streams: 2 }, saved[0]]);
    expect(body.primary_gpu_id).toBe('cuda:0');
  });
});

describe('stopping a stream', () => {
  it('ends it for the viewer, whose player would start a session that just vanished again', async () => {
    const { ctx } = await openPanel([]);
    ctx.stoppingId = '';
    ctx.encodeURIComponent = encodeURIComponent;
    ctx.fetch.mockClear();
    await ctx.stopSession('abc');
    expect(ctx.fetch.mock.calls[0]).toEqual(['/api/v1/watch-stats/streams/hls%3Aabc/stop', { method: 'POST' }]);
  });
});
