import { afterEach, describe, expect, it, vi } from 'vitest';
import { mintCastSession } from './casting.js';
import { registerLocale, setLang } from './i18n.svelte.js';
import de from './locales/de.js';

describe('mintCastSession errors', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setLang('en');
  });

  const failWith = (body, status) => vi.stubGlobal('fetch', vi.fn(async () => new Response(body, { status })));

  it('explains a failure without server detail in the chosen language', async () => {
    failWith('', 502);
    await expect(mintCastSession({ relPath: 'a.mkv' })).rejects.toThrow('Could not start cast stream (HTTP 502)');
    registerLocale('de', de);
    setLang('de');
    await expect(mintCastSession({ relPath: 'a.mkv' })).rejects.toThrow('Cast-Stream konnte nicht gestartet werden (HTTP 502)');
  });

  it('keeps the reason the server gives', async () => {
    failWith(JSON.stringify({ detail: 'File not found' }), 404);
    await expect(mintCastSession({ relPath: 'a.mkv' })).rejects.toThrow('File not found');
  });
});
