import { afterEach, beforeAll, describe, it, expect, vi } from 'vitest';
import { render } from 'svelte/server';
import ContinueRail from './ContinueRail.svelte';
import de from '../lib/locales/de.js';
import { registerLocale, setLang } from '../lib/i18n.svelte.js';

// The icons play no part here, and the full icon set is slow to load.
vi.mock('@lucide/svelte', () => ({ Play: () => {}, X: () => {}, Clock: () => {} }));

const items = [{ root_id: 'a', rel_path: 'b.mkv', title: 'Sintel', duration_s: 1200, position_s: 600, percent: 50 }];

describe('continue watching rail', () => {
  beforeAll(() => registerLocale('de', de));
  afterEach(() => setLang('en'));

  it('shows the time left and the button labels in the chosen language', () => {
    setLang('de');
    const { body } = render(ContinueRail, { props: { items } });
    expect(body).toContain('noch 10 Min.');
    expect(body).toContain('aria-label="Sintel fortsetzen, noch 10 Min."');
    expect(body).toContain('aria-label="Sintel entfernen"');
    expect(body).toContain('Weiterschauen');
  });

  it('stays the same in English', () => {
    const { body } = render(ContinueRail, { props: { items } });
    expect(body).toContain('aria-label="Resume Sintel, 10 min left"');
    expect(body).toContain('aria-label="Remove Sintel"');
  });
});
