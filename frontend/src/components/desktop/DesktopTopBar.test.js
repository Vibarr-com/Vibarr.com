import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (rel) => fs.readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8');
const topBar = read('./DesktopTopBar.svelte');
const app = read('../../App.svelte');

describe('update notice in Desktop Mode', () => {
  it('shows a button that opens the update window when an update is waiting', () => {
    expect(topBar).toMatch(/updateStatus = null/);
    expect(topBar).toMatch(/\{#if updateStatus\?\.update_available\}[\s\S]{0,400}onOpenUpdate\?\.\(\)/);
    expect(topBar).toMatch(/aria-label=\{updateStatus\.security_urgent \? t\('Security Update Available'\) : t\('Update Available'\)\}/);
  });

  it('is handed the update status and opens the same window as Classic Mode', () => {
    const mount = app.slice(app.indexOf('<DesktopTopBar'), app.indexOf('onRefreshPulse={refreshDesktopPulse}'));
    expect(mount).toMatch(/updateStatus=\{isOwner \? updateStatus : null\}/);
    expect(mount).toMatch(/onOpenUpdate=\{\(\) => \(updateModalOpen = true\)\}/);
  });
});
