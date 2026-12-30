import { describe, it, expect } from 'vitest';
import { parseFileTier } from './upgradeRadar.js';

describe('upgrade radar file quality', () => {
  it('reads the measured source, not the playback verdict', () => {
    const mq = '{"audio_channels":2,"audio_codec":"aac","codec":"h264","probed":true,"resolution":"720p","source":"web-dl","verdict":"remux"}';
    const tier = parseFileTier(mq, 'Movies/Sintel (2010)/Sintel (2010) - [1080p Direct-Play (Balanced)].mkv');
    expect(tier.resLabel).toBe('720p');
    expect(tier.srcLabel).toBe('WEB-DL');
    expect(tier.srcRank).toBe(2);
  });

  it('falls back to the file name when the source was not measured', () => {
    const mq = '{"resolution":"1080p","source":"unknown","verdict":"remux"}';
    const tier = parseFileTier(mq, 'Movies/Moon (2009)/Moon.2009.1080p.BluRay.x264.mkv');
    expect(tier.resLabel).toBe('1080p');
    expect(tier.srcLabel).toBe('Blu-ray');
  });

  it('still reads a real remux', () => {
    expect(parseFileTier('{"resolution":"2160p","source":"remux","verdict":"direct_play"}', 'a.mkv').srcLabel).toBe('Remux');
  });
});
