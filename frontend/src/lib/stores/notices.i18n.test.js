import { describe, it, expect, vi, beforeAll, beforeEach, afterAll } from 'vitest';

let postResult = null;
vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message) {
      super(message);
      this.status = status;
    }
  }
  return {
    ApiError,
    apiErrorMessage: (_err, fallback) => fallback,
    apiGet: vi.fn(async () => null),
    apiDelete: vi.fn(async () => null),
    apiCollection: vi.fn(async () => ({ items: [], total: 0 })),
    apiPost: vi.fn(async () => {
      if (postResult instanceof Error) throw postResult;
      return postResult;
    }),
  };
});

const { ApiError } = await import('../api/client.js');
const { setLang, t } = await import('../i18n.svelte.js');
const { discovery } = await import('./discovery.svelte.js');
const { serverData } = await import('./serverData.svelte.js');
const { session } = await import('./workspace.svelte.js');
const { ui } = await import('./ui.svelte.js');

const movie = { media_type: 'movie', tmdb_id: 1, title: 'Metropolis', year: 1927 };
const show = { ...movie, media_type: 'tv' };

describe('notices in the chosen language', () => {
  beforeAll(async () => {
    setLang('de');
    await vi.waitFor(() => expect(t('Library')).toBe('Bibliothek'), { timeout: 60000 });
  }, 60000);
  afterAll(() => setLang('en'));
  beforeEach(() => {
    discovery.reset();
    serverData.reset();
    ui.notice = '';
    session.user = { id: 1, role: 'owner' };
  });

  it('tells a member that the request was sent or approved', async () => {
    session.user = { id: 2, role: 'member' };
    postResult = { status: 'pending' };
    await discovery.quickRequest(movie);
    expect(ui.notice).toBe('Anfrage für „Metropolis“ gesendet.');
    discovery.reset();
    postResult = { status: 'approved' };
    await discovery.quickRequest({ ...movie, tmdb_id: 2 });
    expect(ui.notice).toBe('„Metropolis“ genehmigt und hinzugefügt. Releases werden im Hintergrund gesucht.');
  });

  it('confirms a hidden title', async () => {
    postResult = { id: 1 };
    await discovery.addBlacklist(movie, 'personal');
    expect(ui.notice).toBe('„Metropolis“ wird in deinen Empfehlungen ausgeblendet.');
    await discovery.addBlacklist(movie, 'global');
    expect(ui.notice).toBe('„Metropolis“ ist global gesperrt und für alle Benutzer ausgeblendet.');
  });

  it('explains why a title was not added', async () => {
    postResult = new ApiError(409, 'dup');
    expect(await discovery.quickAdd(show)).toBe('„Metropolis“ ist bereits in deiner Bibliothek.');
    postResult = new ApiError(500, 'down');
    expect(await discovery.quickAdd({ ...show, tmdb_id: 3 })).toBe('Serie konnte nicht hinzugefügt werden.');
    expect(await discovery.quickAdd({ ...movie, tmdb_id: 4 })).toBe('Film konnte nicht hinzugefügt werden.');
  });

  it('reports how the TV sync went', async () => {
    const sync = async (body) => {
      postResult = body;
      await serverData.syncUnsyncedTV();
      return ui.notice;
    };
    expect(await sync({ synced: 0 })).toBe('Alle Serien sind bereits mit TMDB synchronisiert.');
    expect(await sync({ synced: 3 })).toBe('Mit TMDB synchronisierte Serien: 3.');
    expect(await sync({ synced: 3, failed: 2 })).toBe('Mit TMDB synchronisierte Serien: 3 (TMDB-ID manuell nötig: 2).');
    expect(await sync({ synced: 3, stopped_offline: true })).toBe('Synchronisierte Serien, bevor TMDB nicht mehr erreichbar war: 3.');
    expect(await sync(new ApiError(500, 'down'))).toBe('Episoden konnten nicht mit TMDB synchronisiert werden.');
    expect(await sync(new Error('offline'))).toBe('Netzwerkfehler beim Synchronisieren der Episoden.');
  });

  it('shows failures as errors in a language whose wording is not recognised', async () => {
    setLang('ru');
    await vi.waitFor(() => expect(t('Failed to add movie.')).toBe('Не удалось добавить фильм.'), { timeout: 60000 });
    postResult = new ApiError(500, 'down');
    await discovery.quickAdd({ ...movie, tmdb_id: 5 });
    expect(ui.noticeIsError).toBe(true);
    ui.notice = '';
    await discovery.quickAdd({ ...show, tmdb_id: 6 });
    expect(ui.noticeIsError).toBe(true);
    ui.notice = '';
    await serverData.syncUnsyncedTV();
    expect(ui.noticeIsError).toBe(true);
    postResult = { status: 'pending' };
    await discovery.quickRequest({ ...movie, tmdb_id: 7 });
    expect(ui.noticeIsError).toBe(false);
  }, 60000);
});
