import { itemKey } from './activity/format.js';

// Bulk actions only ever touch ticked rows that are on screen.
export function visibleSelection(shownItems, selectedKeys) {
  return (shownItems || []).filter((it) => selectedKeys?.[itemKey(it)]);
}

// Drops ticks for rows that are no longer on screen. Returns the same object when nothing changed.
export function pruneSelection(selectedKeys, shownItems) {
  const shown = new Set((shownItems || []).map(itemKey));
  const keys = Object.keys(selectedKeys || {});
  if (keys.every((k) => shown.has(k))) return selectedKeys;
  const kept = {};
  for (const k of keys) if (shown.has(k)) kept[k] = true;
  return kept;
}

// The order a bulk queue move is sent in, one request per row, so the chosen rows keep their
// order. Rows already against the edge they are moving towards are left out.
export function bulkMoveTargets(action, items, queueCounts = {}) {
  if (action !== 'top' && action !== 'bottom' && action !== 'up' && action !== 'down') return items;
  const pos = (it) => it.queue_position ?? 0;
  const ordered = [...items].sort((a, b) => pos(a) - pos(b));
  if (action === 'top' || action === 'down') ordered.reverse();
  if (action === 'top' || action === 'bottom') return ordered;
  const step = action === 'up' ? 1 : -1;
  const edge = {};
  return ordered.filter((it) => {
    const c = it.client_id;
    if (!(c in edge)) edge[c] = action === 'up' ? 0 : (queueCounts[c] || 0) - 1;
    if (pos(it) !== edge[c]) return true;
    edge[c] += step;
    return false;
  });
}
