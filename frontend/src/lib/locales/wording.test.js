import { describe, it, expect } from 'vitest';
import cs from './cs.js';
import de from './de.js';
import es from './es.js';
import fr from './fr.js';
import hu from './hu.js';
import itLoc from './it.js';
import ja from './ja.js';
import ko from './ko.js';
import nl from './nl.js';
import pl from './pl.js';
import pt from './pt.js';
import ru from './ru.js';
import sv from './sv.js';
import tr from './tr.js';
import uk from './uk.js';
import zhCN from './zh-CN.js';
import zhTW from './zh-TW.js';

const locales = {
  cs,
  de,
  es,
  fr,
  hu,
  it: itLoc,
  ja,
  ko,
  nl,
  pl,
  pt,
  ru,
  sv,
  tr,
  uk,
  'zh-CN': zhCN,
  'zh-TW': zhTW,
};
const placeholders = (s) => (s.match(/\{[a-zA-Z0-9_]+\}/g) || []).sort().join(' ');

describe('locale wording', () => {
  it('keeps the same placeholders as the English text', () => {
    for (const [code, map] of Object.entries(locales)) {
      for (const [k, v] of Object.entries(map)) {
        expect(placeholders(v), `${code}[${k}]`).toBe(placeholders(k));
      }
    }
  });

  it('keeps leading and trailing spaces of the English text', () => {
    for (const [code, map] of Object.entries(locales)) {
      for (const [k, v] of Object.entries(map)) {
        expect(/^\s/.test(v), `${code}[${k}] leading space`).toBe(/^\s/.test(k));
        expect(/\s$/.test(v), `${code}[${k}] trailing space`).toBe(/\s$/.test(k));
      }
    }
  });

  it('German addresses the reader as "du" throughout', () => {
    const formal = Object.entries(de)
      .filter(([, v]) => /\p{L}+[elr]n Sie\b|\bIhnen\b|\bIhre[mns]\b/u.test(v))
      .map(([k]) => k);
    expect(formal).toEqual([]);
  });

  it('Portuguese keeps to Brazilian wording', () => {
    const european = Object.entries(pt)
      .filter(([, v]) => /\b(ficheiros?|utilizador(es)?|palavras?-passe|ecrãs?|telemóve(l|is)|fornecedor(es)?|definições|desportos?)\b/i.test(v))
      .map(([k]) => k);
    expect(european).toEqual([]);
  });

  it('uses one word per term inside a language', () => {
    const retired = {
      de: /Mediathek/i,
      fr: /médiathèque/i,
      ja: /フォルダ(?!ー)|ブラウザ(?!ー)/,
    };
    for (const [code, pattern] of Object.entries(retired)) {
      const hits = Object.entries(locales[code])
        .filter(([, v]) => pattern.test(v))
        .map(([k]) => k);
      expect(hits, `locale ${code}`).toEqual([]);
    }
  });

  it('German action labels keep the verb in lower case', () => {
    const titleCased = Object.entries(de)
      .filter(([, v]) => /\p{L} (Speichern|Hinzufügen|Erstellen|Konfigurieren|Aktivieren|Testen|Senden)$/u.test(v))
      .filter(([, v]) => !/\b(beim|zum|vom|dem|das|des|nach|vor|und|oder|jetzt|erneut|kein|wird) \S+$/i.test(v))
      .map(([k]) => k);
    expect(titleCased).toEqual([]);
  });

  it('French and Italian use the typographic apostrophe', () => {
    for (const code of ['fr', 'it']) {
      const straight = Object.entries(locales[code])
        .filter(([k, v]) => !k.startsWith('First, a sincere thank you') && /\p{L}'\p{L}/u.test(v))
        .map(([k]) => k);
      expect(straight, `locale ${code}`).toEqual([]);
    }
  });
});
