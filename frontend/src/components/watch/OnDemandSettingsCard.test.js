import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./OnDemandSettingsCard.svelte', import.meta.url)), 'utf8');

// Fills in the session line of the card the way the page does.
function peersText(s) {
  const line = source.match(/\{#if s\.protocol === 'torrent'\}(.*?)\{\/if\}/)[1];
  return line.replace(/\{([^}]+)\}/g, (_, expr) => String(new Function('s', 't', `return ${expr};`)(s, (v) => v)));
}

describe('active on-demand session line', () => {
  it('says 0 when a torrent has no peers yet', () => {
    expect(peersText({ protocol: 'torrent' })).toBe(' · 0 peers');
    expect(peersText({ protocol: 'torrent', peers: 4 })).toBe(' · 4 peers');
  });
});
