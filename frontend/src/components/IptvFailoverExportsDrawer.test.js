import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, it, expect, afterEach } from 'vitest';
import * as drawer from './IptvFailoverExportsDrawer.svelte';
import { setLang, registerLocale } from '../lib/i18n.svelte.js';
import es from '../lib/locales/es.js';

const source = fs.readFileSync(fileURLToPath(new URL('./IptvFailoverExportsDrawer.svelte', import.meta.url)), 'utf8');

afterEach(() => setLang('en'));

describe('failover and export link confirmations', () => {
  it('uses the in-app dialog, not the browser one', () => {
    expect(source).not.toMatch(/\bconfirm\(/);
  });

  it('asks in the chosen language and keeps the name', () => {
    registerLocale('es', es);
    setLang('es');
    const del = drawer.deleteChannelPrompt('News 1');
    expect(del.message).toBe('¿Eliminar el canal de respaldo «News 1»?');
    const revoke = drawer.revokeLinkPrompt('Living room');
    expect(revoke.message).toContain('Living room');
    expect(revoke.message).not.toContain('Revoke');
    expect(revoke.title).not.toContain('Revoke');
  });

  it('says that failover works through the export links, not in the Live TV list', () => {
    const text = source.match(/t\('(Combine duplicate streams[^']*)'\)/)[1];
    expect(text).toContain('export link');
    expect(text).toContain('do not appear in the Live TV list');
    expect(es[text]).toBeTruthy();
  });

  it('shows why an export link was refused in the language of the viewer', () => {
    const server = ['../../../internal/api/iptv_export_handlers.go', '../../../internal/api/handlers_auth.go']
      .map((f) => fs.readFileSync(fileURLToPath(new URL(f, import.meta.url)), 'utf8')).join('\n');
    const reasons = [
      server.match(/"(Export links cannot be created[^"]*)"/)[1],
      server.match(/func refuseUnsignedOwner[\s\S]*?StatusForbidden, "([^"]*)"/)[1],
    ];
    for (const reason of reasons) expect(es[reason]).toBeTruthy();
    expect(source).toMatch(/err = t\(apiErrorMessage\(ex, 'Could not create export link\.'\)\)/);
  });
});
