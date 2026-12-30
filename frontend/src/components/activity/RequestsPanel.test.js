import { readFileSync } from 'node:fs';
import { describe, it, expect, vi } from 'vitest';
import { render } from 'svelte/server';
import RequestsPanel from './RequestsPanel.svelte';

// The icons play no part here, and the full icon set is slow to load.
vi.mock('@lucide/svelte', () => {
  const icon = () => {};
  return {
    Inbox: icon, Check: icon, X: icon, Plus: icon, Trash2: icon, AlertTriangle: icon, Play: icon, Zap: icon, Search: icon,
    ThumbsUp: icon, ShieldAlert: icon, ShieldCheck: icon, RefreshCw: icon, RotateCcw: icon,
  };
});

const view = readFileSync(new URL('../ActivityView.svelte', import.meta.url), 'utf8');

describe('a request typed by hand', () => {
  it('starts without a year, so an older title is not looked up under the wrong one', () => {
    const start = Number(view.match(/let newReqYear = \$state\((\d+)\)/)[1]);
    expect(start).toBe(0);
    const { body } = render(RequestsPanel, {
      props: { showNewReq: true, newReqTitle: '', newReqType: 'movie', newReqYear: start },
    });
    expect(body).toMatch(/<option value="0" selected[^>]*>Not sure<\/option>/);
    expect(body).not.toContain('activityview-input-3-custom');
  });
});
