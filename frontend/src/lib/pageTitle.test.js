import { describe, it, expect } from 'vitest';
import { pageTitleFor } from './pageTitle.svelte.js';

describe('browser tab title', () => {
  it('names the open page, translated, once signed in', () => {
    expect(pageTitleFor({ route: 'media-queue', signedIn: true })).toBe('Download Queue · Vibarr');
    expect(pageTitleFor({ route: 'home', signedIn: true, translate: (s) => (s === 'Home' ? 'Inicio' : s) })).toBe('Inicio · Vibarr');
  });

  it('stays plain on the sign-in screen and for unknown pages', () => {
    expect(pageTitleFor({ route: 'media-queue', signedIn: false })).toBe('Vibarr');
    expect(pageTitleFor({ route: 'no-such-page', signedIn: true })).toBe('Vibarr');
  });
});
