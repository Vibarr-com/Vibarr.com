import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { apiUrl } from '../../lib/base.js';

const source = readFileSync(fileURLToPath(new URL('./DesktopBrowserWindow.svelte', import.meta.url)), 'utf8');

// Works out the address exactly as the component writes it.
function socketAddress(base, pathname) {
  const window = { __VIBARR_BASE__: base, location: { protocol: 'https:', host: 'media.example.com', pathname } };
  vi.stubGlobal('window', window);
  const expr = source.match(/new WebSocket\((.+)\);/)[1];
  return new Function('window', 'apiUrl', 'proto', `return ${expr};`)(window, apiUrl, 'wss:');
}

describe('desktop browser connection', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('goes through the Base URL on a subpath install', () => {
    expect(socketAddress('/vibarr', '/vibarr/')).toBe('wss://media.example.com/vibarr/api/v1/desktop/browser/session/ws');
  });

  it('stays at the root without a Base URL', () => {
    expect(socketAddress('', '/')).toBe('wss://media.example.com/api/v1/desktop/browser/session/ws');
  });

  it('imports the helper it uses', () => {
    expect(source).toMatch(/import \{[^}]*\bapiUrl\b[^}]*\} from '\.\.\/\.\.\/lib\/base\.js'/);
  });
});
