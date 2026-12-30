import fs from 'node:fs';
import path from 'node:path';
import { describe, it, expect } from 'vitest';
import es from '../../lib/locales/es.js';

const dir = import.meta.dirname;
const panels = fs.readdirSync(dir).filter((f) => f.endsWith('.svelte')).map((f) => ({ name: f, src: fs.readFileSync(path.join(dir, f), 'utf8') }));
const known = new Set(Object.keys(es).map((k) => k.toLowerCase()));

describe('Activity screens in other languages', () => {
  it('have a translation for every sentence they ask for', () => {
    const missing = panels.flatMap(({ name, src }) =>
      [...src.matchAll(/\btf?\(\s*'((?:[^'\\]|\\.)+)'/g)]
        .map((m) => m[1].replace(/\\'/g, "'"))
        .filter((key) => !known.has(key.toLowerCase()))
        .map((key) => `${name}: ${key}`),
    );
    expect(missing).toEqual([]);
  });

  it('have a translation for every request and issue status', () => {
    const statuses = ['Pending', 'Approved', 'Denied', 'Fulfilled', 'Still open', 'In progress', 'Resolved', 'Dismissed'];
    expect(statuses.filter((s) => !known.has(s.toLowerCase()))).toEqual([]);
  });

  it('translate every notice before showing it', () => {
    const bare = panels.flatMap(({ name, src }) =>
      src.split('\n')
        .filter((line) => /onNotice\?\.\(|(?:Error|error) = |^\s*[?:] ['`]/.test(line))
        .filter((line) => /(?:\(|\|\| |[?:=] )(?:'[A-Z]|`[A-Z])/.test(line.replace(/\btf?\((?:[\w.]+ \|\| )?'/g, 'T("')))
        .map((line) => `${name}: ${line.trim()}`),
    );
    expect(bare).toEqual([]);
  });
});
