import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import de from '../../lib/locales/de.js';
import { PINNED_APP_PRESETS, WALLPAPER_GRADIENTS } from './desktopConfig.js';

const read = (name) => readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');
const settings = read('./DesktopSystemSettingsModal.svelte');
const dock = read('./DesktopDock.svelte');
const drawer = read('./DesktopAppDrawer.svelte');

describe('desktop text in other languages', () => {
  it('translates every pinned-app icon choice', () => {
    const select = settings.slice(settings.indexOf('id="dss-pin-icon"')).split('</select>')[0];
    const labels = [...select.matchAll(/<option value="\w+">(.*?)<\/option>/g)].map((m) => m[1]);
    expect(labels.length).toBe(7);
    for (const l of labels) {
      const key = l.match(/^\{t\('(.+)'\)\}$/)?.[1];
      expect(key, l).toBeTruthy();
      expect(key in de, key).toBe(true);
    }
  });

  it('translates wallpaper names and preset chips', () => {
    expect(settings).toContain('<span>{t(g.label)}</span>');
    expect(settings).toContain('{t(p.label)}');
    for (const g of WALLPAPER_GRADIENTS) expect(g.label in de, g.label).toBe(true);
    expect(PINNED_APP_PRESETS.some((p) => p.label === 'Router Admin')).toBe(true);
    expect('Router Admin' in de).toBe(true);
  });

  it('translates the active downloads tooltip with the number left out of the key', () => {
    const key = dock.match(/hint: activeDownloadCount > 0 \? tf\('(.+?)', \{ n: activeDownloadCount \}\)/)?.[1];
    expect(key).toContain('{n}');
    expect(de[key]).toContain('{n}');
  });

  it('translates the names used when a shortcut has none', () => {
    for (const [file, word] of [[dock, 'App'], [dock, 'Downloader'], [drawer, 'External App'], [drawer, 'Web App']]) {
      expect(file).toContain(`|| t('${word}')`);
      expect(word in de, word).toBe(true);
    }
  });
});
