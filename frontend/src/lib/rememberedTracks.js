// Finds the subtitle or audio track a viewer chose earlier for the same show in another file of it.

const NOT_A_LANGUAGE = new Set(['forced', 'sdh', 'cc', 'hi', 'default', 'und']);

function code(value) {
  const s = String(value || '').trim().toLowerCase().replace('_', '-');
  if (!s || NOT_A_LANGUAGE.has(s)) return '';
  try {
    return new Intl.Locale(s).language;
  } catch {
    return s;
  }
}

export function sameLang(a, b) {
  return code(a) !== '' && code(a) === code(b);
}

// The language in a subtitle file name such as "Film.fr.forced.srt", or ''.
export function fileSubLang(path) {
  const parts = String(path || '').split('/').pop().split('.').slice(1, -1).reverse();
  const last = parts.find((p) => !NOT_A_LANGUAGE.has(p.toLowerCase())) || '';
  return /^[a-z]{2,3}([-_][a-z]{2,4})?$/i.test(last) ? last : '';
}

// The subtitle to show: '' when the viewer turned them off, null when there is nothing to go by.
export function pickRememberedSub(prefs, files, embedded) {
  if (!prefs) return null;
  if (prefs.subtitle_key === 'off') return '';
  const all = [
    ...files.map((x) => ({ value: x, lang: fileSubLang(x), forced: /\.forced\./i.test(x) })),
    ...embedded.map((x) => ({ value: `emb:${x.index}`, lang: x.language, forced: Boolean(x.forced) })),
  ];
  const want = prefs.subtitle_lang;
  const same = all.find((x) => x.value === prefs.subtitle_key && (!code(want) || !code(x.lang) || sameLang(x.lang, want)));
  if (same) return same.value;
  const inLang = all.filter((x) => sameLang(x.lang, want));
  return (inLang.find((x) => !x.forced) || inLang[0])?.value ?? null;
}

export function pickRememberedAudio(prefs, tracks) {
  const lang = String(prefs?.audio_lang || '');
  const pool = lang ? tracks.filter((a) => sameLang(a.language, lang)) : tracks;
  return pool.find((a) => a.index === Number(prefs?.audio_track)) || (lang ? pool[0] : null) || null;
}
