import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { applyDomTranslation, registerLocale } from './i18n.svelte.js';

/** The few DOM parts the page translator touches: one element holding one text node. */
function element(tag, text, attrs = {}) {
  const el = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    attrs: { ...attrs },
    closest: (sel) => (sel === '[data-no-i18n]' && 'data-no-i18n' in el.attrs ? el : null),
    matches: () => 'title' in el.attrs || 'aria-label' in el.attrs,
    querySelectorAll: () => [],
    hasAttribute: (name) => name in el.attrs,
    getAttribute: (name) => el.attrs[name] ?? null,
    setAttribute: (name, value) => { el.attrs[name] = value; },
    get textContent() { return el.text.nodeValue; },
  };
  el.text = { nodeType: 3, nodeValue: text, parentElement: el };
  return el;
}

describe('page translation of media titles', () => {
  beforeEach(() => {
    vi.stubGlobal('NodeFilter', { SHOW_TEXT: 4 });
    vi.stubGlobal('document', {
      createTreeWalker: (el) => {
        const nodes = [el.text];
        return { nextNode: () => nodes.shift() || null };
      },
    });
    registerLocale('es', { Up: 'Activo', Home: 'Inicio', Repairing: 'Reparando' });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    registerLocale('es', null);
  });

  it('leaves a title that equals an interface word alone, in the text and in its tooltip', () => {
    for (const [tag, title] of [['strong', 'Up'], ['h3', 'Home'], ['strong', 'HOME']]) {
      const el = element(tag, title, { title });
      applyDomTranslation(el, 'es');
      expect(el.text.nodeValue).toBe(title);
      expect(el.attrs.title).toBe(title);
    }
  });

  it('keeps following a title when the card is reused for another one', () => {
    const el = element('strong', 'Up', { title: 'Up' });
    applyDomTranslation(el, 'es');
    el.text.nodeValue = 'Home';
    el.attrs.title = 'Home';
    applyDomTranslation(el, 'es');
    expect(el.text.nodeValue).toBe('Home');
    expect(el.attrs.title).toBe('Home');
  });

  it('still translates interface headings, other tooltips and status notes', () => {
    const heading = element('strong', 'Home');
    applyDomTranslation(heading, 'es');
    expect(heading.text.nodeValue).toBe('Inicio');

    const hint = element('strong', 'Home', { title: 'Up' });
    applyDomTranslation(hint, 'es');
    expect(hint.text.nodeValue).toBe('Inicio');
    expect(hint.attrs.title).toBe('Activo');
    applyDomTranslation(hint, 'es');
    expect(hint.attrs.title).toBe('Activo');

    const status = element('span', 'Repairing', { title: 'Repairing' });
    applyDomTranslation(status, 'es');
    expect(status.text.nodeValue).toBe('Reparando');
    expect(status.attrs.title).toBe('Reparando');
  });
});
