import { mount } from 'svelte';
import { getBasePath, installBasePathShims } from './lib/base.js';
import { installCompositeKeys } from './lib/a11y.js';
import { installPageTitle } from './lib/pageTitle.svelte.js';
import { connection, installConnectionWatch, setCannotReachText } from './lib/connection.svelte.js';
import { t } from './lib/i18n.svelte.js';
import { hasUnsaved } from './lib/unsavedGuard.js';
import { session } from './lib/stores/workspace.svelte.js';
import { takeSetupToken } from './lib/setupProgress.js';
import './styles/tokens.css';
import App from './App.svelte';
import ConnectionStatus from './components/ConnectionStatus.svelte';

installBasePathShims();
installCompositeKeys();
installPageTitle();
installConnectionWatch();
setCannotReachText(() => t('Cannot reach the Vibarr server.'));

const entry = (/assets\/index-[^/?#]+\.js/.exec(import.meta.url) || [''])[0];
connection.configure({ isSignedIn: () => session.authenticated, currentEntry: () => entry });

// A part of the app that no longer exists on the server means the server was upgraded under this tab:
// reload into the new version, once, unless the page holds unsaved edits.
const RELOAD_KEY = 'vibarr_upgrade_reload_at';
window.addEventListener('vite:preloadError', () => {
  connection.checkForUpdate().then((newer) => {
    if (!newer || hasUnsaved()) return;
    try {
      const last = Number(sessionStorage.getItem(RELOAD_KEY)) || 0;
      if (Date.now() - last < 60_000) return;
      sessionStorage.setItem(RELOAD_KEY, String(Date.now()));
    } catch {
      return;
    }
    window.location.reload();
  });
});

// Read before the app starts, because the router rewrites an address it does not know.
session.linkedSetupToken = takeSetupToken();
// The link pasted into a tab that already shows Vibarr only changes the part after #.
window.addEventListener('hashchange', (e) => {
  if (!window.location.hash.startsWith('#setup=')) return;
  e.stopImmediatePropagation();
  window.location.reload();
});

const app = mount(App, { target: document.getElementById('app') });
mount(ConnectionStatus, { target: document.body });

if (typeof navigator !== 'undefined' && 'serviceWorker' in navigator) {
  const scope = `${getBasePath() || ''}/`;
  navigator.serviceWorker.register(`${scope}sw.js`, { scope }).catch(() => {});
}

export default app;
