// @ts-check

/**
 * @typedef {'danger' | 'warning' | 'primary'} ConfirmTone
 * @typedef {{
 *   title: string,
 *   message: string,
 *   confirmLabel?: string,
 *   cancelLabel?: string,
 *   tone?: ConfirmTone,
 * }} ConfirmOptions
 */

/** @type {Array<{ options: ConfirmOptions, resolve: (ok: boolean) => void }>} */
const queue = [];

/** @type {((ok: boolean) => void) | null} */
let activeResolve = null;

export const confirmState = $state({
  open: false,
  title: '',
  message: '',
  confirmLabel: '',
  cancelLabel: '',
  tone: /** @type {ConfirmTone} */ ('danger'),
});

/** @param {ConfirmOptions} opts */
function showOptions(opts) {
  confirmState.title = opts.title || '';
  confirmState.message = opts.message || '';
  confirmState.confirmLabel = opts.confirmLabel || '';
  confirmState.cancelLabel = opts.cancelLabel || '';
  confirmState.tone = opts.tone === 'warning' || opts.tone === 'primary' ? opts.tone : 'danger';
  confirmState.open = true;
}

/**
 * Show an in-app confirmation dialog and resolve to true if confirmed or false if cancelled.
 * @param {ConfirmOptions} options
 * @returns {Promise<boolean>}
 */
export function confirmAction({ title, message, confirmLabel = '', cancelLabel = '', tone = 'danger' }) {
  const opts = { title, message, confirmLabel, cancelLabel, tone };
  return new Promise((resolve) => {
    if (activeResolve) {
      queue.push({ options: opts, resolve });
      return;
    }
    activeResolve = resolve;
    showOptions(opts);
  });
}

/**
 * Resolve the currently displayed confirmation dialog.
 * @param {boolean} accepted
 */
export function resolveConfirm(accepted) {
  const finish = activeResolve;
  activeResolve = null;
  if (queue.length > 0) {
    const next = queue.shift();
    if (next) {
      activeResolve = next.resolve;
      showOptions(next.options);
    }
  } else {
    confirmState.open = false;
  }
  finish?.(Boolean(accepted));
}
