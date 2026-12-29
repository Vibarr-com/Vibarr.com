import { describe, expect, it } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { SERVER_TEMPLATES, translateServerText } from './serverText.js';
import de from './locales/de.js';
import es from './locales/es.js';
import fr from './locales/fr.js';
import itLoc from './locales/it.js';
import ja from './locales/ja.js';
import nl from './locales/nl.js';
import pt from './locales/pt.js';

const LOCALES = { de, es, fr, it: itLoc, ja, nl, pt };

function translator(dict) {
  const tr = (k) => dict[k] ?? translateServerText(k, tr, fmt) ?? null;
  return tr;
}
const fmt = (n, d) => n.toFixed(d).replace('.', ',');

describe('server message templates', () => {
  it('has a translation with the same placeholders in every language', () => {
    for (const tpl of SERVER_TEMPLATES) {
      const names = (tpl.match(/\{\w+\}/g) || []).sort();
      for (const [code, dict] of Object.entries(LOCALES)) {
        expect(dict[tpl], `${code} misses "${tpl}"`).toBeTypeOf('string');
        expect((dict[tpl].match(/\{\w+\}/g) || []).sort(), `${code} "${tpl}"`).toEqual(names);
      }
    }
  });

  it('translates a pause message and the reason inside it', () => {
    const reason = 'Paused: {reason} Your progress is saved and Vibarr will try again automatically.'
      .replace('{reason}', 'The connection to the Usenet server dropped. This is usually a short network or provider hiccup.');
    expect(translateServerText(reason, translator(es), fmt)).toBe(
      'En pausa: Se cortó la conexión con el servidor de Usenet. Suele ser un fallo breve de la red o del proveedor. Tu progreso está guardado y Vibarr lo volverá a intentar automáticamente.',
    );
    const wrapped = 'Paused: no working Usenet provider is set up (The Usenet server turned the connection away.). Add or switch one on under Settings → Downloaders, then press Resume.';
    const out = translateServerText(wrapped, translator(de), fmt);
    expect(out).toContain(de['The Usenet server turned the connection away.']);
    expect(out.startsWith('Pausiert')).toBe(true);
  });

  it('formats numbers with the language rules and keeps their decimals', () => {
    const out = translateServerText('Paused by Low-Disk Safety Brake before unpack (3.5 GB free < 10 GB floor). Free up space on the Staging drive or lower the Low-Disk Safety Brake in Settings > General; the download resumes on its own once there is room.', translator(de), fmt);
    expect(out).toContain('3,5 GB');
    expect(out).toContain('10 GB');
    expect(translateServerText('Downloading 42.7% via Vibarr Usenet', translator(fr), fmt)).toBe('Téléchargement 42,7 % via Vibarr Usenet');
  });

  it('translates nested decision reasons', () => {
    const out = translateServerText('Rejected: camera recording made in a cinema (CAM)', translator(nl), fmt);
    expect(out).toBe('Afgewezen: in de bioscoop gefilmde opname (CAM)');
    const svc = translateServerText('Tier-1 streaming source (Netflix)', translator(ja), fmt);
    expect(svc).toBe('第 1 階層の配信サービス由来（Netflix）');
  });

  it('leaves unknown text and English alone', () => {
    expect(translateServerText('Something the catalog does not know', translator(de), fmt)).toBeNull();
    expect(translateServerText('Downloading 5%', () => null, fmt)).toBeNull();
    expect(translateServerText('', translator(de), fmt)).toBeNull();
  });

  it('leaves titles that only look like a server message alone', () => {
    for (const title of ['Lost episodes', 'Two of Us ready', 'Includes Bonus Footage']) {
      expect(translateServerText(title, translator(de), fmt), title).toBeNull();
    }
    expect(translateServerText('24 episodes', translator(de), fmt)).toBe('24 Folgen');
    expect(translateServerText('3 of 10 ready', translator(de), fmt)).toContain('10');
    expect(translateServerText('Includes DV + HDR10', translator(de), fmt)).toBe('Enthält DV + HDR10');
  });

  it('regroups counts and sizes only, never a number inside a name or reason', () => {
    const grouped = (n, d) => n.toLocaleString('de-DE', { minimumFractionDigits: d });
    expect(translateServerText('Rejected: 2024', translator(de), grouped)).toContain('2024');
    expect(translateServerText('2024 episodes', translator(de), grouped)).toContain('2.024');
  });

  it('still matches the wording the server sends', () => {
    const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../internal');
    let go = '';
    const walk = (dir) => {
      for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
        const p = path.join(dir, e.name);
        if (e.isDirectory()) walk(p);
        else if (e.name.endsWith('.go') && !e.name.endsWith('_test.go')) go += fs.readFileSync(p, 'utf8');
      }
    };
    walk(root);
    for (const tpl of SERVER_TEMPLATES) {
      for (const part of tpl.split(/\{\w+\}/)) {
        const lit = part.replace(/^[\s)]+/, '').replace(/[\s(]+$/, '');
        if (lit.length < 12) continue;
        expect(go.includes(lit), `server no longer sends "${lit}" (from "${tpl}")`).toBe(true);
      }
    }
  });
});
