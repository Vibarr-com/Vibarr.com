import { describe, it, expect, vi, afterEach } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./SubtitleUploadModal.svelte', import.meta.url)), 'utf8');

// Returns the text of a function declared in the component script.
function fnSource(name) {
  const at = source.search(new RegExp(`(async )?function ${name}\\(`));
  if (at < 0) return '';
  let depth = 0;
  for (let i = source.indexOf('{', source.indexOf(')', at)); i < source.length; i += 1) {
    if (source[i] === '{') depth += 1;
    if (source[i] === '}') {
      depth -= 1;
      if (depth === 0) return source.slice(at, i + 1);
    }
  }
  return '';
}

// Runs component functions against a plain object standing in for component state.
function run(names, env) {
  const body = names.map(fnSource).join('\n');
  return new Function('env', `with (env) { ${body}\n return { ${names.join(', ')} }; }`)(env);
}

function response(ok, body) {
  return { ok, json: async () => body };
}

function baseEnv(extra = {}) {
  return {
    uploadedTracks: [{ id: 5, lang: 'en', label: 'English' }],
    errorMsg: '',
    onDeleted: vi.fn(),
    apiUrl: (p) => p,
    t: (s) => s,
    ...extra,
  };
}

describe('uploaded subtitle removal', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('says why when the server refuses to remove a track', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response(false, { detail: 'subtitle not found' })));
    const env = baseEnv();
    await run(['deleteTrack'], env).deleteTrack(env.uploadedTracks[0]);
    expect(env.errorMsg).toBe('subtitle not found');
    expect(env.uploadedTracks).toHaveLength(1);
    expect(env.onDeleted).not.toHaveBeenCalled();
  });

  it('falls back to a plain message when the refusal has no body', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, json: async () => { throw new Error('no body'); } }));
    const env = baseEnv();
    await run(['deleteTrack'], env).deleteTrack(env.uploadedTracks[0]);
    expect(env.errorMsg).toBe('Could not remove uploaded subtitle.');
  });

  it('drops the track and clears an old message on success', async () => {
    const fetchMock = vi.fn().mockResolvedValue(response(true, { deleted: true, id: 5 }));
    vi.stubGlobal('fetch', fetchMock);
    const env = baseEnv({ errorMsg: 'old' });
    const track = env.uploadedTracks[0];
    await run(['deleteTrack'], env).deleteTrack(track);
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/player/subtitles/uploaded/5', { method: 'DELETE' });
    expect(env.uploadedTracks).toHaveLength(0);
    expect(env.errorMsg).toBe('');
    expect(env.onDeleted).toHaveBeenCalledWith(track);
  });
});

// Reads the declarations the phone-width block gives a selector.
function phoneRule(selector) {
  const block = source.slice(source.lastIndexOf('@media (max-width: 520px)'));
  for (const m of block.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const names = m[1].replace(/@media[^{]*\{?/, '').split(',').map((s) => s.trim());
    if (names.includes(selector)) return m[2];
  }
  return '';
}

describe('phone-width touch targets', () => {
  it.each(['.sum-btn', '.sum-btn.sm', '.sum-close', '.sum-field select', '.sum-field input'])('%s is at least 40px tall', (selector) => {
    expect(phoneRule(selector)).toMatch(/min-height:\s*4\dpx/);
  });
});
