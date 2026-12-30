import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { playerOnScreen } from './cinemaKeys.js';

const player = fs.readFileSync(fileURLToPath(new URL('./CinemaPlayer.svelte', import.meta.url)), 'utf8');

const shown = { getClientRects: () => [{ width: 640, height: 360 }] };
const hidden = { getClientRects: () => [] };

describe('player keyboard shortcuts', () => {
  it('are live while the player is on screen', () => {
    expect(playerOnScreen(shown)).toBe(true);
  });

  it('are off while the player sits in a hidden pane', () => {
    expect(playerOnScreen(hidden)).toBe(false);
    expect(playerOnScreen(hidden, false)).toBe(false);
  });

  it('stay live in fullscreen and when the player box is not known yet', () => {
    expect(playerOnScreen(hidden, true)).toBe(true);
    expect(playerOnScreen(null)).toBe(true);
    expect(playerOnScreen({})).toBe(true);
  });

  it('are checked before any key is handled or swallowed', () => {
    const handler = player.slice(player.indexOf('function onKeyDown(e)'));
    const gate = handler.indexOf('if (!playerOnScreen(shellEl, isFullscreen)) return;');
    expect(gate).toBeGreaterThan(-1);
    expect(gate).toBeLessThan(handler.indexOf('switch (e.key)'));
    expect(gate).toBeLessThan(handler.indexOf('preventDefault'));
  });
});
