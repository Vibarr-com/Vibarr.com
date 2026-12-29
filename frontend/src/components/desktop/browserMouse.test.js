import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopBrowserWindow.svelte', import.meta.url)), 'utf8');
const fn = (name) => source.match(new RegExp(`\\n  function ${name}\\([\\s\\S]*?\\n  }\\n`))?.[0] || '';

// Runs the window's own pointer handlers against a canvas shown at its real size.
function mouse() {
  const sent = [];
  const captured = [];
  const canvas = {
    width: 800, height: 600, focus() {},
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
    setPointerCapture: (id) => captured.push(id),
  };
  const names = ['coordsForEvent', 'modifiersForEvent', 'buttonName', 'countClick', 'onCanvasPointerDown', 'onCanvasPointerUp', 'onCanvasPointerMove'];
  const h = new Function('canvasEl', 'sendWS', 'performance', `
    let lastMoveAt = -1000, vpWidth = 800, vpHeight = 600, lastClick = { button: -1, x: 0, y: 0, at: 0, count: 0 };
    const onFocus = () => {};
    ${names.map(fn).join('')}
    return { down: onCanvasPointerDown, up: onCanvasPointerUp, move: onCanvasPointerMove };
  `)(canvas, (m) => sent.push(m), { now: () => 0 });
  // Pointer events always report detail 0.
  const event = (init) => ({ detail: 0, button: 0, buttons: 0, pointerId: 5, clientX: 50, clientY: 50, timeStamp: 0, ...init });
  const click = (init) => {
    h.down(event(init));
    h.up(event(init));
    return sent.slice(-2).map((m) => m.clickCount);
  };
  return { click, sent, captured, move: (init) => h.move(event(init)) };
}

describe('mouse in the built-in browser', () => {
  it('counts quick clicks on one spot as double and triple clicks', () => {
    const m = mouse();
    expect(m.click({ timeStamp: 1000 })).toEqual([1, 1]);
    expect(m.click({ timeStamp: 1200, clientX: 52 })).toEqual([2, 2]);
    expect(m.click({ timeStamp: 1400 })).toEqual([3, 3]);
    expect(m.click({ timeStamp: 1600 })).toEqual([1, 1]);
  });

  it('starts over after a pause, in another place or with another button', () => {
    const m = mouse();
    m.click({ timeStamp: 1000 });
    expect(m.click({ timeStamp: 1600 })).toEqual([1, 1]);
    expect(m.click({ timeStamp: 1700, clientX: 90 })).toEqual([1, 1]);
    expect(m.click({ timeStamp: 1800, clientX: 90, button: 2 })).toEqual([1, 1]);
  });

  it('keeps the pointer while a button is held and says which one', () => {
    const m = mouse();
    m.click({ timeStamp: 1000 });
    expect(m.captured).toEqual([5]);
    m.move({ button: -1, buttons: 1 });
    expect(m.sent.at(-1)).toMatchObject({ action: 'move', button: 'left', buttons: 1 });
  });
});
