import { describe, it, expect } from 'vitest';
import { reloadReplacesEmailForm } from './NotificationsView.svelte';

describe('email form when the notifications page reloads its data', () => {
  it('takes the saved settings on first load and when nothing is unsaved', () => {
    expect(reloadReplacesEmailForm({ loaded: false, dirty: false })).toBe(true);
    expect(reloadReplacesEmailForm({ loaded: true, dirty: false })).toBe(true);
    expect(reloadReplacesEmailForm({ loaded: false, dirty: true })).toBe(true);
  });

  it('keeps what was typed, a typed password included, until it is saved', () => {
    expect(reloadReplacesEmailForm({ loaded: true, dirty: true })).toBe(false);
  });
});
