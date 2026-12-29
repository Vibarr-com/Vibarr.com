import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, it, expect } from 'vitest';

describe('hint for protected ntfy topics', () => {
  it('names the address parameter the server sends as an access token', () => {
    const source = readFileSync(fileURLToPath(new URL('./NotificationsView.svelte', import.meta.url)), 'utf8');
    const hint = source.match(/For protected ntfy topics, append <code>(.*?)<\/code>/);
    expect(hint?.[1]).toBe('?token=tk_...');
  });
});
