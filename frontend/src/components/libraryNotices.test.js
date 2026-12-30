import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import de from '../lib/locales/de.js';

const source = readFileSync(fileURLToPath(new URL('./LibraryView.svelte', import.meta.url)), 'utf8');

function fn(name) {
  return source.match(new RegExp(`\\n  (?:async )?function ${name}\\([\\s\\S]*?\\n  }\\n`))[0];
}

class ApiError extends Error {
  constructor(status) { super(); this.status = status; }
}

const t = (text) => de[text] ?? text;
const tf = (text, values) => t(text).replace(/\{(\w+)\}/g, (all, k) => (k in values ? String(values[k]) : all));

// Runs one action of the page in German against a canned server answer and returns the notice shown.
async function notice(name, args, answer) {
  const notices = [];
  const call = async () => {
    if (answer instanceof Error) throw answer;
    return answer;
  };
  await new Function('t', 'tf', 'call', 'ApiError', 'onNotice', 'args', `
    let busyPin = {}, busyMon = {}, busySync = {}, busyDelete = {}, manualTMDBOpen = {}, loadedEpisodes = {};
    let addingMovie = false, addingTV = false, addingSlot = false, showAdd = true, detailTarget = null, addSlotMovieId = 0;
    let newMovieTitle = 'Up', newMovieYear = 0, newMovieRoot = '', slot4k = false, slot1080 = true, slotDirectors = false;
    let newTVTitle = 'Up', newTVYear = 0, newTVSeasons = 1, newTVEps = 10, newTVRoot = '';
    let addSlotLabel = 'Home', addSlotProfile = 'any';
    const isOwner = true, onRefresh = async () => {}, confirmAction = async () => true;
    const apiPost = call, apiPut = call, apiPatch = call, apiDelete = call;
    const apiErrorMessage = (err, fallback) => fallback;
    ${['failure', 'syncFailure', name].map(fn).join('\n')}
    return ${name}(...args);
  `)(t, tf, call, ApiError, (text) => notices.push(text), args);
  expect(notices).toHaveLength(1);
  return notices[0];
}

const submit = { preventDefault() {} };
const up = { id: 1, title: 'Up', pinned: false, monitored: true };
const refused = new ApiError(500);
const offline = new Error('offline');

describe('library notices follow the chosen language', () => {
  it('says in German what a click did, with the title as typed', async () => {
    expect(await notice('togglePin', [up], {})).toBe('„Up“ angeheftet – vor der intelligenten Bereinigung geschützt.');
    expect(await notice('togglePin', [{ ...up, pinned: true }], {})).toBe('„Up“ nicht mehr angeheftet.');
    expect(await notice('toggleMonitored', [up], {})).toBe('„Up“ pausiert (nicht überwacht).');
    expect(await notice('toggleMonitored', [{ ...up, monitored: false }], {})).toBe('„Up“ wird jetzt überwacht.');
    expect(await notice('addSlotToMovie', [submit, 1], { label: 'Home' })).toBe('Qualitätsplatz „Home“ hinzugefügt.');
    expect(await notice('deleteSlot', [1, { id: 5, label: 'Home' }], {})).toBe('Platz „Home“ entfernt.');
    expect(await notice('syncMovie', [up], { tmdb_id: 14160, poster_updated: true }))
      .toBe('„Up“ abgeglichen (TMDB #14160). Poster aktualisiert.');
    expect(await notice('syncSeries', [up], { episodes_added: 3, partial: true }))
      .toBe('„Up“ abgeglichen: +3 hinzugefügt, 0 Namen, 0 Sendetermine, 0 entfernt. Einige Staffeln konnten nicht gelesen werden.');
  });

  it('says in German what went wrong', async () => {
    expect(await notice('addMovie', [submit], refused)).toBe('Film konnte nicht hinzugefügt werden (HTTP 500).');
    expect(await notice('addTV', [submit], offline)).toBe('Serie konnte nicht hinzugefügt werden.');
    expect(await notice('removeTitle', ['movie', up, false], refused)).toBe('Film konnte nicht entfernt werden (HTTP 500).');
    expect(await notice('removeTitle', ['tv', up, false], offline)).toBe('Netzwerkfehler beim Entfernen der Serie.');
    expect(await notice('syncMovie', [up], refused)).toBe('TMDB-Abgleich fehlgeschlagen (HTTP 500).');
    expect(await notice('togglePin', [up], offline)).toBe('Anheften konnte nicht geändert werden.');
  });
});
