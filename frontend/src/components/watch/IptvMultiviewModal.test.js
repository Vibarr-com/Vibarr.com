import { describe, it, expect, vi } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./IptvMultiviewModal.svelte', import.meta.url)), 'utf8');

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

function alertText(env) {
  const expr = source.match(/class="mv-alert" role="alert">[\s\S]*?<span>\{([^}]+)\}<\/span>/)[1];
  return new Function('env', `with (env) { return ${expr}; }`)(env);
}

function baseEnv(extra = {}) {
  return {
    availableChannels: [],
    loadingChannels: false,
    channelsError: '',
    prepareError: '',
    dvrError: '',
    tileChannelIds: [0, 0, 0, 0],
    tileCount: 2,
    preparedGroupId: '',
    preparedTiles: {},
    preparing: false,
    prepareSeq: 0,
    seedInitialTiles: () => {},
    apiErrorMessage: (err, fallback) => err?.message || fallback,
    t: (s) => s,
    ...extra,
  };
}

describe('multiview channel list', () => {
  it('keeps telling the viewer why no channels could be loaded', async () => {
    const env = baseEnv({
      apiGet: vi.fn().mockRejectedValue(new Error('Live TV is turned off')),
      apiPost: vi.fn(),
    });
    const { ensureChannelsLoaded, prepareCurrentGrid } = run(['ensureChannelsLoaded', 'prepareCurrentGrid'], env);
    await ensureChannelsLoaded();
    await prepareCurrentGrid();
    expect(alertText(env)).toBe('Live TV is turned off');
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it('clears the message once channels load on a retry', async () => {
    const env = baseEnv({
      apiGet: vi.fn().mockRejectedValueOnce(new Error('offline')).mockResolvedValue([{ id: 7, name: 'News' }]),
      apiPost: vi.fn(),
    });
    const { ensureChannelsLoaded, prepareCurrentGrid } = run(['ensureChannelsLoaded', 'prepareCurrentGrid'], env);
    await ensureChannelsLoaded();
    await prepareCurrentGrid();
    expect(alertText(env)).toBe('offline');
    await ensureChannelsLoaded();
    await prepareCurrentGrid();
    expect(alertText(env)).toBe('');
    expect(env.availableChannels).toHaveLength(1);
  });
});

describe('multiview keyboard', () => {
  class Element {}
  function press(key, tagName) {
    const env = baseEnv({ open: true, Element, onClose: vi.fn(), focusTileAudio: vi.fn(), toggleMuteAll: vi.fn(), toggleFullscreen: vi.fn() });
    const { onKeyDown } = run(['typingIn', 'onKeyDown'], env);
    const target = Object.assign(new Element(), { tagName });
    const e = { key, target, defaultPrevented: false, preventDefault: vi.fn() };
    onKeyDown(e);
    return env;
  }

  it('closes on Escape while a channel picker has focus', () => {
    expect(press('Escape', 'SELECT').onClose).toHaveBeenCalledTimes(1);
  });

  it('still leaves letter and number keys to the channel picker', () => {
    const env = press('m', 'SELECT');
    expect(env.toggleMuteAll).not.toHaveBeenCalled();
    expect(press('1', 'SELECT').focusTileAudio).not.toHaveBeenCalled();
  });
});

// Reads the declarations the phone-width block gives a selector.
function phoneRule(selector) {
  const block = source.slice(source.lastIndexOf('@media (max-width: 760px)'));
  for (const m of block.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const names = m[1].replace(/@media[^{]*\{?/, '').split(',').map((s) => s.trim());
    if (names.includes(selector)) return m[2];
  }
  return '';
}

describe('phone-width touch targets', () => {
  it.each(['.mv-seg-btn', '.mv-ctrl-btn', '.mv-icon-btn', '.mv-mini-btn', '.mv-select', '.mv-audio-pill', '.mv-rec-btn'])('%s is at least 40px tall', (selector) => {
    expect(phoneRule(selector)).toMatch(/min-height:\s*4\dpx/);
  });

  it('keeps the record button inside a narrow four-up tile by dropping the text labels', () => {
    expect(phoneRule('.mv-grid.grid-4 .mv-rec-btn span + span')).toMatch(/display:\s*none/);
    expect(phoneRule('.mv-grid.grid-4 .mv-audio-pill span')).toMatch(/display:\s*none/);
  });
});
