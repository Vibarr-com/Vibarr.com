import { describe, it, expect, vi } from 'vitest';
import { LiveEvents, SUBSCRIBED_EVENTS } from './events.svelte.js';

describe('LiveEvents resync handling', () => {
  it('subscribes to resync and triggers downloads + library refresh', async () => {
    expect(SUBSCRIBED_EVENTS).toContain('resync');

    let capturedHandler = null;
    const mockSubscribe = vi.fn((types, handler) => {
      capturedHandler = handler;
      return () => {};
    });

    const store = new LiveEvents({ subscribe: mockSubscribe, close: () => {}, debounceMs: 5 });
    const refreshes = [];
    store.connect((scopes) => refreshes.push([...scopes].sort()));

    capturedHandler({ type: 'resync', data: '{"reason":"replay_truncated"}' });

    await new Promise((r) => setTimeout(r, 25));
    expect(refreshes).toEqual([['downloads', 'library']]);
    store.disconnect();
  });
});
