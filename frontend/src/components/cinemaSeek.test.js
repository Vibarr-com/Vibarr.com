import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const player = fs.readFileSync(fileURLToPath(new URL('./CinemaPlayer.svelte', import.meta.url)), 'utf8');

function body(name) {
  const start = player.indexOf(`function ${name}(`);
  expect(start).toBeGreaterThan(-1);
  const end = player.indexOf('\n  }\n', start);
  return player.slice(start, end);
}

describe('seeking before the first play of a stream', () => {
  it('marks the start as settled before it moves the video', () => {
    const seek = body('seekLocal');
    const settled = seek.indexOf('snappedStart = true;');
    expect(settled).toBeGreaterThan(-1);
    expect(settled).toBeLessThan(seek.indexOf('videoEl.currentTime = sec;'));
  });

  it('sends every seek the viewer makes through that one path', () => {
    expect(body('seekBy').match(/seekLocal\(/g)).toHaveLength(2);
    expect(body('seekToClientX').match(/seekLocal\(/g)).toHaveLength(2);
    const direct = player.match(/videoEl\.currentTime = [^;]+;/g);
    expect(direct).toEqual(['videoEl.currentTime = 0;', 'videoEl.currentTime = sec;']);
  });

  it('still snaps a stream that starts late when the viewer has not touched it', () => {
    const snap = body('snapInitialHLSStart');
    expect(snap).toContain('if (!videoEl || snappedStart || !isHLSSrc) return;');
    expect(snap).toContain('videoEl.currentTime = 0;');
  });

  it('keeps the spot the page picks while the stream loads', () => {
    const load = (picked) => {
      const videoEl = { currentTime: 0, duration: 10 };
      const ctx = vm.createContext({
        videoEl, snappedStart: false, isHLSSrc: true, timeOffset: 0, currentTime: 0, duration: 0, playbackRate: 1, volume: 1, muted: false,
        onMetaLoaded: () => { if (picked) videoEl.currentTime = picked; },
      });
      vm.runInContext(`${body('snapInitialHLSStart')}\n}\n${body('handleVideoMeta')}\n}`, ctx);
      ctx.handleVideoMeta();
      if (!picked) videoEl.currentTime = 6; // the browser jumped ahead by itself
      ctx.snapInitialHLSStart();
      return videoEl.currentTime;
    };
    expect(load(8)).toBe(8);
    expect(load(0)).toBe(0);
  });
});
