import { describe, it, expect, afterEach, vi } from 'vitest';
import fs from 'node:fs';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';
import { fileURLToPath } from 'node:url';
import { apiUrl } from '../../lib/base.js';

const source = fs.readFileSync(fileURLToPath(new URL('./OnDemandStreamModal.svelte', import.meta.url)), 'utf8');

// Runs the exact expression the window passes to the player as its video address.
function addressForPlayer(streamSrc) {
  const expr = source.match(/<CinemaPlayer\b[\s\S]*?\ssrc=\{([^}]+)\}/)[1];
  return new Function('apiUrl', 'streamSrc', `return ${expr};`)(apiUrl, streamSrc);
}

const addresses = [
  '/api/v1/ondemand/sessions/s1/stream',
  '/api/v1/player/hls/h1/index.m3u8',
  '/api/v1/ondemand/sessions/s1/fmp4?lang=en',
  '/api/v1/ondemand/sessions/s1/fmp4?start=90.00&lang=en',
];

describe('stream now video address', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('keeps the Base URL when the app is opened under a subpath', () => {
    vi.stubGlobal('window', { __VIBARR_BASE__: '/vibarr', location: { pathname: '/vibarr/library' } });
    for (const a of addresses) expect(addressForPlayer(a)).toBe(`/vibarr${a}`);
  });

  it('is unchanged when the app is opened at the root', () => {
    vi.stubGlobal('window', { __VIBARR_BASE__: '', location: { pathname: '/library' } });
    for (const a of addresses) expect(addressForPlayer(a)).toBe(a);
  });
});

describe('reporting a broken stream', () => {
  const functions = parse(source, { modern: true }).instance.content.body
    .filter((n) => n.type === 'FunctionDeclaration')
    .map((n) => source.slice(n.start, n.end))
    .join('\n');

  function openModal(state = {}) {
    const ctx = vm.createContext({
      mediaType: 'movie', titleId: 7, episodeId: 0, titleName: 'Film', activeSourceId: 3, activeHLSId: '', activeQualityLabel: '1080p',
      activeSession: { protocol: 'usenet', file_name: '1080p · Stream' }, videoEl: { currentTime: 5, error: { code: 3 } }, timeOffset: 0,
      issueSending: false, issueCategory: 'playback', issueDesc: 'stutters', issueFeedback: '', showIssueForm: true, autoFlaggedKeys: new Set(),
      activeTargetKey: 'k', sources: [], isOwner: true, discovering: false, discoverNote: '', err: '',
      onNotice: vi.fn(), t: (s) => s, tf: (s, v) => s.replace(/\{(\w+)\}/g, (_, k) => v[k]),
      fetch: vi.fn(async () => ({ ok: true, json: async () => ({}) })),
      ...state,
    });
    vm.runInContext(functions, ctx);
    return ctx;
  }
  const sent = (ctx) => JSON.parse(ctx.fetch.mock.calls[0][1].body);

  // A stream has no library file; any path sent here is refused for a kid account.
  it('names the title and no library file in the report form', async () => {
    const ctx = openModal();
    await ctx.submitStreamIssue();
    expect(sent(ctx)).toMatchObject({ title_id: 7, stream_mode: 'ondemand', rel_path: '' });
  });

  it('names the title and no library file in the automatic report', () => {
    const ctx = openModal();
    ctx.maybeAutoFlagDecodeError();
    expect(sent(ctx)).toMatchObject({ title_id: 7, rel_path: '' });
  });

  it('sends an automatic report the server accepts, marked as automatic in its details', () => {
    const ctx = openModal();
    ctx.maybeAutoFlagDecodeError();
    expect(['user', 'system', undefined]).toContain(sent(ctx).source);
    expect(JSON.parse(sent(ctx).diagnostics_json)).toMatchObject({ auto_reason: 'MEDIA_ERR_DECODE' });
  });

  it('says how many releases a search found in the chosen language', async () => {
    const ctx = openModal({
      tf: (s, v) => `[${s}] ${v.query} ${v.count}`,
      fetch: vi.fn(async () => ({ ok: true, json: async () => ({ sources: [], discovered_count: 3, query: 'Film' }) })),
    });
    await ctx.discoverSources();
    expect(ctx.onNotice).toHaveBeenCalledWith('[Matching releases found for "{query}": {count}] Film 3');
  });
});
