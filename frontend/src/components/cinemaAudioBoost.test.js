import { describe, it, expect, vi } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import * as player from './CinemaPlayer.svelte';

const source = fs.readFileSync(fileURLToPath(new URL('./CinemaPlayer.svelte', import.meta.url)), 'utf8');

function graph(close = vi.fn(() => Promise.resolve())) {
  const node = () => ({ disconnect: vi.fn() });
  return { ctx: { close }, source: node(), filter: node(), compressor: node(), makeup: node() };
}

describe('audio boost when a player goes away', () => {
  it('disconnects the sound graph and closes its audio context once', () => {
    const el = {};
    const g = graph();
    const graphs = new WeakMap([[el, g]]);
    player.releaseAudioBoostGraph(el, graphs);
    player.releaseAudioBoostGraph(el, graphs);
    expect(g.ctx.close).toHaveBeenCalledTimes(1);
    for (const n of [g.source, g.filter, g.compressor, g.makeup]) expect(n.disconnect).toHaveBeenCalledTimes(1);
    expect(graphs.has(el)).toBe(false);
  });

  it('does nothing for a player that never used the boost', () => {
    expect(() => player.releaseAudioBoostGraph({}, new WeakMap())).not.toThrow();
    expect(() => player.releaseAudioBoostGraph(null, new WeakMap())).not.toThrow();
  });

  it('survives a browser that refuses to close the context', () => {
    const el = {};
    const graphs = new WeakMap([[el, graph(() => { throw new Error('closed'); })]]);
    expect(() => player.releaseAudioBoostGraph(el, graphs)).not.toThrow();
    expect(graphs.has(el)).toBe(false);
  });

  it('runs when the video element is removed', () => {
    expect(source).toMatch(/const el = videoEl;\s*return \(\) => releaseAudioBoostGraph\(el\);/);
  });
});
