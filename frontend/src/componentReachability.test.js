import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const srcDir = fileURLToPath(new URL('.', import.meta.url));

// Screens a person must be able to reach from the running app.
const REQUIRED = [
  'UpdateAvailableModal',
  'ImportListsPanel',
  'DuplicateAuditorPanel',
  'CollectionsModal',
  'SupportBundleModal',
  'ExternalPlayerModal',
  'EditionPickerPill',
  'IptvMultiviewModal',
  'PlaylistsPanel',
  'TrailerPreviewModal',
  'SubtitleUploadModal',
  'CinemaShortcutHud',
  'DesktopCommandPalette',
  'LaunchReadinessCard',
];

// Built but not yet mounted by the screen that should host them. Remove a name in the same change that
// mounts it; nothing may be added here.
const NOT_YET_MOUNTED = [
  'ImportListsPanel',
  'DuplicateAuditorPanel',
  'CollectionsModal',
  'ExternalPlayerModal',
  'EditionPickerPill',
  'IptvMultiviewModal',
  'PlaylistsPanel',
  'TrailerPreviewModal',
  'SubtitleUploadModal',
  'CinemaShortcutHud',
  'LaunchReadinessCard',
];

function sourceFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) sourceFiles(full, out);
    else if (/\.(svelte|js|ts)$/.test(entry.name) && !/\.test\.(js|ts)$/.test(entry.name)) out.push(full);
  }
  return out;
}

const files = sourceFiles(srcDir).map((file) => ({ file, text: fs.readFileSync(file, 'utf8') }));

function importers(name) {
  const own = `${name}.svelte`;
  const pattern = new RegExp(`(?:from\\s+|import\\s*\\(\\s*)['"][^'"]*/${name}\\.svelte['"]`);
  return files.filter((f) => path.basename(f.file) !== own && pattern.test(f.text)).map((f) => path.relative(srcDir, f.file));
}

describe('every shipped screen is mounted somewhere', () => {
  it('finds each component file', () => {
    for (const name of REQUIRED) {
      expect(files.some((f) => path.basename(f.file) === `${name}.svelte`), `${name}.svelte exists`).toBe(true);
    }
  });

  it('has an importer for each one that is not listed as waiting for its host screen', () => {
    const orphans = REQUIRED.filter((name) => !NOT_YET_MOUNTED.includes(name) && importers(name).length === 0);
    expect(orphans).toEqual([]);
  });

  it('keeps the waiting list honest: only required names, and none that is already mounted', () => {
    expect(NOT_YET_MOUNTED.filter((name) => !REQUIRED.includes(name))).toEqual([]);
    expect(NOT_YET_MOUNTED.filter((name) => importers(name).length > 0)).toEqual([]);
    expect(NOT_YET_MOUNTED.length).toBeLessThanOrEqual(11);
  });
});
