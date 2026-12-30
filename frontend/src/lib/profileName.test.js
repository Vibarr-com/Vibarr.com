import { describe, it, expect } from 'vitest';
import { profileDisplayName } from './profileName.js';

describe('profile display name', () => {
  const profiles = [
    { id: 'any', name: 'No Profile (Best Available)' },
    { id: 'upgrade-test-720p', name: 'Upgrade Test 720p' },
  ];

  it('shows a custom profile by the name the owner gave it', () => {
    expect(profileDisplayName('upgrade-test-720p', profiles)).toBe('Upgrade Test 720p');
  });

  it('keeps the built-in names without a profile list', () => {
    expect(profileDisplayName('1080p-direct', [])).toBe('1080p Direct-Play');
    expect(profileDisplayName('any')).toBe('No Profile (Best Available)');
  });

  it('falls back to the id for a profile it does not know', () => {
    expect(profileDisplayName('gone-profile', profiles)).toBe('gone-profile');
    expect(profileDisplayName('', profiles)).toBe('');
  });
});
