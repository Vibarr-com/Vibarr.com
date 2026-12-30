import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import JoinInviteView from './JoinInviteView.svelte';

const src = fs.readFileSync(fileURLToPath(new URL('./JoinInviteView.svelte', import.meta.url)), 'utf8');
const css = src.slice(src.indexOf('<style>'));
const rule = (selector) => {
  const at = css.indexOf(`${selector} {`);
  return at < 0 ? '' : css.slice(at, css.indexOf('}', at));
};
const buttons = [...src.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);

describe('invite screen', () => {
  it('shows a checking message and a language picker while the invite is looked up', () => {
    const { body } = render(JoinInviteView, { props: { code: 'abc' } });
    expect(body).toContain('id="join-interface-lang"');
    expect(body).toContain('Verifying your invite link');
  });

  it('lets long button labels wrap instead of cutting them off', () => {
    expect(buttons.length).toBeGreaterThan(2);
    for (const b of buttons) {
      expect(b, b).toMatch(/class="[^"]*\bauth-wide-btn\b/);
      expect(b, b).not.toMatch(/style="[^"]*height/);
    }
    const wide = rule('.auth-wide-btn');
    expect(wide).toMatch(/white-space:\s*normal/);
    expect(wide).toMatch(/height:\s*auto/);
    expect(wide).toMatch(/min-height:\s*4\dpx/);
  });

  it('keeps an error message in step with the chosen language', () => {
    expect(src).not.toMatch(/\b(lookupError|formError)\s*=\s*t\(/);
    expect(src).toContain('{t(lookupError)}');
    expect(src).toContain('{t(formError)}');
  });

  it('never translates the server name, the invite label or a username', () => {
    expect(src).toMatch(/<h1 data-no-i18n>\{invite\?\.instance_name/);
    expect(src).toMatch(/<span class="v-pill" data-no-i18n>\{invite\.label\}/);
    expect(src).toMatch(/<strong data-no-i18n>\{currentUser\.username\}/);
  });

  it('gives the language picker a finger-sized height on touch screens', () => {
    expect(css).toMatch(/@media \(pointer: coarse\) \{\s*\.auth-lang-select \{[^}]*height:\s*40px/);
  });
});
