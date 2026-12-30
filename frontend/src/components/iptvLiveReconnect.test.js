import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./IptvPanel.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  (?:async )?function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`function ${name} not found`);
  return m[0];
}

function player(duration) {
  return new Function('duration', `
    let current = { id: 1 }, videoEl = { duration }, remux = false, autoFellBack = false, playError = '';
    let reconnects = 0, reconnecting = false, streamTry = 0, reconnectTimer = null, playingSince = 0, errorPendingKey = '';
    let openEnded = false, dropped = false;
    const MAX_RECONNECTS = 3, t = (s) => s, flash = () => {}, startRefusal = async () => '';
    ${['resetPlayback', 'onVideoPlaying', 'onVideoError', 'onVideoEnded'].map(fn).join('\n')}
    return {
      onVideoPlaying, onVideoError, onVideoEnded,
      setDuration(d) { videoEl.duration = d; },
      state: () => ({ remux, reconnecting, streamTry, playError }),
    };
  `)(duration);
}

describe('Live TV after the provider drops the connection', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());
  const settle = () => vi.advanceTimersByTimeAsync(0);

  it('starts a live channel again the way it was playing', async () => {
    const p = player(Infinity);
    p.onVideoPlaying();
    p.setDuration(42); // browsers replace the endless length once the stream is over
    p.onVideoEnded();
    await settle();
    expect(p.state()).toMatchObject({ remux: false, reconnecting: true });
    await vi.advanceTimersByTimeAsync(2000);
    expect(p.state()).toMatchObject({ remux: false, reconnecting: false, streamTry: 1 });
  });

  it('gives up with a message when the channel stays away', async () => {
    const p = player(Infinity);
    p.onVideoPlaying();
    p.onVideoEnded();
    for (let i = 0; i < 4; i += 1) {
      await vi.advanceTimersByTimeAsync(10000);
      p.onVideoError();
    }
    await settle();
    expect(p.state().remux).toBe(false);
    expect(p.state().playError).not.toBe('');
  });

  it('still switches to the other playback mode when a channel that came back cannot be played', async () => {
    const p = player(Infinity);
    p.onVideoPlaying();
    p.onVideoEnded();
    await vi.advanceTimersByTimeAsync(2000);
    p.onVideoPlaying();
    p.onVideoError();
    await settle();
    expect(p.state().remux).toBe(true);
  });

  it('stays quiet when a film with a fixed length is over', async () => {
    const p = player(5400);
    p.onVideoPlaying();
    p.onVideoEnded();
    await settle();
    expect(p.state()).toMatchObject({ remux: false, reconnecting: false, playError: '' });
  });
});
