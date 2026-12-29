// @ts-check
// Keyboard support shared by every tab strip and radio group: arrow keys, Home and End
// move between items. Tabs only move focus (Enter or Space opens one); radios also select.

const GROUP_FOR = /** @type {Record<string, string>} */ ({ tab: '[role="tablist"]', radio: '[role="radiogroup"]' });
const PREV = new Set(['ArrowLeft', 'ArrowUp']);
const NEXT = new Set(['ArrowRight', 'ArrowDown']);

/**
 * Index of the item a key moves to, wrapping at both ends; -1 for keys that do not move.
 *
 * @param {number} index
 * @param {number} count
 * @param {string} key
 */
export function stepIndex(index, count, key) {
  if (count <= 0) return -1;
  if (key === 'Home') return 0;
  if (key === 'End') return count - 1;
  if (PREV.has(key)) return (index - 1 + count) % count;
  if (NEXT.has(key)) return (index + 1) % count;
  return -1;
}

/** @param {any} el */
function usable(el) {
  if (!el || el.disabled || el.getAttribute?.('aria-disabled') === 'true') return false;
  return el.getClientRects ? el.getClientRects().length > 0 : true;
}

/**
 * Handles one keydown; returns true when it moved focus.
 *
 * @param {KeyboardEvent} e
 */
export function handleCompositeKey(e) {
  if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return false;
  if (!PREV.has(e.key) && !NEXT.has(e.key) && e.key !== 'Home' && e.key !== 'End') return false;
  const target = /** @type {any} */ (e.target);
  const item = target?.closest?.('[role="tab"], [role="radio"]');
  if (!item) return false;
  const kind = item.getAttribute('role');
  const group = item.closest(GROUP_FOR[kind]);
  if (!group) return false;
  const items = Array.from(group.querySelectorAll(`[role="${kind}"]`)).filter(
    (el) => el === item || (usable(el) && /** @type {any} */ (el).closest(GROUP_FOR[kind]) === group)
  );
  const next = items[stepIndex(items.indexOf(item), items.length, e.key)];
  if (!next || next === item) return false;
  e.preventDefault();
  /** @type {any} */ (next).focus();
  if (kind === 'radio') /** @type {any} */ (next).click();
  return true;
}

/** @param {Document} doc */
export function installCompositeKeys(doc = document) {
  doc.addEventListener('keydown', handleCompositeKey);
  return () => doc.removeEventListener('keydown', handleCompositeKey);
}

/** 'smooth' unless the user asked the system for less motion. */
export function scrollMotion() {
  if (typeof window === 'undefined' || !window.matchMedia) return 'smooth';
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth';
}

const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), video[controls], [tabindex]:not([tabindex="-1"])';

/**
 * Which element Tab should land on next to stay inside a dialog, or null to let the browser move.
 *
 * @param {any[]} focusable
 * @param {any} active
 * @param {boolean} backwards
 * @param {boolean} inside
 */
export function wrapTarget(focusable, active, backwards, inside) {
  if (focusable.length === 0) return null;
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  if (!inside) return backwards ? last : first;
  if (backwards && active === first) return last;
  if (!backwards && active === last) return first;
  return null;
}

/**
 * Svelte action: Tab and Shift+Tab stay inside the node (for overlays that are not portalled).
 *
 * @param {HTMLElement} node
 */
export function trapFocus(node) {
  /** @param {KeyboardEvent} e */
  const onKey = (e) => {
    if (e.key !== 'Tab' || e.defaultPrevented) return;
    const focusable = Array.from(node.querySelectorAll(FOCUSABLE)).filter((el) => el.getClientRects().length > 0);
    const next = wrapTarget(focusable, document.activeElement, e.shiftKey, node.contains(document.activeElement));
    if (!next) return;
    e.preventDefault();
    /** @type {HTMLElement} */ (next).focus({ preventScroll: true });
  };
  document.addEventListener('keydown', onKey, true);
  return { destroy: () => document.removeEventListener('keydown', onKey, true) };
}
