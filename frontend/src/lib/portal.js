// Shared Svelte action: moves a node to <body> so fixed-position modals and
// drawers are never clipped or re-anchored by an ancestor that creates a
// containing block (backdrop-filter, transform, filter, contain on .v-card).
// While at least one portalled overlay is open the page behind it does not
// scroll, keyboard focus moves into the dialog, and focus returns to the
// control that opened it when the overlay closes.
// Usage: <div class="my-backdrop" use:portal>...</div>
let openOverlays = 0;
let savedOverflow = '';
let savedPaddingRight = '';

function lockPageScroll() {
  openOverlays += 1;
  if (openOverlays > 1) return;
  const root = document.documentElement;
  savedOverflow = root.style.overflow;
  savedPaddingRight = root.style.paddingRight;
  const scrollbarWidth = window.innerWidth - root.clientWidth;
  root.style.overflow = 'hidden';
  if (scrollbarWidth > 0) root.style.paddingRight = `${scrollbarWidth}px`;
}

function unlockPageScroll() {
  openOverlays = Math.max(0, openOverlays - 1);
  if (openOverlays > 0) return;
  const root = document.documentElement;
  root.style.overflow = savedOverflow;
  root.style.paddingRight = savedPaddingRight;
}

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'area[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  'iframe',
  '[tabindex]:not([tabindex="-1"])',
].join(', ');

export function portal(node) {
  if (typeof document === 'undefined' || !document.body) {
    return { destroy() { node.remove(); } };
  }
  const opener = document.activeElement;
  document.body.appendChild(node);
  lockPageScroll();
  queueMicrotask(() => {
    const dialog = node.matches('[role="dialog"], [role="alertdialog"]')
      ? node
      : node.querySelector('[role="dialog"], [role="alertdialog"]');
    if (!dialog || dialog.contains(document.activeElement)) return;
    if (!dialog.hasAttribute('tabindex')) dialog.setAttribute('tabindex', '-1');
    dialog.focus({ preventScroll: true });
  });
  const onKeyDown = (e) => {
    if (e.key !== 'Tab') return;
    const dialog = node.matches('[role="dialog"], [role="alertdialog"]')
      ? node
      : node.querySelector('[role="dialog"], [role="alertdialog"]');
    if (!dialog) return;
    // Only trap when this portal is the topmost open overlay in document.body.
    const dialogs = document.body.querySelectorAll('[role="dialog"], [role="alertdialog"]');
    if (dialogs.length > 0 && dialogs[dialogs.length - 1] !== dialog) return;
    const focusable = Array.from(dialog.querySelectorAll(FOCUSABLE_SELECTOR)).filter(
      (el) => el instanceof HTMLElement && el.offsetParent !== null
    );
    if (focusable.length === 0) {
      e.preventDefault();
      dialog.focus({ preventScroll: true });
      return;
    }
    const first = focusable[0];
    const last = focusable[focusable.length - 1];
    const active = document.activeElement;
    if (e.shiftKey) {
      if (active === first || !dialog.contains(active)) {
        e.preventDefault();
        last.focus({ preventScroll: true });
      }
    } else if (active === last || !dialog.contains(active)) {
      e.preventDefault();
      first.focus({ preventScroll: true });
    }
  };
  document.addEventListener('keydown', onKeyDown, true);
  return {
    destroy() {
      document.removeEventListener('keydown', onKeyDown, true);
      node.remove();
      unlockPageScroll();
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus({ preventScroll: true });
    },
  };
}
