import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, it, expect } from 'vitest';
import { render } from 'svelte/server';
import HomeView from './HomeView.svelte';
import { resolveHash } from '../lib/stores/router.svelte.js';

const summary = {
  library: { movies: 3, series: 2, movie_slots_available: 3, episodes_available: 8 },
  upcoming: { total: 1, start: '2026-01-05', items: [{ kind: 'episode', episode_id: 7, title_id: 4, title: 'Show', air_date: '2026-01-05' }] },
  requests: {},
};

const MOVIES_CARD = /<h3[^>]*>Movies<\/h3>/;
const TV_CARD = /<h3[^>]*>TV &amp; Anime<\/h3>/;

const home = (isOwner) => render(HomeView, { props: { summary, isOwner, workspaceProfile: { module_web_player: true } } }).body;

describe('Home for a member', () => {
  it('offers no card or calendar button that leads to an owner page', () => {
    const body = home(false);
    expect(body).toContain('upcoming-block');
    expect(body).not.toContain('Open Calendar');
    expect(body).not.toMatch(/<button[^>]*class="[^"]*\bup-day\b/);
    expect(body).not.toMatch(MOVIES_CARD);
    expect(body).not.toMatch(TV_CARD);
  });

  it('keeps the library cards and the calendar buttons for the owner', () => {
    const body = home(true);
    expect(body).toContain('Open Calendar');
    expect(body).toMatch(/<button[^>]*class="[^"]*\bup-day\b/);
    expect(body).toMatch(MOVIES_CARD);
    expect(body).toMatch(TV_CARD);
  });
});

describe('setup walkthrough', () => {
  it('opens Notifications from every Webhooks & Alerts step', () => {
    const source = fs.readFileSync(fileURLToPath(new URL('./HomeView.svelte', import.meta.url)), 'utf8');
    const routes = [...source.matchAll(/id: 'alerts'.*?route: '([^']+)'/g)].map((m) => m[1]);
    expect(routes).toHaveLength(3);
    for (const route of routes) {
      const page = resolveHash('#' + route, { role: 'owner', hiddenRoutes: new Set(), profileLoaded: true, torrentsEnabled: true });
      expect(page.route).toBe('requests-notifications');
    }
  });
});
