import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const css = fs
  .readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), 'tokens.css'), 'utf8')
  .replace(/\/\*[\s\S]*?\*\//g, '');

function rulesFor(selector) {
  const out = [];
  for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const selectors = m[1].split(/,(?![^()]*\))/).map((s) => s.trim());
    if (selectors.includes(selector)) out.push(m[2]);
  }
  return out.join('\n');
}

describe('shared button styles', () => {
  const kinds = ['.v-btn', '.v-btn-ghost', '.v-btn-danger'];

  it.each(kinds)('%s looks switched off when disabled', (kind) => {
    for (const state of [':disabled', '[aria-disabled="true"]']) {
      const body = rulesFor(kind + state);
      expect(body, kind + state).toMatch(/opacity:\s*0\.\d+/);
      expect(body, kind + state).toMatch(/cursor:\s*not-allowed/);
    }
  });

  it.each(kinds)('%s does not light up on hover while disabled', (kind) => {
    expect(rulesFor(`${kind}:hover`), `${kind}:hover applies to disabled buttons too`).toBe('');
    expect(rulesFor(`${kind}:hover:where(:not(:disabled, [aria-disabled="true"]))`)).not.toBe('');
  });
});

describe('text wrapping', () => {
  it.each(['h1', 'h2', 'h3', 'h4'])('%s breaks into even lines', (tag) => {
    expect(rulesFor(tag)).toMatch(/text-wrap:\s*balance/);
  });

  it('paragraphs avoid a lone last word', () => {
    expect(rulesFor('p')).toMatch(/text-wrap:\s*pretty/);
  });
});

describe('page bar on phones', () => {
  it('drops the section path, which repeats the top bar title', () => {
    const phone = css.match(/@media \(max-width: 640px\)\s*\{\s*\.crumb-path\s*\{([^}]*)\}/);
    expect(phone && phone[1]).toMatch(/display:\s*none/);
  });
});
