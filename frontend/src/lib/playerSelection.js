// Pure selection and deletion helpers for multi-root web player items.

/**
 * Selects the initial media file to play for a requested relative path and optional library root.
 * When initialRootId is specified, never falls back to a copy in a different library root: if the
 * requested copy is absent from the bounded library listing, returns a direct descriptor carrying
 * the requested root_id so playback and progress stay pinned to that root.
 *
 * @param {Array<Record<string, any>>} files
 * @param {string} initialPath
 * @param {string} [initialRootId]
 */
function extFromName(name) {
  const dot = name.lastIndexOf('.');
  if (dot <= 0 || dot >= name.length - 1) return 'mp4';
  return name.slice(dot + 1).toLowerCase();
}

export function selectInitialPlayerFile(files, initialPath, initialRootId = '') {
  const rel = String(initialPath || '').trim();
  if (!rel) return null;
  const list = Array.isArray(files) ? files : [];
  const wantRoot = String(initialRootId || '').trim();
  if (wantRoot) {
    const exact = list.find((f) => f && f.rel_path === rel && (f.root_id || '') === wantRoot);
    if (exact) return exact;
    const name = rel.split('/').pop() || rel;
    const ext = extFromName(name);
    return { name, rel_path: rel, root_id: wantRoot, size_bytes: 0, ext, subtitles: [] };
  }
  const matches = list.filter((f) => f && f.rel_path === rel);
  if (matches.length > 1) {
    const distinctRoots = new Set(matches.map((f) => String(f.root_id || '').trim()));
    if (distinctRoots.size > 1) {
      // Never guess arbitrarily between duplicate relative paths across different library roots.
      return null;
    }
  }
  if (matches.length > 0) return matches[0];
  const name = rel.split('/').pop() || rel;
  const ext = extFromName(name);
  return { name, rel_path: rel, size_bytes: 0, ext, subtitles: [] };
}

/**
 * Reports whether an imported download row has an unresolved historical library root
 * and therefore must not trigger ambiguous automatic playback.
 *
 * @param {Record<string, any> | null | undefined} d
 */
export function isDownloadRootUnresolved(d) {
  if (!d) return false;
  if (d.root_unresolved) return true;
  return d.state === 'imported' && Boolean(String(d.final_path || '').trim()) && !String(d.root_id || '').trim();
}

/**
 * Builds the root-aware DELETE URL for removing a Continue Watching progress entry.
 *
 * @param {{ rel_path: string, root_id?: string }} item
 */
export function progressDeleteURL(item) {
  const rel = String(item?.rel_path || '');
  const rid = String(item?.root_id || '').trim();
  const rootParam = rid ? `&root_id=${encodeURIComponent(rid)}` : '';
  return `/api/v1/player/progress?path=${encodeURIComponent(rel)}${rootParam}`;
}
