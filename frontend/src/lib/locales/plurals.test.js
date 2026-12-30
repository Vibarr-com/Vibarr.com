import { describe, it, expect } from 'vitest';
import cs from './cs.js';
import pl from './pl.js';
import ru from './ru.js';
import uk from './uk.js';

// These languages need a different noun ending for 1, 2-4 and 5+, and a line has only one
// wording. A count therefore stands apart from the noun ("Files: {n}") instead of before it.
const locales = { cs, pl, ru, uk };
const countBeforeWord = /\{(n|count)\}\s+\p{L}{4,}/u;

// Counts that are always large or always follow a preposition that fixes the ending.
const allowed = new Set([
  'Export reached the {n}-row limit; narrow your filters to export older events.',
  'Showing the newest {n} of {total}',
  'None of the {n} download clients could take this release ({reasons}).',
  'season pack, ~{n} episodes assumed',
  'The guide lists the first {count} channels. Search or pick a group to see the others.',
  'That is {n} characters; the tag has 64 (digits and a-f).',
  '+{n} more',
  '{n}h ago',
]);

describe('locale plural wording', () => {
  for (const [code, map] of Object.entries(locales)) {
    it(`${code}: no noun directly after a count that can be any number`, () => {
      const bad = Object.entries(map)
        .filter(([k, v]) => !allowed.has(k) && countBeforeWord.test(v))
        .map(([k, v]) => `${k} => ${v}`);
      expect(bad).toEqual([]);
    });
  }

  it('keeps the count apart from the noun in two sample lines', () => {
    for (const map of Object.values(locales)) {
      expect(map['Load {count} more channels']).toMatch(/: \{count\}$/);
      expect(map['{n} active NZB operation(s) will be stopped and Usenet clients & indexers turned off.']).toContain('({n})');
    }
  });
});
