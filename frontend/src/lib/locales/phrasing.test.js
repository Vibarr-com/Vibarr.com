import { describe, it, expect } from 'vitest';
import de from './de.js';
import es from './es.js';
import fr from './fr.js';
import itLoc from './it.js';
import nl from './nl.js';
import pt from './pt.js';

const locales = { de, es, fr, it: itLoc, nl, pt };

describe('locale phrasing in context', () => {
  it('says which assistants may use the MCP endpoint', () => {
    const key =
      'Let compatible MCP assistants inspect your library, run dry-run cleanup previews, simulate releases, and manage schedules safely.';
    const assistants = {
      de: /kompatible MCP-Assistenten/,
      es: /asistentes compatibles con MCP/,
      fr: /assistants compatibles MCP/,
      it: /assistenti compatibili con MCP/,
      nl: /compatibele MCP-assistenten/,
      pt: /assistentes compatíveis com MCP/,
    };
    for (const [code, pattern] of Object.entries(assistants)) {
      expect(locales[code][key], `locale ${code}`).toMatch(pattern);
    }
    for (const code of ['es', 'it']) {
      expect(locales[code]['Remote MCP Client Config'], `locale ${code}`).not.toMatch(/ (para|per) remoto$/);
    }
  });

  it('counts a one-day streak in the singular and longer streaks in the plural', () => {
    for (const [code, map] of Object.entries(locales)) {
      const one = map['Day Streak'].toLowerCase();
      const many = map['Day Active Streak'].toLowerCase();
      expect(one.startsWith(`${map['day'].toLowerCase()} `), `${code}: 1 ${map['Day Streak']}`).toBe(true);
      expect(many.startsWith(`${map['days'].toLowerCase()} `), `${code}: 5 ${map['Day Active Streak']}`).toBe(true);
    }
  });

  it('words a position inside a program as a position, not as a time of day', () => {
    const clockWords = {
      de: / (um|unter)$/,
      es: / a las$/,
      it: / alle$/,
      nl: / (om|op)$/,
      pt: / às$/,
    };
    for (const [code, pattern] of Object.entries(clockWords)) {
      for (const key of ['Starts at', 'Live at']) {
        expect(locales[code][key], `${code}[${key}]`).not.toMatch(pattern);
      }
    }
  });

  it('Italian agrees the statistics period label with the plural days', () => {
    expect(`${itLoc['Last']} 30 ${itLoc['days']}`).toBe('Ultimi 30 giorni');
  });

  it('French marks the current profile in the masculine', () => {
    expect(fr['Current']).toBe('Actuel');
  });

  it('translates the on state of the upgrades schedule label', () => {
    for (const [code, map] of Object.entries(locales)) {
      expect(map['Upgrades: ON'], `locale ${code}`).not.toMatch(/\bON$/);
    }
  });
});
