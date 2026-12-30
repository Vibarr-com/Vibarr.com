import { describe, it, expect, vi } from 'vitest';
import { apiFetch, apiJSON, apiCollection, ApiError } from './client.js';

describe('centralized API client', () => {
  it('decodes JSON responses and sends JSON payloads cleanly', async () => {
    const mockFetch = vi.fn(async (url, init) => {
      expect(url).toBe('/api/v1/settings');
      expect(init.method).toBe('PATCH');
      expect(init.headers.get('Content-Type')).toBe('application/json');
      expect(JSON.parse(init.body)).toEqual({ auto_import: true });
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    });

    const data = await apiJSON('/api/v1/settings', {
      method: 'PATCH',
      json: { auto_import: true },
      fetchImpl: mockFetch,
    });
    expect(data).toEqual({ ok: true });
  });

  it('throws structured ApiError on non-2xx responses', async () => {
    const mockFetch = vi.fn(async () =>
      new Response(JSON.stringify({ code: 'database_newer', detail: 'Newer schema version' }), { status: 409 })
    );

    await expect(apiJSON('/api/v1/system/backups/restore', { fetchImpl: mockFetch }))
      .rejects.toMatchObject({
        name: 'ApiError',
        status: 409,
        code: 'database_newer',
        message: 'Newer schema version',
      });
  });

  it('normalizes both array and paginated collection responses', async () => {
    const arrayFetch = vi.fn(async () => new Response(JSON.stringify([{ id: 1 }, { id: 2 }]), { status: 200 }));
    expect(await apiCollection('/api/v1/movies', { fetchImpl: arrayFetch })).toEqual({
      items: [{ id: 1 }, { id: 2 }],
      total: 2,
    });

    const pagedFetch = vi.fn(async () =>
      new Response(JSON.stringify({ items: [{ id: 3 }], total: 42, limit: 1, offset: 0 }), { status: 200 })
    );
    expect(await apiCollection('/api/v1/movies?limit=1', { fetchImpl: pagedFetch })).toEqual({
      items: [{ id: 3 }],
      total: 42,
    });
  });

  it('aborts hung requests when timeoutMs elapses', async () => {
    const slowFetch = vi.fn((_url, init) => new Promise((_resolve, reject) => {
      init.signal.addEventListener('abort', () => reject(init.signal.reason || new Error('aborted')));
    }));
    await expect(apiFetch('/api/v1/health', { timeoutMs: 25, fetchImpl: slowFetch })).rejects.toThrow();
  });

  it('aborts apiJSON when the response body stalls after headers arrive', async () => {
    let sawAbort = false;
    const stalledBodyFetch = vi.fn(async (_url, init) => {
      init.signal.addEventListener('abort', () => { sawAbort = true; });
      return /** @type {any} */ ({
        ok: true,
        status: 200,
        text: () => new Promise(() => {}),
      });
    });
    await expect(apiJSON('/api/v1/movies', { timeoutMs: 25, fetchImpl: stalledBodyFetch })).rejects.toThrow();
    expect(sawAbort).toBe(true);
  });
});

describe('API client verbs', () => {
  const okFetch = (seen) => vi.fn(async (url, init) => {
    seen.push({ url, method: init.method, body: init.body ?? null });
    return new Response(JSON.stringify({ ok: true }), { status: 200 });
  });

  it('sends each verb with the right method and JSON body', async () => {
    const { apiGet, apiPost, apiPut, apiPatch, apiDelete } = await import('./client.js');
    const seen = [];
    const fetchImpl = okFetch(seen);
    await apiGet('/api/v1/movies', { fetchImpl });
    await apiPost('/api/v1/requests', { tmdb_id: 7 }, { fetchImpl });
    await apiPost('/api/v1/auth/logout', undefined, { fetchImpl });
    await apiPut('/api/v1/titles/3/pin', { pinned: true }, { fetchImpl });
    await apiPatch('/api/v1/titles/3/monitored', { monitored: false }, { fetchImpl });
    await apiDelete('/api/v1/movies/3', { fetchImpl });
    expect(seen).toEqual([
      { url: '/api/v1/movies', method: 'GET', body: null },
      { url: '/api/v1/requests', method: 'POST', body: '{"tmdb_id":7}' },
      { url: '/api/v1/auth/logout', method: 'POST', body: null },
      { url: '/api/v1/titles/3/pin', method: 'PUT', body: '{"pinned":true}' },
      { url: '/api/v1/titles/3/monitored', method: 'PATCH', body: '{"monitored":false}' },
      { url: '/api/v1/movies/3', method: 'DELETE', body: null },
    ]);
  });

  it('uses the server explanation when there is one and the fallback otherwise', async () => {
    const { apiErrorMessage } = await import('./client.js');
    expect(apiErrorMessage(new ApiError(409, 'Already exists', { body: { detail: 'Already exists' } }), 'fallback')).toBe('Already exists');
    expect(apiErrorMessage(new ApiError(500, 'HTTP 500', { body: null }), 'fallback')).toBe('fallback');
    expect(apiErrorMessage(new TypeError('Failed to fetch'), 'Network error')).toBe('Network error');
  });
});
