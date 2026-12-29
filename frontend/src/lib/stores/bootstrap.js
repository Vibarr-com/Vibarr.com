// @ts-check
import { clearSetupStep } from '../setupProgress.js';
import { session } from './workspace.svelte.js';
import { router } from './router.svelte.js';
import { serverData } from './serverData.svelte.js';
import { discovery } from './discovery.svelte.js';
import { liveEvents } from './events.svelte.js';
import { miniPlayer } from './miniPlayer.svelte.js';
import { connection } from '../connection.svelte.js';

/** The start screen waits this long for the shell's data; slower answers fill in afterwards. */
export const SHELL_WAIT_MS = 8000;

const DISCOVERY_ROUTES = new Set(['home', 'requests-discover', 'requests-movies', 'requests-tv', 'requests-smarthunt']);

/** The discovery feeds cost TMDB calls, so they are read on the first visit to a page that shows them. */
function loadDiscoveryOnVisit() {
  if (session.authenticated && DISCOVERY_ROUTES.has(router.route)) discovery.ensureLoaded();
}

let sessionEpoch = 0;

/** Drop cached account data, close the live event stream and stop the docked mini-player. */
export function forgetAccount() {
  sessionEpoch++;
  liveEvents.close();
  serverData.reset();
  discovery.reset();
  miniPlayer.close();
}

/** Re-read the sign-in state after a sign-in or at start; when signed in, load the shell's data and open the event stream. */
export function refreshAuth() {
  session.signOutPending = false;
  return loadSession();
}

/**
 * A background check leaves the setup or sign-in page on screen, so what was typed there is kept; the start
 * screen only comes back when the check finds a signed-in user who is past first-run setup.
 *
 * @param {boolean} [background]
 */
async function loadSession(background = false) {
  if (!background) session.loading = true;
  const prevUserId = session.user?.id ?? null;
  try {
    if (await session.fetchStatus()) {
      if (!session.setupRequired && !session.setupResumeStep) session.loading = true;
      if (prevUserId !== null && session.user?.id !== prevUserId) {
        forgetAccount();
      }
      const epoch = sessionEpoch;
      connection.resetSession();
      router.sync();
      /** @type {ReturnType<typeof setTimeout> | undefined} */
      let timer;
      await Promise.race([
        serverData.refreshAll(),
        new Promise((resolve) => { timer = setTimeout(resolve, SHELL_WAIT_MS); }),
      ]);
      clearTimeout(timer);
      if (epoch !== sessionEpoch || !session.authenticated) return;
      loadDiscoveryOnVisit();
      liveEvents.connect((scopes) => serverData.refreshScoped(scopes));
    } else if (prevUserId !== null) {
      forgetAccount();
    }
  } finally {
    session.loading = false;
  }
}

/**
 * Apply the modes chosen in the setup wizard at once so the first screen is already trimmed.
 *
 * @param {Record<string, any>} savedSettings
 */
export function enterAfterSetup(savedSettings) {
  clearSetupStep();
  session.applySettings(savedSettings);
  return refreshAuth();
}

/** Ask the server to end the session, then show what it answers. */
async function endSession(background = false) {
  await session.logout();
  forgetAccount();
  await loadSession(background);
  // On the home network the bypass would sign this browser straight back in as the owner; show the
  // sign-in form instead so a household member can sign in here.
  if (session.bypassActive) session.forceLoginScreen = true;
}

export async function signOut() {
  await endSession();
  // The server can answer again during the check, before the sign-out reached it.
  if (session.signOutPending && session.authenticated) await endSession();
}

/** Start the shell: follow the address bar and check who is signed in. Returns the cleanup. */
export function startShell() {
  window.addEventListener('hashchange', router.sync);
  window.addEventListener('hashchange', loadDiscoveryOnVisit);
  const stopReconnect = connection.onReconnect(() => {
    if (session.signOutPending) {
      endSession(true);
      return;
    }
    if (!session.authenticated) {
      loadSession(true);
      return;
    }
    serverData.refreshAll();
    if (discovery.loadedOnce && discovery.error) discovery.load();
  });
  // An invite link must open for a visitor who is not signed in, so the address is read before the sign-in check.
  router.sync();
  refreshAuth();
  return () => {
    window.removeEventListener('hashchange', router.sync);
    window.removeEventListener('hashchange', loadDiscoveryOnVisit);
    stopReconnect();
    liveEvents.disconnect();
  };
}
