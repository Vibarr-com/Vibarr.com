import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./ExternalPlayerModal.svelte', import.meta.url)), 'utf8');
const rule = (selector) => {
  const at = source.indexOf(`\n  ${selector} {`);
  return at < 0 ? '' : source.slice(at, source.indexOf('}', at));
};
const px = (block, prop) => Number((block.match(new RegExp(`(?:^|[\\s;{])${prop}: (\\d+)px`)) || [])[1] || 0);

describe('external player window on a phone', () => {
  it('has a close button big enough for a thumb', () => {
    expect(px(rule('.epm-close'), 'width')).toBeGreaterThanOrEqual(40);
    expect(px(rule('.epm-close'), 'height')).toBeGreaterThanOrEqual(40);
  });

  it('keeps every action at least 40px tall', () => {
    for (const selector of ['.epm-btn-copy', '.epm-btn-sec', '.epm-btn-ghost', '.epm-player-card']) {
      expect(px(rule(selector), 'min-height'), selector).toBeGreaterThanOrEqual(40);
    }
  });
});
