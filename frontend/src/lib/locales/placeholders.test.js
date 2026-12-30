import fs from 'fs';
import path from 'path';
import { describe, it, expect } from 'vitest';

const dir = import.meta.dirname;
const codes = fs
  .readdirSync(dir)
  .filter((f) => f.endsWith('.js') && !f.endsWith('.test.js'))
  .map((f) => f.slice(0, -3))
  .sort();

const locales = {};
for (const code of codes) {
  locales[code] = (await import(/* @vite-ignore */ path.join(dir, `${code}.js`))).default;
}

// Everything between braces counts, so "{ count }", "{Count}" and "{кількість}" are caught too.
export const braceTokens = (s) => (s.match(/\{[^{}]*\}/g) || []).sort();
const count = (s, ch) => s.split(ch).length - 1;

export function placeholderProblems(map) {
  const out = [];
  for (const [k, v] of Object.entries(map)) {
    const want = braceTokens(k).join(' ');
    const got = braceTokens(v).join(' ');
    if (want !== got) {
      out.push(`${JSON.stringify(k)}: expected [${want}] got [${got}]`);
    } else if (count(v, '{') !== count(k, '{') || count(v, '}') !== count(k, '}')) {
      out.push(`${JSON.stringify(k)}: stray brace in ${JSON.stringify(v)}`);
    }
  }
  return out;
}

describe('locale placeholders', () => {
  it('finds every bundled language', () => {
    expect(codes.length).toBeGreaterThanOrEqual(17);
    for (const code of ['cs', 'hu', 'pl', 'ru', 'sv', 'uk']) expect(codes).toContain(code);
  });

  it('reports a missing, renamed, translated, repeated or broken placeholder', () => {
    const bad = {
      '{count} files': 'файлов',
      '{name} left': '{Name} ушёл',
      'Step {n} of {total}': 'Шаг {н} из {total}',
      '{a} and {b}': '{a} и {a}',
      'Hello {user}': 'Привет {user',
      'Up to { max }': 'До {max}',
      '{n} ok': '{n} ок',
    };
    const problems = placeholderProblems(bad);
    expect(problems.length).toBe(6);
    expect(problems.join('\n')).not.toContain('"{n} ok"');
  });

  for (const code of codes) {
    it(`${code}: each line keeps the placeholders of its English text`, () => {
      expect(placeholderProblems(locales[code])).toEqual([]);
    });
  }
});
