import { describe, it, expect } from 'vitest';
import { mergeEpisodeEdits } from './CalendarView.svelte';

const episode = (id, name, airDate) => ({ kind: 'episode', episode_id: id, episode_name: name, air_date: airDate });

describe('episode edit fields when the calendar loads another range', () => {
  it('fills the fields from the loaded episodes', () => {
    const edits = mergeEpisodeEdits({}, [episode(5, 'Pilot', '2026-01-02'), { kind: 'event', id: 9 }]);
    expect(edits).toEqual({
      5: { name: 'Pilot', air_date: '2026-01-02', origName: 'Pilot', origAirDate: '2026-01-02', saving: false },
    });
  });

  it('keeps a typed name while its episode is out of the loaded range and when it comes back', () => {
    const typed = { 5: { name: 'New name', air_date: '2026-01-02', origName: 'Pilot', origAirDate: '2026-01-02', saving: false } };
    const away = mergeEpisodeEdits(typed, [episode(7, 'Other', '2026-02-10')]);
    expect(away[5]?.name).toBe('New name');
    expect(away[7].name).toBe('Other');
    const back = mergeEpisodeEdits(away, [episode(5, 'Pilot', '2026-01-02')]);
    expect(back[5].name).toBe('New name');
    expect(back[5].origName).toBe('Pilot');
  });

  it('keeps a typed air date and a save in progress the same way', () => {
    const typed = {
      5: { name: 'Pilot', air_date: '2026-01-09', origName: 'Pilot', origAirDate: '2026-01-02', saving: false },
      6: { name: 'Two', air_date: '2026-01-03', origName: 'Two', origAirDate: '2026-01-03', saving: true },
    };
    const away = mergeEpisodeEdits(typed, []);
    expect(away[5].air_date).toBe('2026-01-09');
    expect(away[6].saving).toBe(true);
  });

  it('drops untouched episodes that are no longer loaded', () => {
    const clean = { 5: { name: 'Pilot', air_date: '2026-01-02', origName: 'Pilot', origAirDate: '2026-01-02', saving: false } };
    expect(mergeEpisodeEdits(clean, [])).toEqual({});
  });
});
