// Keyboard shortcuts only reach a player that is on screen. A player kept mounted inside a
// hidden pane has no boxes, so it leaves the keys to the page.
export function playerOnScreen(shellEl, isFullscreen = false) {
  if (isFullscreen || !shellEl || typeof shellEl.getClientRects !== 'function') return true;
  return shellEl.getClientRects().length > 0;
}
