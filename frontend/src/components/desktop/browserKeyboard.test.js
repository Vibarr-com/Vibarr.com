import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopBrowserWindow.svelte', import.meta.url)), 'utf8');
const fn = (name) => source.match(new RegExp(`\\n  function ${name}\\([\\s\\S]*?\\n  }\\n`))[0];

// Runs the window's own key handler and returns the message it sends to the browser.
function press(platform, init) {
  const sent = [];
  const e = {
    key: '', code: '', keyCode: 0, altKey: false, ctrlKey: false, metaKey: false, shiftKey: false,
    preventDefault() {}, getModifierState: () => false, ...init,
  };
  const helper = source.includes('function typedText(') ? fn('typedText') : '';
  new Function('navigator', 'sendWS', 'e', `${fn('modifiersForEvent')}${helper}${fn('onCanvasKeyDown')} onCanvasKeyDown(e);`)(
    { platform, userAgent: '' }, (m) => sent.push(m), e,
  );
  return sent[0];
}

const altGraph = (name) => name === 'AltGraph';

describe('typing in the built-in browser', () => {
  it('types Option characters on a Mac', () => {
    expect(press('MacIntel', { key: '@', code: 'KeyL', altKey: true })).toMatchObject({ text: '@', modifiers: 0 });
    expect(press('MacIntel', { key: 'Ł', code: 'KeyL', altKey: true, shiftKey: true })).toMatchObject({ text: 'Ł', modifiers: 8 });
  });

  it('types AltGr characters on Windows', () => {
    const e = { key: '@', code: 'KeyQ', altKey: true, ctrlKey: true, getModifierState: altGraph };
    expect(press('Win32', e)).toMatchObject({ text: '@', modifiers: 0 });
  });

  it('keeps shortcuts as shortcuts', () => {
    expect(press('Win32', { key: 'd', altKey: true })).toMatchObject({ text: '', modifiers: 1 });
    expect(press('MacIntel', { key: 'a', metaKey: true })).toMatchObject({ text: '', modifiers: 4 });
    expect(press('MacIntel', { key: 'a', ctrlKey: true, altKey: true })).toMatchObject({ text: '', modifiers: 3 });
  });

  it('types plain characters and Enter', () => {
    expect(press('Win32', { key: 'A', shiftKey: true })).toMatchObject({ text: 'A', modifiers: 8 });
    expect(press('Win32', { key: 'Enter' })).toMatchObject({ text: '\r', modifiers: 0 });
  });
});
