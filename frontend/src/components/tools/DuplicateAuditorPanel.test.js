import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the component's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./DuplicateAuditorPanel.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

function load(name) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
  if (!node) throw new Error(`no function ${name}`);
  const ctx = vm.createContext({ Boolean });
  vm.runInContext(source.slice(node.start, node.end), ctx);
  return ctx[name];
}

describe('which files can be moved to the recycle bin', () => {
  const kept = { rel_path: 'a.mkv', suggested_keep: true, referenced: true };
  const spare = { rel_path: 'b.mkv', suggested_keep: false, referenced: false, is_hardlink: false };

  it('offers an unreferenced spare copy', () => {
    expect(load('canTrashFile')({ files: [kept, spare] }, spare)).toBe(true);
  });

  it('never offers the copy to keep', () => {
    expect(load('canTrashFile')({ files: [kept, spare] }, kept)).toBe(false);
  });

  it('never offers a hardlinked file, which frees no space', () => {
    const link = { ...spare, is_hardlink: true };
    expect(load('canTrashFile')({ files: [kept, link], category: 'hardlink' }, link)).toBe(false);
    expect(load('canTrashFile')({ files: [link], category: 'orphan' }, link)).toBe(false);
  });

  it('never offers one version of a title kept in several versions on purpose', () => {
    const second = { ...spare, referenced: true };
    expect(load('canTrashFile')({ files: [kept, second], intentional_multi_slot: true }, second)).toBe(false);
  });

  it('is what the list uses', () => {
    expect(source).toContain('{@const canTrash = canTrashFile(grp, file)}');
  });
});

describe('phone layout', () => {
  it('gives every button a 40px touch target on narrow screens', () => {
    const phone = source.slice(source.indexOf('@media (max-width: 640px)'));
    expect(phone).toMatch(/\.dup-tab, \.xs-act \{ min-height: 40px; \}/);
    expect(phone).toMatch(/\.dup-s-clr \{ width: 40px; height: 40px;/);
  });
});

describe('translations', () => {
  const codes = ['cs', 'de', 'es', 'fr', 'hu', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'sv', 'tr', 'uk', 'zh-CN', 'zh-TW'];
  const keys = [...source.matchAll(/\btf?\('((?:[^'\\]|\\.)*)'/g)].map((m) => m[1]);

  it('has every visible string in every language', async () => {
    expect(keys.length).toBeGreaterThan(40);
    for (const code of codes) {
      const map = (await import(`../../lib/locales/${code}.js`)).default;
      const missing = keys.filter((k) => typeof map[k] !== 'string' || !map[k]);
      expect(missing, code).toEqual([]);
    }
  });
});

describe('a scan that stopped early', () => {
  it('reads the same field the server sends and tells the owner', () => {
    expect(source).toContain('{#if report.truncated}');
    const server = readFileSync(fileURLToPath(new URL('../../../../internal/cleanup/duplicates.go', import.meta.url)), 'utf8');
    expect(server).toContain('`json:"truncated"`');
  });
});
