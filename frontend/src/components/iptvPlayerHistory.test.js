import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./IptvPanel.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`function ${name} not found`);
  return m[0];
}

// One browser tab: its history outlives a page load, the panel's variables do not.
function browserTab() {
  const entries = [null];
  let at = 0;
  let panel = null;
  const history = {
    get state() { return entries[at]; },
    pushState(state) { entries.splice(at + 1, Infinity, structuredClone(state)); at += 1; },
    replaceState(state) { entries[at] = structuredClone(state); },
    go(delta) {
      if (at + delta < 0 || at + delta >= entries.length) return;
      at += delta;
      panel?.onPopState();
    },
    back() { this.go(-1); },
    forward() { this.go(1); },
  };
  function load() {
    panel = new Function('history', `
      let current = null, videoEl = null, view = 'channels', remux = false, preferRemux = false, canHls = true;
      ${source.match(/\n  let playerEntry = .*\n/)[0]}
      function resetPlayback() {}
      ${['tune', 'stopPlayback', 'closePlayer', 'onPopState'].map(fn).join('\n')}
      return { tune, closePlayer, onPopState, playing: () => current };
    `)(history);
    return panel;
  }
  return { history, load };
}

describe('Live TV player and browser history', () => {
  it('closes on the first press after a reload with the player open', () => {
    const tab = browserTab();
    tab.load().tune({ id: 1 });
    const panel = tab.load();
    panel.tune({ id: 2 });
    panel.closePlayer();
    expect(panel.playing()).toBe(null);
  });

  it('closes on the first browser Back after Back then Forward', () => {
    const tab = browserTab();
    const panel = tab.load();
    panel.tune({ id: 1 });
    tab.history.back();
    expect(panel.playing()).toBe(null);
    tab.history.forward();
    panel.tune({ id: 2 });
    tab.history.back();
    expect(panel.playing()).toBe(null);
  });

  it('keeps one history entry while channels are switched', () => {
    const tab = browserTab();
    const panel = tab.load();
    panel.tune({ id: 1 });
    panel.tune({ id: 2 });
    expect(panel.playing()).toEqual({ id: 2 });
    panel.closePlayer();
    expect(panel.playing()).toBe(null);
    expect(tab.history.state).toBe(null);
  });

  it('leaves no player entry behind when the playing channel is hidden or deleted', () => {
    expect(source).toContain('if (current?.id === c.id) closePlayer();');
    expect(source).toContain("if (res.ok && kind === 'playlists' && current?.playlist_id === src.id) closePlayer();");
  });
});
