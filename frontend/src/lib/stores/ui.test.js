import { describe, it, expect, vi, afterEach } from 'vitest';
import { ShellUi } from './ui.svelte.js';

function isError(msg) {
  const ui = new ShellUi();
  ui.setNotice(msg);
  return ui.noticeIsError;
}

describe('notice colour', () => {
  it('shows failures in English as errors', () => {
    expect(isError('Failed to save settings.')).toBe(true);
    expect(isError('Some settings were not saved. Check the highlighted field.')).toBe(true);
    expect(isError('Indexer not found.')).toBe(true);
    expect(isError('The request timed out. Try again.')).toBe(true);
  });

  it('shows translated failures as errors', () => {
    expect(isError('No se pudo guardar el ajuste.')).toBe(true);
    expect(isError("Impossible d'enregistrer le réglage.")).toBe(true);
    expect(isError('Einstellung konnte nicht gespeichert werden.')).toBe(true);
    expect(isError('Não foi possível guardar a definição.')).toBe(true);
    expect(isError("Impossibile salvare l'impostazione.")).toBe(true);
    expect(isError('Instelling kon niet worden opgeslagen.')).toBe(true);
    expect(isError('設定を保存できませんでした。')).toBe(true);
  });

  it('keeps good news green', () => {
    expect(isError('Settings saved.')).toBe(false);
    expect(isError('Release added to blocklist.')).toBe(false);
    expect(isError('Ajustes guardados.')).toBe(false);
    expect(isError('設定を保存しました。')).toBe(false);
  });
});

describe('closing the announcement', () => {
  function fakeStorage() {
    /** @type {Map<string, string>} */
    const data = new Map();
    return { getItem: (k) => (data.has(k) ? data.get(k) : null), setItem: (k, v) => { data.set(k, String(v)); } };
  }
  afterEach(() => vi.unstubAllGlobals());

  it('is remembered for the account that closed it, not for everyone on the browser', () => {
    vi.stubGlobal('localStorage', fakeStorage());
    const session = { user: { id: 1 } };
    const ui = new ShellUi(/** @type {any} */ (session));
    ui.dismissAnnouncement('Server moves on Friday');
    expect(ui.dismissedAnnouncement).toBe('Server moves on Friday');

    session.user = { id: 2 };
    expect(ui.dismissedAnnouncement).toBe('');
    ui.dismissAnnouncement('Server moves on Friday');

    session.user = { id: 1 };
    expect(ui.dismissedAnnouncement).toBe('Server moves on Friday');
    expect(new ShellUi(/** @type {any} */ ({ user: { id: 1 } })).dismissedAnnouncement).toBe('Server moves on Friday');
    expect(new ShellUi(/** @type {any} */ ({ user: { id: 3 } })).dismissedAnnouncement).toBe('');
  });

  it('still hides the banner for this visit when the browser refuses to store anything', () => {
    vi.stubGlobal('localStorage', { getItem: () => null, setItem: () => { throw new Error('denied'); } });
    const ui = new ShellUi(/** @type {any} */ ({ user: { id: 1 } }));
    ui.dismissAnnouncement('Hello');
    expect(ui.dismissedAnnouncement).toBe('Hello');
  });
});
