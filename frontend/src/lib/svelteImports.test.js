import { describe, expect, it } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const src = fileURLToPath(new URL('..', import.meta.url));
const helpers = ['afterUpdate', 'flushSync', 'getContext', 'mount', 'onDestroy', 'onMount', 'setContext', 'tick', 'unmount', 'untrack'];

function sources(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) return sources(p);
    return /\.(svelte|js)$/.test(e.name) && !/\.test\.js$/.test(e.name) ? [p] : [];
  });
}

/** Svelte helpers a file calls without importing or declaring them; the build does not report these. */
function missing(text) {
  return helpers.filter((name) =>
    new RegExp(`(?<![\\w.$])${name}\\(`).test(text)
    && !new RegExp(`import\\s*\\{[^}]*\\b${name}\\b[^}]*\\}\\s*from`).test(text)
    && !new RegExp(`(function|const|let)\\s+${name}\\b`).test(text));
}

describe('svelte helpers', () => {
  it('are imported wherever they are called', () => {
    const wrong = sources(src).flatMap((f) => missing(fs.readFileSync(f, 'utf8')).map((n) => `${path.relative(src, f)}: ${n}`));
    expect(wrong).toEqual([]);
  });
});
