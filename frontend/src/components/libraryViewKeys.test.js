import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./LibraryView.svelte', import.meta.url)), 'utf8');

// Presses Escape with the given windows open and says whether the title window closed.
function escapeClosesTitle(open) {
  const handler = source.match(/\n  function handleWindowKeydown\([\s\S]*?\n  }\n/)[0];
  return new Function('open', `
    const { detailTarget = null, searchModalTarget = null, removeTarget = null, onDemandTarget = null } = open;
    let closed = false;
    function closeDetail() { closed = true; }
    ${handler}
    handleWindowKeydown({ key: 'Escape' });
    return closed;
  `)(open);
}

describe('Escape in the library title window', () => {
  const detailTarget = { kind: 'movie', id: 1 };

  it('closes the title window when nothing is on top of it', () => {
    expect(escapeClosesTitle({ detailTarget })).toBe(true);
  });

  it('keeps the title window open while another window is on top of it', () => {
    expect(escapeClosesTitle({ detailTarget, searchModalTarget: {} })).toBe(false);
    expect(escapeClosesTitle({ detailTarget, removeTarget: {} })).toBe(false);
    expect(escapeClosesTitle({ detailTarget, onDemandTarget: {} })).toBe(false);
  });
});
