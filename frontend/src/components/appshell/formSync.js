// @ts-check

/**
 * Bring a settings form in line with the server without losing edits: a field still at the value it was
 * loaded with takes the server's value, an edited field keeps the user's.
 *
 * @param {Record<string, any>} form
 * @param {Record<string, any> | null | undefined} loaded
 * @param {Record<string, any> | null | undefined} live
 */
export function mergeUntouched(form, loaded, live) {
  const out = { ...form };
  if (!loaded || !live) return out;
  for (const k of Object.keys(live)) {
    if (k in out && out[k] === loaded[k]) out[k] = live[k];
  }
  return out;
}
