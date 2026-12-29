import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import LoginView from './LoginView.svelte';
import de from '../lib/locales/de.js';
import ru from '../lib/locales/ru.js';
import hu from '../lib/locales/hu.js';

const src = fs.readFileSync(fileURLToPath(new URL('./LoginView.svelte', import.meta.url)), 'utf8');
const css = src.slice(src.indexOf('<style>'));
const rule = (selector) => {
  const at = css.indexOf(`${selector} {`);
  return at < 0 ? '' : css.slice(at, css.indexOf('}', at));
};
const buttons = [...src.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);

describe('sign-in screen', () => {
  it('renders the form with a language picker', () => {
    const { body } = render(LoginView, { props: {} });
    expect(body).toContain('id="login-interface-lang"');
    expect(body).toContain('autocomplete="current-password"');
  });

  it('lets long button labels wrap instead of cutting them off', () => {
    expect(buttons.length).toBeGreaterThan(3);
    for (const b of buttons) {
      expect(b, b).toMatch(/class="[^"]*\bauth-wide-btn\b/);
      expect(b, b).not.toMatch(/style="[^"]*height/);
    }
    const wide = rule('.auth-wide-btn');
    expect(wide).toMatch(/white-space:\s*normal/);
    expect(wide).toMatch(/height:\s*auto/);
    expect(wide).toMatch(/min-height:\s*4\dpx/);
    for (const sel of ['.exp-renew-btn', '.hh-switch-btn', '.dev-reset-btn']) {
      expect(rule(sel), sel).not.toMatch(/(^|[\s;{])height:\s*\d+px/);
    }
  });

  it('keeps an error message in step with the chosen language', () => {
    expect(src).not.toMatch(/\b(authError|detail)\s*[=:]\s*t\(/);
    expect(src).toContain('{t(authError)}');
    expect(src).toContain('{t(expiredState.detail)}');
  });

  it('has a translation for the expired-access message the server sends', () => {
    const key = 'Your access has expired.';
    expect(src).toContain(`data?.detail || '${key}'`);
    for (const loc of [de, ru, hu]) {
      expect(loc[key]).toBeTruthy();
      expect(loc[key]).not.toBe(key);
    }
  });

  it('gives the language picker a finger-sized height on touch screens', () => {
    expect(css).toMatch(/@media \(pointer: coarse\) \{\s*\.auth-lang-select \{[^}]*height:\s*40px/);
  });
});
