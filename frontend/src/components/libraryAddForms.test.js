import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./LibraryView.svelte', import.meta.url)), 'utf8');

function fn(name) {
  return source.match(new RegExp(`\\n  async function ${name}\\([\\s\\S]*?\\n  }\\n`))[0];
}

// The value a form field starts with when the page opens.
function startValue(name) {
  return JSON.parse(source.match(new RegExp(`let ${name} = \\$state\\((.*?)\\);`))[1].replace(/^''$/, '""'));
}

// Submits one add form with the given fields and returns what the fields hold afterwards.
async function submit(name, fields, apiPost) {
  const names = Object.keys(fields);
  const run = new Function('fields', 'apiPost', `
    let { ${names.join(', ')} } = fields;
    let addingMovie = false, addingTV = false, showAdd = true;
    let slot4k = false, slot1080 = true, slotDirectors = false, newMovieRoot = 0, newTVRoot = 0;
    const onNotice = () => {}, onRefresh = async () => {}, t = (s) => s, failure = (e, s) => s;
    const openDetail = () => {}, syncMovie = async () => {}, syncSeries = async () => {};
    ${fn(name)}
    return ${name}({ preventDefault() {} }).then(() => ({ ${names.join(', ')} }));
  `);
  return run(fields, apiPost);
}

const forms = {
  addMovie: { newMovieTitle: 'Alien', newMovieYear: 1979 },
  addTV: { newTVTitle: 'Dark', newTVYear: 2017, newTVSeasons: 3, newTVEps: 8 },
};

describe('hand-typed add forms in the library', () => {
  for (const [name, fields] of Object.entries(forms)) {
    it(`${name} starts clean again after a title was added`, async () => {
      const after = await submit(name, fields, async () => ({ id: 1 }));
      const start = Object.fromEntries(Object.keys(fields).map((k) => [k, startValue(k)]));
      expect(after).toEqual(start);
    });

    it(`${name} keeps what was typed when adding failed`, async () => {
      const after = await submit(name, fields, async () => { throw new Error('offline'); });
      expect(after).toEqual(fields);
    });
  }
});
