import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopSystemSettingsModal.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  (async )?function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`missing ${name}`);
  return m[0];
}

// Runs the handler the page attaches to a control, against the window's own save code.
function harness(onSavePrefs) {
  const body = `
    let draft = { wallpaper_dim: 58 }, savedDraft = draft, queuedDraft = null, dragTimer = null, savingPrefs = false, draftSeq = 0;
    ${fn('persistDraft')}${fn('updateField')}${source.includes('function dragDraft') ? fn('dragDraft') + fn('saveDragged') : ''}
    const input = (id) => eval('(' + source.slice(source.indexOf('id="' + id + '"')).match(/oninput=\\{(.+)\\}\\n/)[1] + ')');
    return { input, updateField, close: () => saveDragged(), draft: () => draft };
  `;
  return new Function('source', 'onSavePrefs', body)(source, onSavePrefs);
}
const at = (value) => ({ currentTarget: { value } });

describe('dragging a wallpaper control', () => {
  for (const [id, key, values] of [
    ['dss-dim', 'wallpaper_dim', [60, 61, 62, 63, 64]],
    ['dss-blur', 'wallpaper_blur', [1, 2, 3, 4, 5]],
    ['dss-custom-color', 'wallpaper_color', ['#000001', '#000002', '#000003']],
  ]) {
    it(`saves ${key} once, with the last position`, async () => {
      vi.useFakeTimers();
      try {
        const save = vi.fn(async () => true);
        const h = harness(save);
        const oninput = h.input(id);
        for (const v of values) {
          oninput(at(String(v)));
          expect(h.draft()[key]).toBe(v);
        }
        await vi.advanceTimersByTimeAsync(1000);
        expect(save).toHaveBeenCalledTimes(1);
        expect(save.mock.calls[0][0][key]).toBe(values.at(-1));
      } finally {
        vi.useRealTimers();
      }
    });
  }

  it('saves straight away when the window closes mid-drag', () => {
    const save = vi.fn(async () => true);
    const h = harness(save);
    h.input('dss-dim')(at('70'));
    h.close();
    expect(save).toHaveBeenCalledTimes(1);
    expect(save.mock.calls[0][0].wallpaper_dim).toBe(70);
  });

  it('waits for the save in progress and then sends only the newest', async () => {
    const pending = [];
    const save = vi.fn(() => new Promise((done) => pending.push(done)));
    const h = harness(save);
    h.updateField('wallpaper_dim', 30);
    h.updateField('wallpaper_dim', 40);
    h.updateField('wallpaper_dim', 50);
    expect(save).toHaveBeenCalledTimes(1);
    pending[0](true);
    await vi.waitFor(() => expect(save).toHaveBeenCalledTimes(2));
    expect(save.mock.calls[1][0].wallpaper_dim).toBe(50);
    pending[1](false);
    await vi.waitFor(() => expect(h.draft().wallpaper_dim).toBe(30));
  });
});
