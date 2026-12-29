/** Prowlarr's own address for an indexer feed address such as http://host:9696/1/api. */
export function prowlarrRoot(raw) {
  const s = (raw || '').trim().replace(/\/+$/, '');
  if (!s) return '';
  return s
    .replace(/\/api\/v1\/indexer\/\d+\/(newznab|torznab)(\/api)?$/i, '')
    .replace(/\/\d+(\/api)?$/i, '');
}

/** Whether the add-indexer form should offer to import every indexer from Prowlarr. */
export function offersProwlarrImport({ preset = '', url = '', test = null } = {}) {
  if (preset === 'prowlarr' || test?.prowlarr) return true;
  return /:9696(\/|$)/.test((url || '').trim());
}
