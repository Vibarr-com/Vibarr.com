import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { resumeAfterUnlock, noteTabActivity, idleLockWaitMs, idleLockOverdue, tabUseAction, crossTabLockAction, nextSplitRoute, shieldKeys, desktopAppLinks, DESKTOP_LOCK_KEY } from './App.svelte';
import { registerUnsaved, confirmLeave } from './lib/unsavedGuard.js';
import { Connection } from './lib/connection.svelte.js';

const source = fs.readFileSync(fileURLToPath(new URL('./App.svelte', import.meta.url)), 'utf8');

function lockedConnection() {
  const env = { authenticated: false };
  const conn = new Connection({
    fetch: async (url) => {
      if (String(url).endsWith('/auth/status')) return new Response(JSON.stringify({ authenticated: env.authenticated }), { status: 200 });
      return new Response('', { status: 200 });
    },
    setTimer: () => 0,
    clearTimer: () => {},
    isHidden: () => false,
    isSignedIn: () => true,
    currentEntry: () => '',
  });
  return { conn, env };
}

const settle = () => new Promise((r) => setTimeout(r, 0));

describe('desktop unlock', () => {
  it('clears the signed-out warning a background request raised during the lock and reloads the data', async () => {
    const { conn, env } = lockedConnection();
    let reloads = 0;
    conn.onReconnect(() => { reloads += 1; });
    conn.noteResponse(401, '/api/v1/system/pulse');
    await settle();
    expect(conn.signedOut).toBe(true);

    env.authenticated = true;
    resumeAfterUnlock(conn);
    await settle();
    expect(conn.signedOut).toBe(false);
    expect(reloads).toBe(1);
  });

  it('is what every lock screen runs, and the desktop polls rest while locked', () => {
    const handlers = source.match(/onUnlock=\{[^\n]*\}/g) || [];
    expect(handlers.length).toBeGreaterThan(0);
    for (const h of handlers) expect(h).toBe('onUnlock={unlockDesktop}');
    expect(source).toMatch(/function unlockDesktop\(\) \{\s*resumeAfterUnlock\(connection\);/);
    expect(source).toMatch(/if \(!isDesktopShellActive \|\| desktopLocked\) return;\s*if \(desktopMod\) desktopCustomWallpaper/);
  });
});

function sharedStorage() {
  const map = new Map();
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(k, String(v)); },
    removeItem: (k) => { map.delete(k); },
  };
}

describe('idle lock with several tabs open', () => {
  const MIN = 60 * 1000;
  const LIMIT = 5 * MIN;
  const T0 = 1_800_000_000_000;

  it('waits while another tab of the same browser is in use or playing', () => {
    const storage = sharedStorage();
    noteTabActivity(storage, T0);
    // The second tab is used four minutes in; the first tab's idle timer ends at five minutes.
    noteTabActivity(storage, T0 + 4 * MIN);
    expect(idleLockWaitMs(storage, T0 + 5 * MIN, LIMIT)).toBe(4 * MIN);
    // Nobody touched any tab since: the wait runs out and the lock may happen.
    expect(idleLockWaitMs(storage, T0 + 9 * MIN, LIMIT)).toBe(0);
  });

  it('locks at once when no tab ever reported use or the storage is not there', () => {
    expect(idleLockWaitMs(sharedStorage(), T0, LIMIT)).toBe(0);
    expect(idleLockWaitMs(null, T0, LIMIT)).toBe(0);
    const ahead = sharedStorage();
    noteTabActivity(ahead, T0 + MIN);
    expect(idleLockWaitMs(ahead, T0, LIMIT)).toBe(0);
  });

  it('writes mouse movement at most every few seconds', () => {
    const storage = sharedStorage();
    let writes = 0;
    const counting = { ...storage, setItem: (k, v) => { writes += 1; storage.setItem(k, v); } };
    let last = noteTabActivity(counting, T0);
    last = noteTabActivity(counting, T0 + 100, last);
    last = noteTabActivity(counting, T0 + 4000, last);
    expect(writes).toBe(1);
    last = noteTabActivity(counting, T0 + 6000, last);
    expect(writes).toBe(2);
    expect(last).toBe(T0 + 6000);
    expect(noteTabActivity(null, T0 + 60000, last)).toBe(last);
  });

  it('shows the lock in the other desktop tabs and lets them carry on after an unlock elsewhere', () => {
    const desktop = { canLock: true, locked: false, signedOut: false };
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, String(T0), desktop)).toBe('lock');
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, String(T0), { ...desktop, locked: true })).toBe('');
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, String(T0), { ...desktop, canLock: false })).toBe('');
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, null, { ...desktop, locked: true })).toBe('resume');
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, null, { canLock: false, locked: false, signedOut: true })).toBe('resume');
    expect(crossTabLockAction(DESKTOP_LOCK_KEY, null, desktop)).toBe('');
    expect(crossTabLockAction('something-else', '1', desktop)).toBe('');
  });

  it('asks the other tabs before the idle timer locks, and only the locking tab ends the session', () => {
    const idle = source.slice(source.indexOf('const onIdle = () => {'), source.indexOf('const arm = () => schedule(limitMs);'));
    expect(idle.indexOf('idleLockWaitMs(')).toBeGreaterThan(-1);
    expect(idle.indexOf('idleLockWaitMs(')).toBeLessThan(idle.indexOf('lockDesktopScreen(false)'));
    const show = source.slice(source.indexOf('function showDesktopLock() {'), source.indexOf('function lockDesktopScreen('));
    expect(show).toContain('desktopLocked = true');
    expect(show).not.toContain('/auth/logout');
  });
});

describe('idle lock after sleep or in a tab opened later', () => {
  const MIN = 60 * 1000;
  const LIMIT = 5 * MIN;
  const T0 = 1_800_000_000_000;
  const used = (at) => {
    const storage = sharedStorage();
    noteTabActivity(storage, at);
    return storage;
  };
  const desktop = { ready: true, locked: false, guarded: true, playing: () => false, limitMs: LIMIT };

  it('knows when the last use is longer ago than the limit', () => {
    expect(idleLockOverdue(used(T0), T0 + 8 * 60 * MIN, LIMIT)).toBe(true);
    expect(idleLockOverdue(used(T0), T0 + LIMIT, LIMIT)).toBe(true);
    expect(idleLockOverdue(used(T0), T0 + MIN, LIMIT)).toBe(false);
    expect(idleLockOverdue(sharedStorage(), T0, LIMIT)).toBe(false);
    expect(idleLockOverdue(null, T0, LIMIT)).toBe(false);
    expect(idleLockOverdue(used(T0), T0 + 8 * 60 * MIN, 0)).toBe(false);
    expect(idleLockOverdue(used(T0), T0 + 8 * 60 * MIN, NaN)).toBe(false);
  });

  it('locks on the first mouse move after a long absence instead of counting it as use', () => {
    const storage = used(T0);
    expect(tabUseAction(storage, T0 + MIN, desktop)).toBe('record');
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, desktop)).toBe('lock');
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, { ...desktop, playing: () => true })).toBe('record');
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, { ...desktop, guarded: false })).toBe('record');
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, { ...desktop, limitMs: 0 })).toBe('record');
  });

  it('records nothing before the lock setting is known or while locked', () => {
    const storage = used(T0);
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, { ...desktop, ready: false })).toBe('');
    expect(tabUseAction(storage, T0 + 8 * 60 * MIN, { ...desktop, locked: true })).toBe('');
  });

  it('runs that check on every sign of life in the page', () => {
    const start = source.indexOf('$effect(() => {', source.indexOf('// Tell the other tabs that the owner is here'));
    const body = source.slice(start + '$effect(() => {'.length, source.indexOf('\n  });', start));
    const open = (storage, clock) => {
      const seen = { locks: 0, on: {}, beat: null };
      const target = { addEventListener: (ev, fn) => { seen.on[ev] = fn; }, removeEventListener: () => {} };
      const env = {
        isOwner: true, desktopLockAvailable: true, isDesktopShellActive: true, desktopMod: {}, desktopLocked: false,
        desktopPrefs: { inactivity_lock_min: 5 }, session: { profileLoaded: true },
        sharedStore: () => storage, hasActivePlayback: () => false, lockDesktopScreen: () => { seen.locks += 1; },
        tabUseAction, noteTabActivity, untrack: (fn) => fn(),
        window: target, document: { ...target, hidden: false }, Date: { now: () => clock.now },
        setInterval: (fn) => { seen.beat = fn; }, clearInterval: () => {},
      };
      new Function(...Object.keys(env), body)(...Object.values(env));
      return seen;
    };

    const clock = { now: T0 + 8 * 60 * MIN };
    expect(open(used(T0), clock).locks, 'tab opened later').toBe(1);
    for (const ev of ['mousemove', 'keydown', 'pointerdown', 'wheel', 'visibilitychange', 'beat']) {
      clock.now = T0;
      const storage = used(T0);
      const tab = open(storage, clock);
      expect(tab.locks, ev).toBe(0);
      clock.now = T0 + 8 * 60 * MIN;
      if (ev === 'beat') tab.beat();
      else tab.on[ev]();
      expect(tab.locks, ev).toBe(1);
      expect(idleLockOverdue(storage, clock.now, LIMIT), ev).toBe(true);
    }
  });

  it('counts signing in as use, so a fresh sign-in is not locked at once', () => {
    for (const fn of ['function unlockDesktop() {', 'async function handleSignedIn(']) {
      const body = source.slice(source.indexOf(fn)).split('\n  }\n')[0];
      expect(body, fn).toContain('noteUseNow();');
    }
    expect(source).toMatch(/onComplete=\{\(saved\) => \{ noteUseNow\(\);/);
    expect(source).toMatch(/onSwitched=\{async \(\) => \{ noteUseNow\(\);/);
  });
});

describe('desktop split view and unsaved edits', () => {
  it('asks before a split change that would rebuild a page with unsaved edits, and stays put on "no"', () => {
    const forget = registerUnsaved(() => true);
    try {
      let asked = 0;
      const no = () => confirmLeave(() => { asked += 1; return false; });
      const yes = () => confirmLeave(() => { asked += 1; return true; });
      expect(nextSplitRoute('system-general', '', no)).toBe('system-general');
      expect(nextSplitRoute('', 'media-queue', no)).toBe('');
      expect(nextSplitRoute('system-general', 'media-queue', no)).toBe('system-general');
      expect(asked).toBe(3);
      expect(nextSplitRoute('system-general', '', yes)).toBe('');
      expect(nextSplitRoute('system-general', 'media-queue', yes)).toBe('media-queue');
      expect(asked).toBe(5);
      // Nothing changes: no question.
      expect(nextSplitRoute('system-general', 'system-general', no)).toBe('system-general');
      expect(nextSplitRoute('', null, no)).toBe('');
      expect(asked).toBe(5);
    } finally {
      forget();
    }
  });

  it('changes freely when nothing is unsaved', () => {
    let asked = 0;
    const ask = () => confirmLeave(() => { asked += 1; return false; });
    expect(nextSplitRoute('system-general', '', ask)).toBe('');
    expect(nextSplitRoute('', 'media-queue', ask)).toBe('media-queue');
    expect(asked).toBe(0);
  });

  it('is the only way the split route changes, and a layout switch asks first too', () => {
    const writes = source.match(/desktopSplitRoute = /g) || [];
    // The declaration, the guarded setter, and the reset after a confirmed switch to the classic layout.
    expect(writes.length).toBe(3);
    expect(source).toMatch(/function setDesktopSplit\(wanted\) \{\s*desktopSplitRoute = nextSplitRoute\(desktopSplitRoute, wanted, confirmLeave\);/);
    expect(source).toMatch(/async function switchShellMode\([^)]*\) \{\s*(\/\/[^\n]*\s*)?if \(!confirmLeave\(\)\) return;/);
  });
});

describe('support bundle', () => {
  const topBar = fs.readFileSync(fileURLToPath(new URL('./components/desktop/DesktopTopBar.svelte', import.meta.url)), 'utf8');

  it('is mounted for the owner only and closes again', () => {
    expect(source).toMatch(/import SupportBundleModal from '\.\/components\/SupportBundleModal\.svelte';/);
    expect(source).toMatch(/\{#if isOwner && supportBundleOpen\}\s*<SupportBundleModal onClose=\{\(\) => \(supportBundleOpen = false\)\} onNotice=\{setNotice\} \/>/);
  });

  it('opens from the Classic Mode sidebar footer for the owner, beside the version and not in the crowded account row', () => {
    const accountRow = source.slice(source.indexOf('<div class="dock-icons">'), source.indexOf('<div class="dock-quick-row">'));
    expect(accountRow).not.toMatch(/supportBundleOpen/);
    expect(source).toMatch(/vibarr\.com<\/span>\s*\{#if isOwner\}\s*<button type="button" class="dock-ic" title=\{t\('Download Support Bundle'\)\} aria-label=\{t\('Download Support Bundle'\)\} onclick=\{\(\) => \(supportBundleOpen = true\)\}>/);
  });

  it('opens from the Desktop Mode user menu', () => {
    expect(source).toMatch(/onOpenSupportBundle=\{isOwner \? \(\) => \(supportBundleOpen = true\) : null\}/);
    expect(topBar).toMatch(/\{#if onOpenSupportBundle\}\s*<button type="button" class="dt-menu-row" onclick=\{\(\) => \{ closeMenus\(\); onOpenSupportBundle\(\); \}\}><LifeBuoy size=\{13\} \/> \{t\('Download Support Bundle'\)\}<\/button>/);
  });
});

describe('member menu', () => {
  const sidebar = source.slice(source.indexOf('<!-- Request-only portal for members'), source.indexOf('{:else if mobileEverydayNav}'));
  const tabbar = source.slice(source.indexOf('<nav class="mobile-tabbar"'));
  const memberTabs = tabbar.slice(tabbar.indexOf('{#if !isOwner}'), tabbar.indexOf('{:else}'));

  it.each(['requests-discover', 'requests-movies', 'requests-tv', 'requests-queue', 'requests-personal-blacklist'])('shows %s in the sidebar only when the page is switched on', (page) => {
    expect(sidebar).toMatch(new RegExp(`\\{#if !session\\.hiddenRoutes\\.has\\('${page}'\\)\\}\\s*\\{@render nav\\(\\{ to: '${page}'`));
  });

  it.each(['requests-discover', 'requests-queue'])('shows the %s phone tab only when the page is switched on', (page) => {
    expect(memberTabs).toMatch(new RegExp(`\\{#if !session\\.hiddenRoutes\\.has\\('${page}'\\)\\}\\s*\\{@render tab\\('${page}'`));
  });
});

describe('desktop lock and unsaved edits', () => {
  const show = source.slice(source.indexOf('function showDesktopLock() {'), source.indexOf('function lockDesktopScreen('));
  const markup = source.slice(source.indexOf('</script>\n\n{#snippet'));

  it('keeps the pages loaded under the lock when there are unsaved edits', () => {
    expect(show).toMatch(/lockKeepsPages = hasUnsaved\(\);/);
    expect(markup).toContain('{:else if lockActive && !lockOverPages}');
    expect(markup).not.toContain('{:else if desktopLocked && isOwner && desktopLockAvailable}\n  <DesktopLockScreen');
  });

  it('only keeps them while the desktop shell is the one on screen, so a narrowed window never opens the Classic pages', () => {
    expect(source).toMatch(/lockOverPages = \$derived\(lockActive && lockKeepsPages && isDesktopShellActive && Boolean\(desktopMod\)\)/);
  });

  it('hides the pages and their open dialogs, stops playback, and signs out before the lock is lifted', () => {
    expect(markup).toMatch(/class="dt-shell" inert=\{[^}]*\} style:display=\{lockOverPages \? 'none' : undefined\}/);
    expect(source).toContain(':global(body.dt-pages-locked > :not(#app)) { display: none !important; }');
    expect(show).toMatch(/if \(lockKeepsPages\) document\.querySelectorAll\('video, audio'\)\.forEach\(\(m\) => m\.pause\(\)\);/);
    expect(source).toMatch(/async function signOutFromLock\(\) \{[^}]*await signOut\(\);[^}]*desktopLocked = false;/);
    expect(markup.match(/onSignOut=\{signOutFromLock\}/g)).toHaveLength(2);
  });

  it('stays locked when the server could not end the session', () => {
    expect(source).toMatch(/await signOut\(\);\s*if \(session\.authenticated && !session\.forceLoginScreen\) return;[^\n]*\n\s*desktopLocked = false;/);
  });

  it('keeps keys typed on the lock screen away from the pages under it until the unlock', () => {
    const win = new EventTarget();
    let heard = 0;
    const press = () => {
      const e = new Event('keydown', { bubbles: true });
      const own = e.stopPropagation.bind(e);
      let stopped = false;
      e.stopPropagation = () => { stopped = true; own(); };
      win.dispatchEvent(e);
      if (!stopped) heard += 1;
    };
    const release = shieldKeys(win);
    press();
    expect(heard).toBe(0);
    release();
    press();
    expect(heard).toBe(1);
  });
});

describe('desktop app list', () => {
  const list = source.slice(source.indexOf('const desktopApps = $derived.by('), source.indexOf('const desktopSplitCandidates'));

  it('offers Sports & Events and Creator Channels when they are switched on', () => {
    expect(list).toMatch(/workspaceProfile\.module_sports \? \{ route: 'media-events', label: 'Sports & Events'/);
    expect(list).toMatch(/workspaceProfile\.module_creators \? \{ route: 'media-channels', label: 'Creator Channels'/);
    expect(list.indexOf("'media-events'")).toBeGreaterThan(list.indexOf("'system-general'"));
  });
});

describe('connected apps on the desktop', () => {
  it('links the apps the way the server sends them', () => {
    expect(desktopAppLinks([
      { id: 3, app_type: 'radarr', name: 'Movies', base_url: ' http://movies.example:7878 ' },
      { id: 4, app_type: 'sonarr', name: '', base_url: 'https://shows.example' },
    ])).toEqual([
      { id: 'ext-3', label: 'Movies', url: 'http://movies.example:7878' },
      { id: 'ext-4', label: 'sonarr', url: 'https://shows.example' },
    ]);
  });

  it('leaves out anything that is not a web address', () => {
    expect(desktopAppLinks([{ id: 1, base_url: 'javascript:alert(1)' }, { id: 2 }, null])).toEqual([]);
    expect(desktopAppLinks(undefined)).toEqual([]);
  });

  it('does not repeat an app the owner already pinned', () => {
    const apps = [{ id: 1, name: 'Movies', base_url: 'http://movies.example:7878/' }, { id: 2, name: 'Shows', base_url: 'http://shows.example' }];
    const pinned = [{ id: 'p1', label: 'My movies', url: 'http://Movies.example:7878' }];
    expect(desktopAppLinks(apps, pinned).map((a) => a.label)).toEqual(['Shows']);
  });

  it('keeps the pinned apps in front where only a few fit', () => {
    for (const name of ['DesktopHome', 'DesktopBrowserWindow', 'DesktopCommandPalette']) {
      const view = fs.readFileSync(fileURLToPath(new URL(`./components/desktop/${name}.svelte`, import.meta.url)), 'utf8');
      expect(view, name).toMatch(/\[\.\.\.\(?pinnedApps\b.{0,12}\.\.\.\(?externalApps\b/);
    }
  });
});
