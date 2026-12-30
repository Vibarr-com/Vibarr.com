import { describe, it, expect, vi, afterEach } from 'vitest';
import { playLiveStream } from './liveStream.js';

const hls = vi.hoisted(() => ({ log: [], node: null, last: null }));
vi.mock('hls.js', () => ({
  default: class {
    static isSupported() { return true; }
    static Events = { ERROR: 'error' };
    static ErrorTypes = { MEDIA_ERROR: 'media', NETWORK_ERROR: 'network' };
    constructor() { hls.last = this; }
    on(_name, fn) { this.fail = fn; }
    loadSource(url) { hls.log.push(`source ${url}`); }
    attachMedia(el) { hls.log.push(el === hls.node ? 'attached' : 'wrong element'); }
    recoverMediaError() { hls.log.push('recover'); }
    destroy() { hls.log.push('destroyed'); }
  },
}));

afterEach(() => vi.unstubAllGlobals());

describe('a Live TV playlist in a browser without built-in HLS', () => {
  const settle = () => new Promise((r) => setTimeout(r, 20));

  function open({ type = 'application/vnd.apple.mpegurl', native = '', code = 4 } = {}) {
    const log = [];
    const listeners = {};
    const node = {
      error: null,
      canPlayType: () => native,
      addEventListener: (name, fn) => { listeners[name] = fn; },
      removeEventListener: (name) => { delete listeners[name]; },
      removeAttribute: (name) => log.push(`remove ${name}`),
      pause: () => {},
      load: () => log.push('load'),
      play: async () => {},
    };
    hls.log = log;
    hls.node = node;
    vi.stubGlobal('fetch', async (url) => { log.push(`asked ${url}`); return { ok: true, headers: new Headers({ 'Content-Type': type }) }; });
    const action = playLiveStream(node, { url: '/stream/7?try=0', onError: () => log.push('failed') });
    const breakVideo = async () => {
      node.error = { code };
      listeners.error?.();
      await settle();
    };
    return { log, breakVideo, action, player: () => hls.last };
  }

  it('plays through hls.js when the stream turns out to be a playlist', async () => {
    const p = open();
    await p.breakVideo();
    expect(p.log).toContain('source /stream/7?try=0');
    expect(p.log).toContain('attached');
    expect(p.log).not.toContain('failed');
    p.log.length = 0;
    p.action.destroy();
    expect(p.log[0]).toBe('destroyed');
  });

  it('reports a playlist that cannot be played once', async () => {
    const p = open();
    await p.breakVideo();
    p.player().fail('error', { fatal: false, type: 'network' });
    expect(p.log).not.toContain('failed');
    p.player().fail('error', { fatal: true, type: 'network' });
    p.player().fail('error', { fatal: true, type: 'network' });
    expect(p.log.filter((l) => l === 'failed')).toHaveLength(1);
    expect(p.log).toContain('destroyed');
  });

  it('leaves every other failure to the reconnect steps', async () => {
    for (const opts of [{ type: 'video/mp4' }, { native: 'maybe' }, { code: 2 }]) {
      const p = open(opts);
      await p.breakVideo();
      expect(p.log).toContain('failed');
      expect(p.log).not.toContain('attached');
    }
  });

  it('starts nothing once the viewer has moved on', async () => {
    const p = open();
    const broken = p.breakVideo();
    p.action.destroy();
    await broken;
    expect(p.log).not.toContain('attached');
    expect(p.log).not.toContain('failed');
  });
});
