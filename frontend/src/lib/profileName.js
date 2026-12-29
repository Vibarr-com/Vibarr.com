// @ts-check

/** @type {Record<string, string>} */
const BUILT_IN = {
  any: 'No Profile (Best Available)',
  '2160p-dv-remux': '4K Cinema (DV + Atmos)',
  '1080p-direct': '1080p Direct-Play',
  '4k-web-compact': '4K Compact (WEB-DL)',
};

/**
 * The name to show for a quality profile id: the built-in names, then the name the owner gave a
 * custom profile, then the id itself.
 *
 * @param {string} id
 * @param {any[]} [profiles]
 */
export function profileDisplayName(id, profiles = []) {
  if (!id) return '';
  if (BUILT_IN[id]) return BUILT_IN[id];
  const custom = (profiles || []).find((p) => p?.id === id);
  return custom?.name || id;
}
