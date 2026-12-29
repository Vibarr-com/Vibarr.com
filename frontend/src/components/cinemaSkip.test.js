import { describe, it, expect } from 'vitest';
import { render } from 'svelte/server';
import CinemaPlayer from './CinemaPlayer.svelte';

describe('Skip button inside the player', () => {
  it('shows with its label while there is something to skip', () => {
    expect(render(CinemaPlayer, { props: { skipLabel: 'Skip Intro', onSkip: () => {} } }).body).toContain('Skip Intro');
  });

  it('is absent the rest of the time', () => {
    expect(render(CinemaPlayer, { props: { skipLabel: '', onSkip: () => {} } }).body).not.toContain('cp-skip"');
  });
});
