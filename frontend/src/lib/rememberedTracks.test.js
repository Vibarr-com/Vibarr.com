import { describe, it, expect } from 'vitest';
import { fileSubLang, pickRememberedAudio, pickRememberedSub, sameLang } from './rememberedTracks.js';

describe('subtitles remembered for a show', () => {
  it('follow the language to the next episode when its file has another name', () => {
    const prefs = { subtitle_key: 'Show/Show S01E01.fr.srt', subtitle_lang: 'fr' };
    expect(pickRememberedSub(prefs, ['Show/Show S01E02.de.srt', 'Show/Show S01E02.fr.srt'], [])).toBe('Show/Show S01E02.fr.srt');
  });

  it('match two and three letter codes', () => {
    const tracks = [{ index: 2, language: 'eng' }, { index: 3, language: 'ger' }];
    expect(pickRememberedSub({ subtitle_key: 'emb:9', subtitle_lang: 'de' }, [], tracks)).toBe('emb:3');
    expect(pickRememberedSub({ subtitle_key: 'emb:2', subtitle_lang: 'deu' }, [], tracks)).toBe('emb:3');
    expect(sameLang('en', 'fre')).toBe(false);
  });

  it('take the full lines before the ones for foreign speech only', () => {
    const tracks = [{ index: 2, language: 'eng', forced: true }, { index: 3, language: 'eng' }];
    expect(pickRememberedSub({ subtitle_lang: 'en' }, [], tracks)).toBe('emb:3');
    expect(pickRememberedSub({ subtitle_key: 'emb:2', subtitle_lang: 'eng' }, [], tracks)).toBe('emb:2');
  });

  it('stay off when the viewer turned them off, and leave the rest open', () => {
    expect(pickRememberedSub({ subtitle_key: 'off' }, ['a.en.srt'], [])).toBe('');
    expect(pickRememberedSub({ subtitle_key: '', subtitle_lang: '' }, ['a.en.srt'], [])).toBe(null);
    expect(pickRememberedSub(null, ['a.en.srt'], [])).toBe(null);
  });

  it('read the language from the file name, not from words in the title', () => {
    expect(fileSubLang('The Office S01E01.fr.srt')).toBe('fr');
    expect(fileSubLang('Film.pt-BR.forced.srt')).toBe('pt-BR');
    expect(fileSubLang('Film.srt')).toBe('');
  });
});

describe('audio remembered for a show', () => {
  const tracks = [{ index: 1, language: 'jpn' }, { index: 2, language: 'eng' }];

  it('keeps the language when the tracks are in another order', () => {
    expect(pickRememberedAudio({ audio_track: 2, audio_lang: 'jpn' }, tracks).index).toBe(1);
    expect(pickRememberedAudio({ audio_track: 2, audio_lang: '' }, tracks).index).toBe(2);
    expect(pickRememberedAudio({ audio_track: 2, audio_lang: 'fra' }, tracks)).toBe(null);
    expect(pickRememberedAudio({ audio_track: -1, audio_lang: '' }, tracks)).toBe(null);
  });
});
