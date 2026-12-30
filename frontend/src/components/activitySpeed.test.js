import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { speedPresetFor } from './activitySpeed.js';

const view = fs.readFileSync(fileURLToPath(new URL('./ActivityView.svelte', import.meta.url)), 'utf8');

describe('speed limit box', () => {
  it('shows the limit that is really active', () => {
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 10240 }])).toEqual({ preset: '10240', customMB: 0 });
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 0 }, { client_id: 2, limit_kbps: 0 }])).toEqual({ preset: '0', customMB: 0 });
  });

  it('shows a limit that is not on the list as custom, in MB/s', () => {
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 15360 }])).toEqual({ preset: 'custom', customMB: 15 });
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 300 }])).toEqual({ preset: 'custom', customMB: 1 });
  });

  it('shows custom when the clients disagree, without inventing a number', () => {
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 5120 }, { client_id: 2, limit_kbps: 0 }])).toEqual({ preset: 'custom', customMB: 0 });
  });

  it('ignores clients that could not be read and says nothing when none answered', () => {
    expect(speedPresetFor([{ client_id: 1, limit_kbps: 5120 }, { client_id: 2, error: 'offline' }])).toEqual({ preset: '5120', customMB: 0 });
    expect(speedPresetFor([{ client_id: 2, error: 'offline' }])).toBeNull();
    expect(speedPresetFor([])).toBeNull();
    expect(speedPresetFor(undefined)).toBeNull();
  });

  it('lets no older queue answer put the previous limit back after a change', () => {
    const apply = view.slice(view.indexOf('async function applySpeedLimit('));
    const body = apply.slice(0, apply.indexOf('\n  }\n'));
    const set = body.indexOf('liveSpeedLimits = d.clients;');
    expect(set).toBeGreaterThan(-1);
    expect(body.slice(set)).toContain('lastActionSeq = ++pollSeq;');
  });

  it('is kept in step with the clients by the queue screen', () => {
    expect(view).toContain('speedPresetFor(liveSpeedLimits)');
    expect(view).toContain('speedPreset = appliedSpeedPreset;');
  });
});
