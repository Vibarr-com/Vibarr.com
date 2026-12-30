// @ts-check
// Keeps the browser tab title in step with the open page so screen readers announce
// where a navigation went and tabs and history entries can be told apart.
import { router, ROUTE_TITLES } from './stores/router.svelte.js';
import { session } from './stores/workspace.svelte.js';
import { t } from './i18n.svelte.js';

/**
 * @param {{ route: string, signedIn: boolean, translate?: (s: string) => string }} opts
 */
export function pageTitleFor({ route, signedIn, translate = (s) => s }) {
  if (!signedIn) return 'Vibarr';
  const title = ROUTE_TITLES[route];
  return title ? `${translate(title)} · Vibarr` : 'Vibarr';
}

export function installPageTitle() {
  if (typeof document === 'undefined') return () => {};
  return $effect.root(() => {
    $effect(() => {
      document.title = pageTitleFor({
        route: router.route,
        signedIn: !session.loading && !session.setupRequired && Boolean(session.user),
        translate: t,
      });
    });
  });
}
