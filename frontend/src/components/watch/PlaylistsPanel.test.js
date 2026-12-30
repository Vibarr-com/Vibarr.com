import { describe, it, expect, vi, afterEach } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./PlaylistsPanel.svelte', import.meta.url)), 'utf8');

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
    activeDetail: { id: 3, is_smart: false, items: [{ id: 11 }, { id: 12 }] },
    busyAction: false,
    errorMsg: '',
    selectPlaylist: vi.fn(),
    apiUrl: (p) => p,
    t: (s) => s,
    ...extra,
  };
}

describe('playlist item changes', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('says why when reordering is refused', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response(false, { detail: 'playlist not found' })));
    const env = baseEnv();
    await run(['moveItem'], env).moveItem(0, 1);
    expect(env.errorMsg).toBe('playlist not found');
    expect(env.busyAction).toBe(false);
  });

  it('reports a dropped connection while reordering instead of failing silently', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    const env = baseEnv();
    await expect(run(['moveItem'], env).moveItem(0, 1)).resolves.toBeUndefined();
    expect(env.errorMsg).toBe('Network error updating playlist.');
    expect(env.busyAction).toBe(false);
  });

  it('sends the new order and shows it on success', async () => {
    const updated = { id: 3, is_smart: false, items: [{ id: 12 }, { id: 11 }] };
    const fetchMock = vi.fn().mockResolvedValue(response(true, updated));
    vi.stubGlobal('fetch', fetchMock);
    const env = baseEnv();
    await run(['moveItem'], env).moveItem(0, 1);
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ item_ids: [12, 11] });
    expect(env.activeDetail).toEqual(updated);
    expect(env.errorMsg).toBe('');
  });

  it('says why when removing an item is refused', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response(false, { detail: 'playlist item not found' })));
    const env = baseEnv();
    await run(['removeItem'], env).removeItem({ id: 11 });
    expect(env.errorMsg).toBe('playlist item not found');
    expect(env.selectPlaylist).not.toHaveBeenCalled();
  });

  it('reports a dropped connection while removing an item', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    const env = baseEnv();
    await expect(run(['removeItem'], env).removeItem({ id: 11 })).resolves.toBeUndefined();
    expect(env.errorMsg).toBe('Network error updating playlist.');
    expect(env.busyAction).toBe(false);
  });
});

describe('deleting a playlist', () => {
  afterEach(() => vi.unstubAllGlobals());

  function deleteEnv(confirmAction) {
    return baseEnv({
      activeDetail: { id: 3, name: 'Road trip', item_count: 42, items: [] },
      playlists: [{ id: 3 }, { id: 4 }],
      selectedId: 3,
      notify: vi.fn(),
      confirmAction,
      tf: (s, v) => s.replace(/\{(\w+)\}/g, (_, k) => String(v[k])),
    });
  }

  it('sends nothing until the question is accepted', async () => {
    const fetchMock = vi.fn().mockResolvedValue(response(true, {}));
    vi.stubGlobal('fetch', fetchMock);
    let answer;
    const confirmAction = vi.fn(() => new Promise((resolve) => { answer = resolve; }));
    const env = deleteEnv(confirmAction);
    const done = run(['deleteActivePlaylist'], env).deleteActivePlaylist();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(confirmAction.mock.calls[0][0].message).toContain('Road trip');
    expect(confirmAction.mock.calls[0][0].message).toContain('42');
    answer(true);
    await done;
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/playlists/3', { method: 'DELETE' });
    expect(env.playlists).toEqual([{ id: 4 }]);
  });

  it('keeps the playlist when the question is cancelled', async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    const env = deleteEnv(async () => false);
    await run(['deleteActivePlaylist'], env).deleteActivePlaylist();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(env.playlists).toHaveLength(2);
    expect(env.busyAction).toBe(false);
  });
});

describe('finding titles to add', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  const names = ['searchLibrary', 'queueLibrarySearch', 'matchPool'];

  function searchEnv(extra = {}) {
    return baseEnv({ itemQuery: '', libraryPool: [], loadingPool: false, poolShown: 40, poolSeq: 0, poolTimer: 0, POOL_STEP: 40, ...extra });
  }

  it('asks the server for the typed text once typing pauses', async () => {
    vi.useFakeTimers();
    const files = [{ title: 'Zulu & Co', rel_path: 'Zulu/zulu.mkv' }];
    const fetchMock = vi.fn().mockResolvedValue(response(true, { files }));
    vi.stubGlobal('fetch', fetchMock);
    const env = searchEnv();
    const { queueLibrarySearch } = run(names, env);
    env.itemQuery = 'zul';
    queueLibrarySearch();
    env.itemQuery = 'zulu & co';
    queueLibrarySearch();
    expect(fetchMock).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1000);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const url = new URL(fetchMock.mock.calls[0][0], 'http://localhost');
    expect(url.pathname).toBe('/api/v1/player/library');
    expect(url.searchParams.get('limit')).toBe('40');
    expect(url.searchParams.get('q')).toBe('zulu & co');
    expect(env.libraryPool).toEqual(files);
    expect(env.loadingPool).toBe(false);
  });

  it('ignores a late reply to an earlier search', async () => {
    const replies = [];
    vi.stubGlobal('fetch', vi.fn(() => new Promise((resolve) => replies.push(resolve))));
    const env = searchEnv({ itemQuery: 'old' });
    const { searchLibrary } = run(names, env);
    const first = searchLibrary();
    env.itemQuery = 'new';
    const second = searchLibrary();
    replies[1](response(true, { files: [{ title: 'New' }] }));
    await second;
    replies[0](response(true, { files: [{ title: 'Old' }] }));
    await first;
    expect(env.libraryPool).toEqual([{ title: 'New' }]);
  });

  it('says so when the library cannot be read', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    const env = searchEnv();
    await run(names, env).searchLibrary();
    expect(env.errorMsg).toBe('Network error. Please try again.');
    expect(env.loadingPool).toBe(false);
  });

  it('keeps every episode of a matching series and narrows to a matching episode', () => {
    const files = Array.from({ length: 90 }, (_, i) => ({
      title: 'Long Show', episode_name: i === 80 ? 'The Finale' : `Part ${i}`, rel_path: `Long Show/${i}.mkv`,
    }));
    const { matchPool } = run(names, searchEnv());
    expect(matchPool(files, 'long show')).toHaveLength(90);
    expect(matchPool(files, ' finale ')).toEqual([files[80]]);
  });
});

// Reads the declarations the phone-width block gives a selector.
function phoneRule(selector) {
  const block = source.slice(source.lastIndexOf('@media (max-width: 820px)'));
  for (const m of block.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const names = m[1].replace(/@media[^{]*\{?/, '').split(',').map((s) => s.trim());
    if (names.includes(selector)) return m[2];
  }
  return '';
}

describe('phone-width touch targets', () => {
  it.each(['.plp-btn', '.plp-btn.sm', '.plp-preset-chip', '.plp-mode-tab', '.plp-rule-pill', '.plp-link-btn', '.plp-field input', '.plp-field select', '.plp-rename-form input', '.plp-picker-bar input'])('%s is at least 40px tall', (selector) => {
    expect(phoneRule(selector)).toMatch(/min-height:\s*4\dpx/);
  });
});
