import { describe, it, expect } from 'vitest';
import * as modal from './HouseholdSwitcherModal.svelte';

const profile = (extra) => modal.toProfile({ id: 3, username: 'Sam', role: 'member', ...extra });

describe('household profile tiles', () => {
  it('does not ask for a PIN when the profile has none and needs its password', () => {
    expect(modal.tileAction(profile({ requires_pin: true, requires_full_login: true }))).toBe('password');
  });

  it('asks for the PIN when the profile has one', () => {
    expect(modal.tileAction(profile({ requires_pin: true, has_pin: true }))).toBe('pin');
  });

  it('switches at once when nothing is needed', () => {
    expect(modal.tileAction(profile({ requires_pin: false }))).toBe('switch');
  });

  it('opens the PIN pad after a refusal only when the PIN was the reason', () => {
    expect(modal.refusedForPin({ detail: 'Invalid PIN', code: 'invalid_pin' })).toBe(true);
    expect(modal.refusedForPin({ detail: 'Profile access has expired' })).toBe(false);
  });
});
