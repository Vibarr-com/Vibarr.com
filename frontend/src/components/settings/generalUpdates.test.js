import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import GeneralSettings from './GeneralSettings.svelte';

const settingsView = readFileSync(fileURLToPath(new URL('../SettingsView.svelte', import.meta.url)), 'utf8');
const box = (on) => {
  const settings = { check_for_updates: on, auth_mode: 'local' };
  const { body } = render(GeneralSettings, { props: { draft: settings, saved: settings } });
  return body.match(/<input[^>]*id="settings-check-for-updates"[^>]*>/)?.[0] ?? '';
};

describe('update check switch', () => {
  it('shows the saved choice on the General page', () => {
    expect(box(true)).toMatch(/\bchecked\b/);
    expect(box(false)).toContain('type="checkbox"');
    expect(box(false)).not.toMatch(/\bchecked\b/);
  });

  it('is part of what the page saves, as a yes or no', () => {
    const list = (name) => settingsView.match(new RegExp(`const ${name} = [^;]*;`))[0];
    expect(list('EDITABLE_GENERAL_KEYS')).toContain("'check_for_updates'");
    expect(list('BOOL_GENERAL_KEYS')).toContain("'check_for_updates'");
  });
});
