import { describe, it, expect } from 'vitest';
import ja from './ja.js';
import ko from './ko.js';
import tr from './tr.js';
import zhCN from './zh-CN.js';
import zhTW from './zh-TW.js';

describe('single-word labels carry the meaning the screen needs', () => {
  it('Turkish: audio track, theme song and end credits', () => {
    expect(tr['Track']).toBe('İz');
    expect(tr['Theme']).toBe('Tema şarkısı');
    expect(tr['Credits']).toBe('Jenerik');
  });

  it('Korean: audio track, and "Never" for a date that does not exist', () => {
    expect(ko['Track']).toBe('트랙');
    expect(ko['Never']).toBe('없음');
  });

  it('Japanese: closing a notice, a date that does not exist, playback in sync', () => {
    expect(ja['Dismiss']).toBe('閉じる');
    expect(ja['Never']).toBe('なし');
    expect(ja['Synced']).toBe('同期済み');
  });

  it('status and role words: open issues, a passed check, the child role', () => {
    expect(ko['open']).toBe('미해결');
    expect(zhCN['open']).toBe('未解决');
    expect(zhTW['open']).toBe('未解決');
    expect(tr['open']).toBe('açık');
    expect(ko['ok']).toBe('정상');
    expect(tr['child']).toBe('çocuk');
  });

  it('"Up" beside the uptime means running, not upward', () => {
    expect(ko['Up']).toBe('가동');
    expect(zhCN['Up']).toBe('已运行');
    expect(zhTW['Up']).toBe('已執行');
    expect(tr['Up']).toBe('Çalışma süresi');
  });

  it('buttons and labels: test a flow, first page, concurrent jobs, live position', () => {
    expect(tr['Test Flow']).toBe('Akışı Test Et');
    expect(tr['At once']).toBe('Aynı anda');
    expect(zhCN['First page']).toBe('第一页');
    expect(zhCN['Live at']).toBe('当前直播位置：');
    expect(zhTW['Live at']).toBe('目前直播位置：');
  });

  it('Chinese: room chat and private torrents', () => {
    expect(zhCN['Chat']).toBe('聊天');
    expect(zhTW['Chat']).toBe('聊天');
    expect(zhCN['Private']).toBe('私有');
    expect(zhTW['Private']).toBe('私有');
  });
});

describe('Chinese addresses the reader the same way everywhere', () => {
  const kidScreens = new Set([
    'A grown-up picks the movies and shows for this profile. Ask them to add some.',
    'Picked for you',
    'Movies and shows a grown-up chose for you.',
  ]);
  for (const [code, map] of [['zh-CN', zhCN], ['zh-TW', zhTW]]) {
    it(`${code} uses 您 outside the kid screens`, () => {
      const informal = Object.entries(map)
        .filter(([k, v]) => v.replaceAll('迷你', '').includes('你') && !kidScreens.has(k))
        .map(([k]) => k);
      expect(informal).toEqual([]);
    });
    it(`${code} still writes mini as 迷你`, () => {
      expect(map['Mini-Player']).toBe('迷你播放器');
      expect(Object.values(map).filter((v) => v.includes('迷您'))).toEqual([]);
    });
  }
});

describe('one word per concept', () => {
  const using = (map, re) => Object.entries(map).filter(([, v]) => re.test(v)).map(([k]) => k);

  it('Korean calls a provider 제공업체 everywhere', () => {
    expect(using(ko, /공급자|제공자/)).toEqual([]);
  });

  it('Turkish calls the staging area Hazırlık everywhere', () => {
    expect(using(tr, /hazırlama/i)).toEqual([]);
  });

  it('Japanese keeps one spelling for library, player and owner', () => {
    expect(using(ja, /ライブラリー|プレイヤー|サーバー所有者/)).toEqual([]);
  });
});
