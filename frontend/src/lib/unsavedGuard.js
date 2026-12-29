import { t } from './i18n.svelte.js';

/** @type {Set<() => boolean>} */
const checks = new Set();

/**
 * Register a check that reports unsaved edits on the open screen. Returns the function that removes it.
 *
 * @param {() => boolean} isDirty
 */
export function registerUnsaved(isDirty) {
  checks.add(isDirty);
  return () => {
    checks.delete(isDirty);
  };
}

export function hasUnsaved() {
  for (const isDirty of checks) {
    try {
      if (isDirty()) return true;
    } catch {}
  }
  return false;
}

/**
 * True when it is fine to leave the screen: nothing is unsaved, or the user agreed to drop the edits.
 *
 * @param {(msg: string) => boolean} [ask]
 */
export function confirmLeave(ask) {
  if (!hasUnsaved()) return true;
  const fn = ask || ((msg) => (typeof window !== 'undefined' && typeof window.confirm === 'function' ? window.confirm(msg) : true));
  return Boolean(fn(t('You have unsaved changes. Leave this page and discard them?')));
}
