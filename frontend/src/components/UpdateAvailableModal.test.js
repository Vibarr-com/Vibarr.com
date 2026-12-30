import { describe, it, expect } from 'vitest';
import { render } from 'svelte/server';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import UpdateAvailableModal from './UpdateAvailableModal.svelte';
import es from '../lib/locales/es.js';
import { uiLocale } from '../lib/i18n.svelte.js';

const base = {
  current_version: '0.9.0',
  latest_version: '1.0.0',
  update_available: true,
  install_method: 'binary',
  upgrade_command: 'curl -fsSLO https://vibarr.com/x.tar.gz',
  summary: 'Plain summary.',
  release_url: 'https://vibarr.com/download/',
  release_notes_url: 'https://github.com/Vibarr-com/Vibarr.com/releases/tag/v1.0.0',
};

const html = (status) => render(UpdateAvailableModal, { props: { open: true, status: { ...base, ...status } } }).body;
const hrefs = (body) => [...body.matchAll(/href="([^"]*)"/g)].map((m) => m[1]);

describe('update window links', () => {
  it('keeps links to the project website and its release pages', () => {
    expect(hrefs(html({}))).toEqual([
      'https://github.com/Vibarr-com/Vibarr.com/releases/tag/v1.0.0',
      'https://vibarr.com/download/',
    ]);
  });

  it.each([
    'https://example.com/download/',
    'https://vibarr.com.example.com/download/',
    'https://vibarr.com@example.com/download/',
    'https://user@vibarr.com/download/',
    'https://vibarr.com:8443/download/',
    'https://github.com/someone-else/Vibarr.com/releases/latest',
    'https://github.com/Vibarr-com/../someone-else/tool',
    'http://vibarr.com/download/',
    'javascript:alert(1)',
  ])('falls back to the built-in pages for %s', (link) => {
    expect(hrefs(html({ release_url: link, release_notes_url: link }))).toEqual([
      'https://github.com/Vibarr-com/Vibarr.com/releases/latest',
      'https://vibarr.com/download/',
    ]);
  });
});

describe('update window text', () => {
  it('shows markup in the summary and version as plain text', () => {
    const body = html({
      summary: '<img src=x onerror=alert(1)><script>alert(2)</script>',
      latest_version: '<b>9</b>',
    });
    expect(body).not.toContain('<img');
    expect(body).not.toContain('<script>alert(2)');
    expect(body).not.toContain('<b>9</b>');
    expect(body).toContain('&lt;img src=x onerror=alert(1)>');
  });
});

describe('update window upgrade steps', () => {
  it('shows the instructions on their own when there is no command to copy', () => {
    const body = html({ upgrade_command: '', upgrade_instructions: 'Download the package.' });
    expect(body).toContain('Download the package.');
    expect(body).not.toContain('Copy Command');
    expect(html({})).toContain('Copy Command');
  });
});

describe('update window language', () => {
  it('has a translation for every text it shows', () => {
    const source = fs.readFileSync(fileURLToPath(new URL('./UpdateAvailableModal.svelte', import.meta.url)), 'utf8');
    const keys = [...source.matchAll(/\btf?\(\s*'([^']+)'/g)].map((m) => m[1]);
    expect(keys.length).toBeGreaterThan(20);
    expect(keys.filter((k) => !(k in es))).toEqual([]);
  });

  it('shows the last check as a local date and time', () => {
    const at = '2026-12-28T12:34:56Z';
    const local = new Intl.DateTimeFormat(uiLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(at));
    expect(html({ checked_at: at })).toContain(`Checked ${local}`);
    expect(html({ checked_at: 'not a date' })).not.toContain('Checked ');
  });
});
