import fs from 'fs';
import path from 'path';
import { describe, it, expect } from 'vitest';
import { parse } from 'svelte/compiler';
import de from '../../lib/locales/de.js';

const PANELS = ['ConvertInspector', 'IntentProfileBuilder', 'ProfileSimulator', 'GpuWorkersPanel', 'SystemDoctorPanel'];

// Names that read the same in every language.
const SAME_EVERYWHERE = new Set(['fps', 'HDR/DV', 'Atmos', 'HEVC/AV1', 'GB VRAM', 'Apple VideoToolbox', 'NVIDIA NVENC', 'Intel QuickSync', 'Linux VAAPI', 'CPU', 'HEVC', 'anime-1080p-compact']);
const FALLBACK_VALUES = new Set(['media_dir', 'host', 'cpu', '-bit']);
const SHOWN_ATTRS = new Set(['title', 'placeholder', 'aria-label', 'label']);
const known = new Set(Object.keys(de).map((k) => k.toLowerCase()));

const clean = (s) => s.replace(/\s+/g, ' ').replace(/^[\s·—–•|(]+|[\s·—–•|)]+$/g, '');
const isWords = (s) => /\p{L}{3}/u.test(s) && !SAME_EVERYWHERE.has(s) && !FALLBACK_VALUES.has(s);

function untranslated(name) {
  const ast = parse(fs.readFileSync(path.join(import.meta.dirname, `${name}.svelte`), 'utf8'), { modern: true });
  const raw = [];
  const missing = [];

  function visit(node, shown) {
    if (!node || typeof node !== 'object') return;
    if (Array.isArray(node)) {
      node.forEach((n) => visit(n, shown));
      return;
    }
    if (node.type === 'Comment' || node.type === 'ConstTag' || (node.type === 'RegularElement' && ['code', 'pre'].includes(node.name))) return;
    if (node.type === 'Text') {
      if (shown && isWords(clean(node.data))) raw.push(clean(node.data));
      return;
    }
    if (node.type === 'Attribute') {
      visit(node.value, SHOWN_ATTRS.has(node.name));
      return;
    }
    if (node.type === 'CallExpression') {
      const fn = node.callee.name || node.callee.expression?.callee?.name;
      if (fn === 't' || fn === 'tf') {
        const key = node.arguments[0];
        if (key.type === 'Literal' && !known.has(key.value.toLowerCase())) missing.push(key.value);
        if (key.type !== 'Literal') visit(key, false);
        visit(node.arguments.slice(1), false);
        return;
      }
      visit(node.callee, false);
      visit(node.arguments, fn === 'onNotice');
      return;
    }
    if (node.type === 'Literal' && shown && typeof node.value === 'string' && isWords(clean(node.value))) raw.push(node.value);
    if (node.type === 'TemplateElement' && shown && isWords(clean(node.value.cooked))) raw.push(node.value.cooked);
    if (node.type === 'ConditionalExpression' || node.type === 'IfBlock') {
      visit(node.test, false);
      for (const k of ['consequent', 'alternate']) visit(node[k], shown);
      return;
    }
    if (node.type === 'BinaryExpression' || node.type === 'MemberExpression') {
      visit(node.left ?? node.object, false);
      visit(node.right ?? node.property, false);
      return;
    }
    for (const [k, v] of Object.entries(node)) {
      if (k === 'loc' || k === 'metadata' || k === 'parent') continue;
      visit(v, shown);
    }
  }

  visit(ast.fragment, true);
  visit(ast.instance?.content, false);
  return { raw, missing };
}

describe('convert, profile and doctor panels', () => {
  for (const name of PANELS) {
    it(`${name} shows no text that skips the translations`, () => {
      expect(untranslated(name)).toEqual({ raw: [], missing: [] });
    });
  }

  it('has every label the panels look up from a list', () => {
    const labels = PANELS.flatMap((name) => {
      const src = fs.readFileSync(path.join(import.meta.dirname, `${name}.svelte`), 'utf8');
      return [...src.matchAll(/\blabel: '([^']+)'/g)].map((m) => m[1]);
    });
    expect(labels.length).toBeGreaterThan(20);
    expect(labels.filter((l) => l !== 'CAM' && l !== '3D' && !known.has(l.toLowerCase()))).toEqual([]);
  });
});
