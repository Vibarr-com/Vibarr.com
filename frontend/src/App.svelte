<script module>
  /** The lock screen signed in again: drop the session warning raised while locked and reload the page's data. */
  export function resumeAfterUnlock(conn) {
    conn.signedIn();
  }

  // Shared by every tab of this browser: one sign-in serves them all, so the idle lock must look at all of them.
  const ACTIVITY_KEY = 'vibarr.desktop.lastActive';
  export const DESKTOP_LOCK_KEY = 'vibarr.desktop.locked';
  const ACTIVITY_WRITE_GAP_MS = 5000;

  /** Record that this tab is in use or playing. Returns the time of the last write, for the next call. */
  export function noteTabActivity(storage, now, lastWrite = 0) {
    if (now - lastWrite < ACTIVITY_WRITE_GAP_MS) return lastWrite;
    try {
      storage.setItem(ACTIVITY_KEY, String(now));
    } catch {
      return lastWrite;
    }
    return now;
  }

  /** How long the idle lock still has to wait, counting every tab's last use; 0 means lock now. */
  export function idleLockWaitMs(storage, now, limitMs) {
    let last = 0;
    try {
      last = Number(storage.getItem(ACTIVITY_KEY)) || 0;
    } catch {}
    if (last <= 0 || last > now) return 0;
    return Math.max(0, limitMs - (now - last));
  }

  /** True when the last use in any tab is at least the limit ago. No recorded use, or a limit of 0 (Off), is never overdue. */
  export function idleLockOverdue(storage, now, limitMs) {
    let last = 0;
    try {
      last = Number(storage.getItem(ACTIVITY_KEY)) || 0;
    } catch {}
    return limitMs > 0 && last > 0 && now - last >= limitMs;
  }

  /**
   * What a sign of life in this tab does: 'record' it, 'lock' because the desktop sat unused past the limit
   * (the computer slept, or the tab was opened again much later), or '' for nothing.
   */
  export function tabUseAction(storage, now, { ready, locked, guarded, playing, limitMs }) {
    if (!ready || locked) return '';
    return guarded && idleLockOverdue(storage, now, limitMs) && !playing() ? 'lock' : 'record';
  }

  /** What this tab does when another tab locks ('lock') or unlocks ('resume') the desktop; '' = nothing. */
  export function crossTabLockAction(key, newValue, { canLock, locked, signedOut }) {
    if (key !== DESKTOP_LOCK_KEY) return '';
    if (newValue) return canLock && !locked ? 'lock' : '';
    return locked || signedOut ? 'resume' : '';
  }

  /** The split pane's next route. A change rebuilds the open pages, so unsaved edits get the usual question first. */
  export function nextSplitRoute(current, wanted, mayLeave) {
    const now = current || '';
    const next = wanted || '';
    if (next === now) return now;
    return mayLeave() ? next : now;
  }

  /** Keys typed on the lock screen must not reach the hidden windows under it. Returns the cleanup. */
  export function shieldKeys(target) {
    const stop = (e) => e.stopPropagation();
    target.addEventListener('keydown', stop, { capture: true });
    return () => target.removeEventListener('keydown', stop, { capture: true });
  }

  /** The connected apps as links for the desktop: web addresses only, without those the owner already pinned. */
  export function desktopAppLinks(apps, pinned = []) {
    const address = (url) => String(url || '').trim().replace(/\/+$/, '').toLowerCase();
    const taken = new Set((pinned || []).map((p) => address(p?.url)));
    return (apps || [])
      .filter((a) => /^https?:\/\//i.test(String(a?.base_url || '').trim()) && !taken.has(address(a.base_url)))
      .map((a) => ({
        id: 'ext-' + (a.id || a.name),
        label: a.name || a.app_type || 'External App',
        url: String(a.base_url).trim(),
      }));
  }

  function sharedStore() {
    try {
      return window.localStorage;
    } catch {
      return null;
    }
  }

  function hasActivePlayback() {
    try {
      return Boolean(document.fullscreenElement) || Array.from(document.querySelectorAll('video, audio')).some((m) => !m.paused && !m.ended);
    } catch {
      return false;
    }
  }
</script>

<script>
  import { onMount, tick, untrack } from 'svelte';
  import {
    Home, LifeBuoy, PlusCircle, Compass, Film, Tv, EyeOff, Ban, UserX, Inbox, FolderOpen, Calendar, Download, Radio,
    HardDriveDownload, Cpu, Server, SlidersHorizontal, Settings, Activity, Stethoscope, KeyRound,
    Lock, LogOut, ChevronRight, HardDrive, Globe, Play, Trophy, MonitorPlay, FileInput, CalendarClock,
    ChevronDown, Menu, X, Monitor, Heart, Users, Sparkles, Clock,
  } from '@lucide/svelte';
  import { LANGUAGES, getLangMeta, setLang, t, roleLabel } from './lib/i18n.svelte.js';
  import { session, setupActionFor } from './lib/stores/workspace.svelte.js';
  import { router, ROUTE_TITLES, DESKTOP_CONFIG_ROUTES, lazyViewFor, isCategoryActive } from './lib/stores/router.svelte.js';
  import { library } from './lib/stores/library.svelte.js';
  import { liveEvents } from './lib/stores/events.svelte.js';
  import { serverData as data } from './lib/stores/serverData.svelte.js';
  import { discovery } from './lib/stores/discovery.svelte.js';
  import { ui, observeDomTranslation } from './lib/stores/ui.svelte.js';
  import { refreshAuth, enterAfterSetup, signOut, startShell } from './lib/stores/bootstrap.js';
  import { connection } from './lib/connection.svelte.js';
  import { confirmLeave, hasUnsaved } from './lib/unsavedGuard.js';
  import { holdSignInPrompt } from './components/ConnectionStatus.svelte';
  import RotatingBackdrop from './components/RotatingBackdrop.svelte';
  import AccountSecurityModal from './components/AccountSecurityModal.svelte';
  import ConfirmModal from './components/ConfirmModal.svelte';
  import JoinInviteView from './components/JoinInviteView.svelte';
  import LoginView from './components/LoginView.svelte';
  import SupporterModal from './components/SupporterModal.svelte';
  import WelcomeOnboardingModal from './components/WelcomeOnboardingModal.svelte';
  import ServerAnnouncementBar from './components/ServerAnnouncementBar.svelte';
  import HouseholdSwitcherModal from './components/HouseholdSwitcherModal.svelte';
  import UpdateAvailableModal from './components/UpdateAvailableModal.svelte';
  import SupportBundleModal from './components/SupportBundleModal.svelte';
  import DesktopCommandPalette from './components/desktop/DesktopCommandPalette.svelte';
  import MiniPlayerDock from './components/MiniPlayerDock.svelte';
  import { portal } from './lib/portal.js';
  import { miniPlayer } from './lib/stores/miniPlayer.svelte.js';
  import HomeView from './components/HomeView.svelte';
  import DiscoverView from './components/DiscoverView.svelte';
  import BlacklistView from './components/BlacklistView.svelte';
  import LibraryView from './components/LibraryView.svelte';
  import CalendarView from './components/CalendarView.svelte';
  import QueueGuardView from './components/QueueGuardView.svelte';
  import UsersView from './components/UsersView.svelte';
  import SportsEventsView from './components/SportsEventsView.svelte';
  import CreatorChannelsView from './components/CreatorChannelsView.svelte';
  import ImportMediaView from './components/ImportMediaView.svelte';
  import SchedulingView from './components/SchedulingView.svelte';
  import HistoryView from './components/HistoryView.svelte';
  import NotificationsView from './components/NotificationsView.svelte';
  import RootFoldersView from './components/RootFoldersView.svelte';
  import RequestOptionsView from './components/RequestOptionsView.svelte';
  import AppShell from './components/appshell/AppShell.svelte';
  import { requestsMenu, appSettingsLinks } from './lib/appMenus.js';
  import MediaDetailModal from './components/MediaDetailModal.svelte';
  import SmartHuntSettingsView from './components/SmartHuntSettingsView.svelte';
  import DesktopLockScreen from './components/desktop/DesktopLockScreen.svelte';
  // Desktop Mode and the regular layout each render one <main>; only one is on the page at a time.
  const MAIN_CONTENT_ID = 'main-content';

  // Heavy media and owner configuration views load on demand so startup stays light.
  const lazyViewLoaders = {
    player: () => import('./components/PlayerView.svelte'),
    iptv: () => import('./components/IptvPanel.svelte'),
    activity: () => import('./components/ActivityView.svelte'),
    tools: () => import('./components/ToolsView.svelte'),
    logs: () => import('./components/LogsView.svelte'),
    backups: () => import('./components/BackupsView.svelte'),
    settings: () => import('./components/SettingsView.svelte'),
    desktop: () => import('./components/desktop/index.js'),
    setup: () => import('./components/SetupWizard.svelte'),
  };
  let lazyViews = $state({});
  let lazyViewErrors = $state({});
  // Phones show the sign-in warning banners as one line; this opens the full text.
  let authBannerOpen = $state(false);
  const pendingLazyViews = {};
  function ensureLazyView(key) {
    if (lazyViews[key] || pendingLazyViews[key] || !lazyViewLoaders[key]) return;
    if (lazyViewErrors[key]) {
      const next = { ...lazyViewErrors };
      delete next[key];
      lazyViewErrors = next;
    }
    pendingLazyViews[key] = lazyViewLoaders[key]()
      .then((mod) => { lazyViews = { ...lazyViews, [key]: key === 'desktop' ? mod : mod.default }; })
      .catch((err) => {
        lazyViewErrors = {
          ...lazyViewErrors,
          [key]: err?.message || 'Failed to load view chunk.',
        };
      })
      .finally(() => { delete pendingLazyViews[key]; });
  }
  function openPlayer(path, rootId = '') {
    navigate('media-player', rootId ? { path, root_id: rootId } : { path });
  }

  const user = $derived(session.user);
  const isOwner = $derived(session.isOwner);
  const workspaceProfile = $derived(session.profile);
  const route = $derived(router.route);
  const navigate = router.navigate;
  const setNotice = ui.setNotice;
  const refreshAllData = () => data.refreshAll();
  const applySettings = (s) => { session.applySettings(s); router.sync(); };
  const activeLangMeta = $derived(getLangMeta());
  let dtBannerHeight = $state(0);
  router.onNavigate = () => { ui.mobileMenuOpen = false; };
  router.onRouteChange = () => { ui.notice = ''; };

  $effect(() => {
    if (!session.authenticated || session.setupRequired) return;
    const key = lazyViewFor(route);
    if (key) ensureLazyView(key);
    if (desktopSplitRoute) {
      const sk = lazyViewFor(desktopSplitRoute);
      if (sk) ensureLazyView(sk);
    }
    if (isDesktopShellActive) ensureLazyView('desktop');
  });
  $effect(() => {
    if (session.setupRequired || session.setupResumeStep) ensureLazyView('setup');
  });
  $effect(() => data.loadForRoute());
  $effect(() => ui.scheduleNoticeDismiss());

  // ── Owner-Only Desktop Mode State (strictly owner + >= 960px + unlocked) ──
  const canUseDesktopMode = $derived(
    isOwner &&
    ui.isDesktopViewport &&
    !workspaceProfile.desktop_locked_off &&
    !workspaceProfile.feature_locks?.disable_desktop
  );
  const isDesktopShellActive = $derived(canUseDesktopMode && workspaceProfile.ui_shell_mode === 'desktop');
  let desktopSplitRoute = $state('');
  let desktopLauncherOpen = $state(false);
  let desktopAppDrawerOpen = $state(false);
  let desktopBrowserOpen = $state(false);
  let desktopTopFocus = $state('app'); // 'app' | 'browser'
  let desktopWindowFloating = $state(false);
  let desktopCustomizerOpen = $state(false);
  let desktopCustomizerTab = $state('appearance');
  let desktopLocked = $state(false);
  let desktopSwitchModalOpen = $state(false);
  let desktopDrives = $state(null);
  let desktopPulse = $state(null);
  let desktopVpnStatus = $state(null);
  let desktopCustomWallpaper = $state('');

  const desktopMod = $derived(lazyViews.desktop || null);
  const desktopPrefs = $derived(
    desktopMod
      ? desktopMod.normalizeDesktopPrefs(workspaceProfile.desktop_prefs)
      : { wallpaper_mode: 'gradient', wallpaper_preset: 'obsidian-indigo', wallpaper_color: '#0b1220', wallpaper_blur: 10, wallpaper_dim: 58, auto_hide_dock: false, zen_mode: false, inactivity_lock_min: 5, widgets: {} }
  );
  const desktopWallpaperCss = $derived.by(() => {
    const list = desktopMod?.WALLPAPER_GRADIENTS || [];
    const hit = list.find((g) => g.id === desktopPrefs.wallpaper_preset) || list[0];
    return hit?.css || 'linear-gradient(145deg, #070c18 0%, #0d152a 52%, #091020 100%)';
  });
  const desktopHeroFanart = $derived.by(() => {
    const first = discovery.trending?.[0] || discovery.smartHunt?.[0] || discovery.popularMovies?.[0];
    return first?.backdrop_url || first?.poster_url || '';
  });
  const desktopApps = $derived.by(() => {
    const scope = workspaceProfile.media_scope || 'both';
    const hasAuto = scope !== 'none';
    const list = [
      { route: 'home', label: 'Desktop', icon: Home },
      hasAuto && workspaceProfile.module_requests ? { route: 'requests-discover', label: 'Requests', icon: Compass } : null,
      hasAuto && workspaceProfile.stack_mode !== 'apps_only' ? { route: 'media-collection', label: 'Library', icon: Film } : null,
      workspaceProfile.module_web_player ? { route: 'media-player', label: 'Watch', icon: Play } : null,
      workspaceProfile.module_iptv ? { route: 'media-iptv', label: 'Live TV', icon: Radio } : null,
      hasAuto ? { route: 'media-queue', label: 'Downloads', icon: Download, badge: activeDownloadCount } : null,
      hasAuto ? { route: 'media-calendar', label: 'Calendar', icon: Calendar } : null,
      workspaceProfile.stack_mode !== 'apps_only' || !hasAuto ? { route: 'config-folders', label: 'Drives', icon: HardDrive } : null,
      workspaceProfile.module_media_convert ? { route: 'convert-queue', label: 'Convert', icon: Cpu } : null,
      { route: 'system-general', label: 'Settings', icon: Settings },
      // Last, so the Alt+1..6 shortcuts keep their pages.
      workspaceProfile.module_sports ? { route: 'media-events', label: 'Sports & Events', icon: Trophy } : null,
      workspaceProfile.module_creators ? { route: 'media-channels', label: 'Creator Channels', icon: MonitorPlay } : null,
    ];
    return list.filter(Boolean);
  });
  const desktopSplitCandidates = $derived(desktopApps.filter((a) => a.route !== 'home'));
  const desktopShortcutRoutes = $derived(desktopApps.slice(0, 6).map((a) => a.route));

  function isHomeBackRoute(r) {
    if (!r) return true;
    if (r === 'requests-discover' || r === 'media-collection' || r === 'media-queue' ||
        r === 'media-player' || r === 'media-iptv' || r === 'convert-queue' ||
        r === 'config-folders' || r === 'guard-storage') return true;
    if ((r.startsWith('system-') && r !== 'system-logs' && r !== 'system-backups') ||
        (r.startsWith('config-') && r !== 'config-scheduling')) return true;
    return false;
  }

  function setDesktopSplit(wanted) {
    desktopSplitRoute = nextSplitRoute(desktopSplitRoute, wanted, confirmLeave);
    return desktopSplitRoute === (wanted || '');
  }

  function openDesktopSplit(targetRoute) {
    if (!targetRoute || targetRoute === 'home') {
      setDesktopSplit('');
      return;
    }
    if (route === 'home') {
      const leftPick = targetRoute === 'media-queue'
        ? (desktopSplitCandidates.find((c) => c.route !== 'media-queue')?.route || 'requests-discover')
        : 'media-queue';
      navigate(leftPick);
      setDesktopSplit(targetRoute === leftPick ? '' : targetRoute);
      return;
    }
    setDesktopSplit(targetRoute === route ? '' : targetRoute);
  }
  const desktopExternalApps = $derived(desktopAppLinks(
    data.externalApps,
    workspaceProfile.feature_locks?.disable_pinned_apps ? [] : workspaceProfile.desktop_pinned_apps,
  ));

  async function refreshDesktopDrives() {
    if (!isDesktopShellActive) return;
    const res = await fetch('/api/v1/drives/overview').catch(() => null);
    if (res?.ok) desktopDrives = await res.json().catch(() => null);
  }
  async function refreshDesktopPulse() {
    if (!isDesktopShellActive) return;
    const res = await fetch('/api/v1/system/pulse').catch(() => null);
    if (res?.ok) desktopPulse = await res.json().catch(() => null);
  }
  async function refreshDesktopVpn() {
    if (!isDesktopShellActive) return;
    const res = await fetch('/api/v1/vpn/status').catch(() => null);
    if (res?.ok) desktopVpnStatus = await res.json().catch(() => null);
  }

  async function patchDesktopSetting(patch) {
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        setNotice(t(d.detail || 'Could not save setting.'));
        return false;
      }
      const updated = await res.json().catch(() => null);
      if (updated) applySettings(updated);
      return true;
    } catch {
      setNotice(t('Could not save setting.'));
      return false;
    }
  }

  async function switchShellMode(targetMode, clearPinned = false) {
    // The other layout rebuilds every open page.
    if (!confirmLeave()) return;
    const patch = { ui_shell_mode: targetMode };
    if (clearPinned) patch.desktop_pinned_apps = [];
    const ok = await patchDesktopSetting(patch);
    if (ok) {
      desktopSwitchModalOpen = false;
      if (targetMode === 'classic') {
        desktopSplitRoute = '';
        desktopLocked = false;
      }
    }
  }

  function requestSwitchToClassic() {
    if ((workspaceProfile.desktop_pinned_apps || []).length > 0) {
      desktopSwitchModalOpen = true;
    } else {
      switchShellMode('classic', false);
    }
  }

  // Load saved custom wallpaper & poll owner-only desktop telemetry while Desktop Mode is active.
  // Nothing is asked while locked: the lock ended the session, so every answer would be "not signed in".
  $effect(() => {
    if (!isDesktopShellActive || desktopLocked) return;
    if (desktopMod) desktopCustomWallpaper = desktopMod.loadCustomWallpaper();
    refreshDesktopDrives();
    refreshDesktopPulse();
    refreshDesktopVpn();
    const id = setInterval(() => {
      if (!document.hidden) refreshDesktopPulse();
    }, 15000);
    const did = setInterval(() => {
      if (document.hidden) return;
      refreshDesktopDrives();
      refreshDesktopVpn();
    }, 60000);
    const onVisible = () => {
      if (!document.hidden) refreshDesktopPulse();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      clearInterval(id);
      clearInterval(did);
      document.removeEventListener('visibilitychange', onVisible);
    };
  });

  // 5-minute default Auto-Inactivity Lock for Desktop Mode (owner password required to unlock).
  // Disabled automatically when Local Bypass or No Login mode is active because login can be bypassed.
  const desktopLockAvailable = $derived(session.desktopLockAllowed);
  const lockActive = $derived(desktopLocked && isOwner && desktopLockAvailable);
  // With unsaved edits the pages stay loaded, hidden and unreachable, under the lock; otherwise they are removed.
  let lockKeepsPages = $state(false);
  const lockOverPages = $derived(lockActive && lockKeepsPages && isDesktopShellActive && Boolean(desktopMod));

  $effect(() => {
    if (!lockOverPages) return;
    // Open dialogs sit beside the app in <body>, outside the hidden shell.
    document.body.classList.add('dt-pages-locked');
    const release = shieldKeys(window);
    return () => {
      release();
      document.body.classList.remove('dt-pages-locked');
    };
  });

  $effect(() => {
    if (!desktopLockAvailable) {
      if (desktopLocked) desktopLocked = false;
      clearDesktopLockKey();
    }
  });

  $effect(() => {
    holdSignInPrompt(desktopLocked);
  });

  let lockLogoutTimer;

  function clearDesktopLockKey() {
    clearTimeout(lockLogoutTimer);
    lockLogoutTimer = undefined;
    try {
      sharedStore()?.removeItem(DESKTOP_LOCK_KEY);
    } catch {}
  }

  function revokeSessionForLock(attempt = 0) {
    clearTimeout(lockLogoutTimer);
    lockLogoutTimer = undefined;
    if (!desktopLocked) return;
    fetch('/api/v1/auth/logout', { method: 'POST' })
      .then((res) => {
        if (res.ok || res.status === 401 || !desktopLocked) return;
        const delay = Math.min(10000, 2000 * Math.pow(2, attempt));
        lockLogoutTimer = setTimeout(() => revokeSessionForLock(Math.min(attempt + 1, 3)), delay);
      })
      .catch(() => {
        if (!desktopLocked) return;
        const delay = Math.min(10000, 2000 * Math.pow(2, attempt));
        lockLogoutTimer = setTimeout(() => revokeSessionForLock(Math.min(attempt + 1, 3)), delay);
      });
  }

  function noteUseNow() {
    noteTabActivity(sharedStore(), Date.now());
  }

  function unlockDesktop() {
    resumeAfterUnlock(connection);
    noteUseNow();
    desktopLocked = false;
    clearDesktopLockKey();
  }

  async function signOutFromLock() {
    // The lock stays up until the sign-out is done, so the pages under it never show.
    await signOut();
    if (session.authenticated && !session.forceLoginScreen) return; // The server did not end the session.
    desktopLocked = false;
    clearDesktopLockKey();
  }

  function showDesktopLock() {
    lockKeepsPages = hasUnsaved();
    if (lockKeepsPages) document.querySelectorAll('video, audio').forEach((m) => m.pause());
    desktopLocked = true;
    desktopLauncherOpen = false;
    desktopCustomizerOpen = false;
    desktopSwitchModalOpen = false;
    discovery.inspectItem = null;
    ui.showAccountSecurity = false;
  }

  function lockDesktopScreen(manual = false) {
    if (!desktopLockAvailable) {
      if (manual) {
        setNotice(t('Password lock is disabled while Local Bypass or No Login mode is active.'));
      }
      return;
    }
    showDesktopLock();
    try {
      sharedStore()?.setItem(DESKTOP_LOCK_KEY, String(Date.now()));
    } catch {}
    // Revoke the server-side session cookie immediately (retrying on transient outage) so F5 / new tab /
    // DevTools cannot bypass the lock; DesktopLockScreen calls POST /api/v1/auth/login to mint a fresh session.
    revokeSessionForLock();
  }

  // If the previous lock's logout request failed during an outage/restart and the page reloads with a live
  // cookie, enforce the persisted lock marker immediately and finish revoking the session.
  $effect(() => {
    if (!session.authenticated || !isOwner || !desktopLockAvailable || desktopLocked) return;
    let persisted = '';
    try {
      persisted = sharedStore()?.getItem(DESKTOP_LOCK_KEY) || '';
    } catch {}
    if (persisted) {
      showDesktopLock();
      revokeSessionForLock();
    }
  });

  // Another tab unlocked: carry on here only once the server confirms the same account is signed in again.
  async function resumeIfSignedIn() {
    const st = await fetch('/api/v1/auth/status', { cache: 'no-store' }).then((r) => r.json()).catch(() => null);
    if (st?.authenticated && st.user?.id && st.user.id === user?.id) unlockDesktop();
  }

  // The sign-in is shared by every tab of this browser, so a lock or unlock in one tab shows in the others.
  $effect(() => {
    if (!session.authenticated) return;
    const onStorage = (e) => {
      const action = crossTabLockAction(e.key, e.newValue, {
        canLock: isDesktopShellActive && desktopLockAvailable,
        locked: desktopLocked,
        signedOut: connection.signedOut,
      });
      if (action === 'lock') showDesktopLock();
      else if (action === 'resume') resumeIfSignedIn();
    };
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  });

  // Tell the other tabs that the owner is here or watching something, so their idle lock waits.
  $effect(() => {
    if (!isOwner || !desktopLockAvailable) return;
    const store = sharedStore();
    if (!store) return;
    let lastWrite = 0;
    const useAction = () => tabUseAction(store, Date.now(), {
      ready: session.profileLoaded && (!isDesktopShellActive || Boolean(desktopMod)),
      locked: desktopLocked,
      guarded: isDesktopShellActive,
      playing: hasActivePlayback,
      limitMs: Number(desktopPrefs.inactivity_lock_min ?? 5) * 60 * 1000,
    });
    const lockIfOverdue = () => {
      if (useAction() === 'lock') lockDesktopScreen(false);
    };
    const mark = () => {
      const action = useAction();
      if (action === 'lock') lockDesktopScreen(false);
      else if (action === 'record') lastWrite = noteTabActivity(store, Date.now(), lastWrite);
    };
    const beat = setInterval(() => {
      if (hasActivePlayback()) mark();
      else lockIfOverdue();
    }, 20000);
    const onVisible = () => {
      if (!document.hidden) lockIfOverdue();
    };
    const evs = ['mousemove', 'keydown', 'pointerdown', 'wheel'];
    evs.forEach((ev) => window.addEventListener(ev, mark, { passive: true }));
    document.addEventListener('visibilitychange', onVisible);
    // Untracked: a settings refresh must not count as use.
    untrack(mark);
    return () => {
      clearInterval(beat);
      document.removeEventListener('visibilitychange', onVisible);
      evs.forEach((ev) => window.removeEventListener(ev, mark));
    };
  });

  $effect(() => {
    if (!isDesktopShellActive || desktopLocked || !desktopLockAvailable) return;
    const mins = Number(desktopPrefs.inactivity_lock_min ?? 5);
    if (!Number.isFinite(mins) || mins <= 0) return;
    const limitMs = mins * 60 * 1000;
    // Until the desktop module is here, the limit above is only the default.
    if (desktopMod && idleLockOverdue(sharedStore(), Date.now(), limitMs) && !hasActivePlayback()) {
      lockDesktopScreen(false);
      return;
    }
    let timer = null;
    const schedule = (ms) => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(onIdle, ms);
    };
    const onIdle = () => {
      if (hasActivePlayback()) {
        schedule(limitMs);
        return;
      }
      const wait = idleLockWaitMs(sharedStore(), Date.now(), limitMs);
      if (wait > 0) {
        schedule(Math.max(wait, 1000));
        return;
      }
      lockDesktopScreen(false);
    };
    const arm = () => schedule(limitMs);
    const evs = ['mousemove', 'keydown', 'pointerdown', 'wheel'];
    evs.forEach((ev) => window.addEventListener(ev, arm, { passive: true }));
    arm();
    return () => {
      if (timer) clearTimeout(timer);
      evs.forEach((ev) => window.removeEventListener(ev, arm));
    };
  });

  // Global ⌘K / Ctrl+K command palette (Classic + Desktop) and Desktop Mode shortcuts (Alt+H, Alt+\, Alt+1..6).
  let classicCommandOpen = $state(false);
  let updateStatus = $state(null);
  let updateModalOpen = $state(false);
  let supportBundleOpen = $state(false);

  $effect(() => {
    if (!session.authenticated || session.setupRequired || !isOwner) {
      updateStatus = null;
      return;
    }
    let alive = true;
    fetch('/api/v1/system/update-status')
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => { if (alive && d) updateStatus = d; })
      .catch(() => {});
    return () => { alive = false; };
  });

  $effect(() => {
    if (!session.authenticated || session.setupRequired || (desktopLocked && isOwner && desktopLockAvailable)) return;
    const onKey = (e) => {
      const tgt = e.target instanceof Element ? e.target : null;
      const inBrowserCanvas = Boolean(tgt?.closest('.dbw-stage'));
      const inEditable = Boolean(tgt?.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"]'));
      if ((e.metaKey || e.ctrlKey) && (e.code === 'KeyK' || e.key.toLowerCase() === 'k')) {
        if (inBrowserCanvas || inEditable) return;
        e.preventDefault();
        if (isDesktopShellActive) desktopLauncherOpen = !desktopLauncherOpen;
        else classicCommandOpen = !classicCommandOpen;
        return;
      }
      if (!isDesktopShellActive || desktopLocked) return;
      if (e.key === 'Escape' && desktopSwitchModalOpen && !e.defaultPrevented) {
        e.preventDefault();
        desktopSwitchModalOpen = false;
        return;
      }
      if (e.altKey && !e.metaKey && !e.ctrlKey) {
        if (inBrowserCanvas || inEditable) return;
        if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
        if (e.code === 'KeyH') {
          e.preventDefault();
          if (setDesktopSplit('')) navigate('home');
        } else if (e.code === 'Backslash') {
          e.preventDefault();
          if (desktopSplitRoute) {
            setDesktopSplit('');
          } else {
            openDesktopSplit(route === 'media-queue' ? 'requests-discover' : 'media-queue');
          }
        } else if (/^Digit[1-6]$/.test(e.code)) {
          const idx = Number(e.code.slice(5)) - 1;
          if (desktopApps[idx]) {
            e.preventDefault();
            navigate(desktopApps[idx].route);
          }
        }
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  });

  // Owners must connect an indexer and a download client (or Radarr/Sonarr) before Request / + Library work.
  const smartHuntSummary = $derived.by(() => {
    const p = discovery.smartPrefs;
    if (!p) return '';
    const parts = [];
    if (p.item_count && p.item_count !== 24) parts.push(`${p.item_count} titles`);
    if (p.random_depth && p.random_depth !== 'off') parts.push(p.random_depth === 'wild' ? 'Wild mix' : p.random_depth === 'light' ? 'Light mix' : 'Randomized');
    else if (p.randomize !== false) parts.push('Randomized');
    if (Array.isArray(p.countries) && p.countries.length > 0) parts.push(p.countries.slice(0, 3).join('/'));
    if (Array.isArray(p.genres) && p.genres.length > 0) parts.push(`${p.genres.length} genre${p.genres.length === 1 ? '' : 's'}`);
    if (p.min_rating > 0) parts.push(`★${p.min_rating}+`);
    if (p.min_year > 0 || p.max_year > 0) parts.push(`${p.min_year || '…'}–${p.max_year || 'Now'}`);
    else if (p.era) parts.push(p.era);
    return parts.join(' · ');
  });

  const setupAction = $derived(setupActionFor({
    role: user?.role, profile: workspaceProfile, externalApps: data.externalApps,
    indexers: data.indexers, downloadClients: data.downloadClients, summary: data.summary,
  }));
  let mobileConfigPillDismissed = $state(
    typeof sessionStorage !== 'undefined' && sessionStorage.getItem('vibarr_hide_mob_cfg_pill') === '1'
  );
  const showMobileConfigPill = $derived(
    ui.isMobileViewport && isOwner && DESKTOP_CONFIG_ROUTES.has(route) && !mobileConfigPillDismissed
  );
  function dismissMobileConfigPill() {
    mobileConfigPillDismissed = true;
    try { sessionStorage.setItem('vibarr_hide_mob_cfg_pill', '1'); } catch {}
  }
  const REQUESTS_APP_ROUTES = new Set([
    'requests-discover', 'requests-smarthunt', 'requests-smarthunt-config', 'requests-movies', 'requests-tv',
    'requests-queue', 'requests-personal-blacklist', 'requests-global-blacklist', 'requests-options',
  ]);
  const isDownloadsApp = $derived(route === 'media-queue' || route === 'media-blocklist' || route === 'media-logs');
  const isRequestsApp = $derived(REQUESTS_APP_ROUTES.has(route));
  const isAppWorkspace = $derived(isDownloadsApp || isRequestsApp || route === 'media-player' || route === 'media-iptv' || route === 'convert-queue' || route === 'convert-gpus');
  // Full-screen apps draw their own side menu; on phones the Menu tab opens that menu instead of the main one.
  const hasAppMenu = $derived(isAppWorkspace);
  const mobileEverydayNav = $derived(ui.isMobileViewport && isOwner && !ui.mobileShowDesktopAdmin);
  const activeDownloadStates = new Set(['queued', 'grabbed', 'downloading', 'completed', 'stable', 'unpacking', 'unpacked', 'importing']);
  const activeDownloadCount = $derived(
    data.summary?.ops?.active_downloads ?? data.downloadQueue.filter((d) => activeDownloadStates.has(d.state)).length
  );
  const pendingRequests = $derived(data.mediaRequests.filter((r) => r.status === 'pending').length);
  // Same figure as Home and Downloads: the fullest of the config, staging and media volumes.
  const headerFreeGb = $derived(data.summary?.ops?.storage?.free_gb ?? data.doctor?.free_disk_gb ?? null);
  const userInitial = $derived((user?.username || 'V').slice(0, 1).toUpperCase());
  const cats = $derived(router.categories);
  const appLinks = $derived(appSettingsLinks(workspaceProfile));
  const catActive = (list) => isCategoryActive(list, route);
  const libraryCount = $derived(data.summary?.library
    ? (data.summary.library.movies || 0) + (data.summary.library.series || 0)
    : library.moviesTotal + library.tvTotal);

  // Supporter portal, onboarding guide, and household quick-switch modal state
  let supporterOpen = $state(false);
  let supporterInfo = $state(null);
  let welcomeOpen = $state(false);
  let householdSwitcherOpen = $state(false);
  let householdEnrolled = $state(false);

  async function refreshSupporterAndHousehold() {
    if (!session.authenticated || session.setupRequired) return;
    fetch('/api/v1/supporter/public', { cache: 'no-store' })
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (d && typeof d === 'object') {
          supporterInfo = d.supporter && typeof d.supporter === 'object' ? { ...d, ...d.supporter } : d;
        }
      })
      .catch(() => {});
    fetch('/api/v1/auth/household/profiles', { cache: 'no-store' })
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (d && typeof d === 'object') householdEnrolled = Boolean(d.enrolled);
      })
      .catch(() => {});
  }

  function maybeOpenWelcomeGuide(uname) {
    const clean = String(uname || '').trim();
    if (!clean) return;
    try {
      const pending = window.localStorage?.getItem('vibarr_pending_welcome_user') || '';
      const welcomed = window.localStorage?.getItem(`vibarr_welcomed_${clean}`) || '';
      if (pending === clean && !welcomed) {
        window.localStorage?.setItem(`vibarr_welcomed_${clean}`, '1');
        window.localStorage?.removeItem('vibarr_pending_welcome_user');
        welcomeOpen = true;
      }
    } catch {}
  }

  $effect(() => {
    if (!session.authenticated || session.setupRequired) return;
    refreshSupporterAndHousehold();
    if (user?.username) {
      maybeOpenWelcomeGuide(user.username);
    }
  });

  const expiryBanner = $derived.by(() => {
    if (!session.authenticated || !user || user.role === 'owner') return null;
    if (user.in_grace === true) {
      let detail = t('Your account is in its renewal grace period.');
      const endRaw = user.grace_ends_at || user.grace_until || '';
      if (endRaw) {
        const endMs = new Date(endRaw).getTime();
        if (!Number.isNaN(endMs)) {
          const hrs = Math.max(1, Math.ceil((endMs - Date.now()) / 3600000));
          detail = hrs >= 24
            ? `${t('Grace period active —')} ${Math.ceil(hrs / 24)}d ${t('left before access pauses.')}`
            : `${t('Grace period active —')} ${hrs}h ${t('left before access pauses.')}`;
        }
      }
      return { inGrace: true, text: detail };
    }
    if (user.expires_at) {
      const expMs = new Date(user.expires_at).getTime();
      if (!Number.isNaN(expMs)) {
        const diffMs = expMs - Date.now();
        const sevenDaysMs = 7 * 86400 * 1000;
        if (diffMs <= sevenDaysMs) {
          if (diffMs <= 0) {
            return { inGrace: true, text: t('Your account access window has ended — renew now to keep uninterrupted access.') };
          }
          const days = Math.max(1, Math.ceil(diffMs / 86400000));
          return {
            inGrace: false,
            text: `${t('Account access expires in')} ${days} ${days === 1 ? t('day') : t('days')} (${String(user.expires_at).slice(0, 10)}).`,
          };
        }
      }
    }
    return null;
  });

  async function handleSignedIn({ recoveredWithKey = false } = {}) {
    clearDesktopLockKey();
    noteUseNow();
    await refreshAuth();
    refreshSupporterAndHousehold();
    if (recoveredWithKey) {
      ui.notice = t('Signed in with your one-time recovery key. Two-factor authentication has been turned off — re-enable it under System → 2FA & Privacy.');
    }
  }

  onMount(() => {
    const unbindWindow = ui.bindWindow();
    const stopTranslating = observeDomTranslation();
    const stopShell = startShell();
    const onSupporterRefresh = () => refreshSupporterAndHousehold();
    window.addEventListener('vibarr:mini-player', miniPlayer.handleEvent);
    window.addEventListener('vibarr:supporter-updated', onSupporterRefresh);
    window.addEventListener('vibarr:household-updated', onSupporterRefresh);
    return () => {
      clearTimeout(lockLogoutTimer);
      window.removeEventListener('vibarr:mini-player', miniPlayer.handleEvent);
      window.removeEventListener('vibarr:supporter-updated', onSupporterRefresh);
      window.removeEventListener('vibarr:household-updated', onSupporterRefresh);
      unbindWindow();
      stopTranslating();
      stopShell();
    };
  });

  // Skip link: jump past the menus to the page (inside an app, past its side menu too) without touching the hash route.
  function skipToContent(e) {
    e.preventDefault();
    const target = /** @type {HTMLElement | null} */ (document.querySelector('#main-content .as-main') || document.getElementById('main-content'));
    target?.focus();
  }

  async function toggleMobileMenu() {
    ui.mobileMenuOpen = !ui.mobileMenuOpen;
    if (!ui.mobileMenuOpen) return;
    await tick();
    /** @type {HTMLElement | null} */ (document.querySelector(hasAppMenu ? '.as-menu button' : '.sidebar .sb-nav button'))?.focus();
  }
</script>

{#snippet nav({ to, icon: Icon, label, cls = 'nav-sub', size = 14, active = undefined, count = undefined, badge = 0, badgeCls = 'sub-badge' })}
  {@const on = active ?? route === to}
  <button type="button" class={cls} class:active={on} aria-current={on ? 'page' : undefined} onclick={() => navigate(to)}>
    <span class="ic-wrap"><Icon {size} /></span><span>{label}</span>
    {#if count !== undefined}<span class="sub-cnt tnum">{count}</span>{/if}
    {#if badge > 0}<span class="{badgeCls} tnum">{badge}</span>{/if}
  </button>
{/snippet}

{#snippet groupHeader({ id, to, icon: Icon, label, badge = 0, badgeCls = 'sub-badge', opensApp = false })}
  {#if opensApp && !ui.isDrawerViewport}
    <!-- Opens a full-screen app with its own tabs, so on wide screens it is a plain link, not an expandable group -->
    <button type="button" class="nav-group-hdr" onclick={() => navigate(to)}>
      <span class="ic-wrap"><Icon size={15} /></span>
      <span class="hdr-label">{label}</span>
      {#if badge > 0}<span class="{badgeCls} tnum">{badge}</span>{/if}
    </button>
  {:else}
    <button type="button" class="nav-group-hdr" class:expanded={router.openGroup === id} aria-expanded={router.openGroup === id} onclick={() => router.toggleGroup(id, to)}>
      <span class="ic-wrap"><Icon size={15} /></span>
      <span class="hdr-label">{label}</span>
      {#if badge > 0}<span class="{badgeCls} tnum">{badge}</span>{/if}
      <ChevronRight size={13} class="chev" />
    </button>
  {/if}
{/snippet}

{#snippet tab(to, Icon, label, active, badge = 0)}
  <button type="button" class:active={active && !ui.mobileMenuOpen} aria-current={active && !ui.mobileMenuOpen ? 'page' : undefined} onclick={() => navigate(to)}>
    <Icon size={18} /><span>{label}</span>
    {#if badge > 0}<em class="m-badge">{badge}</em>{/if}
  </button>
{/snippet}

{#snippet lazyFallback(key)}
  {#if lazyViewErrors[key]}
    <div class="v-card lazy-err-card" role="alert">
      <strong>{t('Could not load this view')}</strong>
      <p>{t('A newer version of Vibarr may have been deployed. Retry or reload the page.')}</p>
      <div class="lazy-err-acts">
        <button type="button" class="v-btn sm-b" onclick={() => ensureLazyView(key)}>{t('Retry')}</button>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => window.location.reload()}>{t('Reload Page')}</button>
      </div>
    </div>
  {/if}
{/snippet}

{#snippet routeContent(r, onSubNav = null)}
  {#if r === 'home'}
    <HomeView
      summary={data.summary}
      {workspaceProfile}
      {isOwner}
      canStreamOnDemand={isOwner || Boolean(user?.can_stream_ondemand)}
      {setupAction}
      movies={library.movies.items} tvSeries={library.tv.items} indexers={data.indexers} downloadClients={data.downloadClients}
      downloadQueue={data.downloadQueue} hooks={data.hooks} ledger={data.ledger} doctor={data.doctor}
      optimizerInfo={data.optimizerInfo} profiles={data.profiles} externalApps={data.externalApps}
      smartHunt={discovery.smartHunt} smartLoading={discovery.loading} smartShuffling={discovery.smartShuffling} smartSummary={smartHuntSummary} continueWatching={discovery.continueWatching}
      showSmartHunt={session.showSmartHuntHome}
      requestedKeys={discovery.requestedKeys}
      onNav={navigate}
      onQuickAdd={discovery.quickAdd}
      onQuickRequest={discovery.quickRequest}
      onQuickBlacklist={discovery.addBlacklist}
      onInspect={(it) => (discovery.inspectItem = it)}
      onShuffleSmartHunt={() => discovery.refreshSmartHunt(true)}
      onConfigureSmartHunt={() => navigate('requests-smarthunt-config')}
      onResumeWatching={(it) => workspaceProfile.module_web_player && navigate('media-player', { path: it.rel_path, ...(it.root_id ? { root_id: it.root_id } : {}), t: String(Math.floor(it.position_s || 0)) })}
      onRemoveWatching={discovery.removeContinueWatching}
      onSyncUnsynced={data.syncUnsyncedTV}
    />
  {:else if REQUESTS_APP_ROUTES.has(r)}
    {@const reqNav = (dest) => (onSubNav ? onSubNav(dest) : navigate(dest))}
    <AppShell
      name={t('Requests')}
      icon={Compass}
      accent="56, 189, 248"
      menu={requestsMenu({
        isOwner,
        requestsForMembers: Boolean(workspaceProfile.requests_for_members),
        mediaScope: workspaceProfile.media_scope || 'both',
        pendingRequests,
      })}
      active={r}
      title={r === 'requests-smarthunt-config' && !isOwner ? t('Smart Hunt') : ''}
      onSelect={reqNav}
      onBack={() => navigate('home')}
    >
      <div class="rq-body">
        {#if r === 'requests-discover' || r === 'requests-smarthunt' || r === 'requests-movies' || r === 'requests-tv'}
          <DiscoverView
            mode={r === 'requests-movies' ? 'movies' : r === 'requests-tv' ? 'tv' : r === 'requests-smarthunt' ? 'smart' : 'discover'}
            mediaScope={workspaceProfile.media_scope || 'both'}
            canAdd={isOwner}
            {setupAction}
            onSetup={(dest) => navigate(dest)}
            smartHunt={discovery.smartHunt} smartSummary={smartHuntSummary} trending={discovery.trending} popularMovies={discovery.popularMovies}
            popularTV={discovery.popularTV} loading={discovery.loading}
            requestedKeys={discovery.requestedKeys}
            discoveryError={discovery.error}
            onRetry={discovery.load}
            onBack={() => navigate('home')}
            onConfigureSmartHunt={() => reqNav('requests-smarthunt-config')}
            onQuickAdd={discovery.quickAdd}
            onQuickRequest={discovery.quickRequest}
            onQuickBlacklist={discovery.addBlacklist}
            onInspect={(it) => (discovery.inspectItem = it)}
          />
        {:else if r === 'requests-smarthunt-config'}
          <SmartHuntSettingsView
            mediaScope={workspaceProfile.media_scope || 'both'}
            onBack={() => reqNav('requests-smarthunt')}
            onSaved={async (p) => { discovery.smartPrefs = p; await discovery.refreshSmartHunt(true); }}
            onInspect={(it) => (discovery.inspectItem = it)}
            onNotice={setNotice}
          />
        {:else if r === 'requests-personal-blacklist' || r === 'requests-global-blacklist'}
          <BlacklistView
            scope={r === 'requests-personal-blacklist' ? 'personal' : 'global'}
            items={data.blacklistItems}
            onBack={() => reqNav('requests-discover')}
            onRefresh={async () => { await Promise.all([refreshAllData(), discovery.load()]); }}
            onNotice={setNotice}
          />
        {:else if r === 'requests-options'}
          <RequestOptionsView
            profiles={data.profiles}
            requestsForMembers={workspaceProfile.requests_for_members}
            onToggleMemberRequests={applySettings}
            onBack={() => reqNav('requests-discover')}
            onOpenBlacklist={() => reqNav('requests-global-blacklist')}
            onNotice={setNotice}
          />
        {:else if r === 'requests-queue'}
          {@const ActivityComp = lazyViews.activity}
          {#if ActivityComp}
            <ActivityComp
              downloadQueue={data.downloadQueue}
              mediaRequests={data.mediaRequests}
              liveEvents={liveEvents.items}
              downloadClients={data.downloadClients}
              {workspaceProfile}
              {isOwner}
              queuedJobs={data.summary?.queued_jobs ?? 0}
              section="requests"
              initialTab="requests"
              onBack={() => navigate('home')}
              onOpenGeneral={() => navigate('system-general')}
              onSettingsPatched={applySettings}
              onRefresh={refreshAllData}
              onPlayPath={(p, rootId = '') => openPlayer(p, rootId)}
              onWatchTitle={(mt, tid) => navigate('media-player', { title_id: String(tid), media_type: mt })}
              onNotice={setNotice}
            />
          {:else}
            {@render lazyFallback('activity')}
          {/if}
        {/if}
      </div>
    </AppShell>
  {:else if r === 'requests-users'}
    <UsersView deliveryMode={workspaceProfile.delivery_mode || 'both'} onBack={() => navigate('home')} onNotice={setNotice} />
  {:else if r === 'requests-notifications'}
    <NotificationsView onBack={() => navigate('home')} onNotice={setNotice} />
  {:else if r === 'config-folders'}
    <RootFoldersView
      {workspaceProfile}
      downloadClients={data.downloadClients}
      onBack={() => navigate('home')}
      onOpenImport={() => navigate('media-import')}
      onNotice={setNotice}
    />
  {:else if r === 'media-queue' || r === 'media-blocklist' || r === 'media-logs'}
    {@const ActivityComp = lazyViews.activity}
    {#if ActivityComp}
      <ActivityComp
        downloadQueue={data.downloadQueue}
        mediaRequests={data.mediaRequests}
        liveEvents={liveEvents.items}
        downloadClients={data.downloadClients}
        {workspaceProfile}
        {isOwner}
        queuedJobs={data.summary?.queued_jobs ?? 0}
        section="activity"
        initialTab={r === 'media-queue'
          ? (router.params.tab === 'settings' ? (router.params.sub === 'vpn' ? 'settings-vpn' : 'settings') : 'downloads')
          : r === 'media-blocklist' ? 'blocklist' : 'events'}
        onBack={() => navigate('home')}
        onOpenGeneral={() => navigate('system-general')}
        onSettingsPatched={applySettings}
        onRefresh={refreshAllData}
        onPlayPath={(p, rootId = '') => openPlayer(p, rootId)}
        onNotice={setNotice}
      />
    {:else}
      {@render lazyFallback('activity')}
    {/if}
  {:else if r === 'media-collection' || r === 'media-tv'}
    <LibraryView
      {library}
      profiles={data.profiles}
      {isOwner}
      playerEnabled={workspaceProfile.module_web_player}
      mediaScope={workspaceProfile.media_scope || 'both'}
      deliveryMode={workspaceProfile.delivery_mode || 'both'}
      canStreamOnDemand={isOwner || Boolean(user?.can_stream_ondemand)}
      initialTab={workspaceProfile.media_scope === 'tv' || r === 'media-tv' ? 'tv' : 'movies'}
      onRefresh={refreshAllData}
      onNotice={setNotice}
      onPlayPath={(p, rootId = '') => openPlayer(p, rootId)}
      onOpenMigration={() => navigate('config-migration')}
      onOpenVPN={() => navigate('config-vpn')}
      onOpenIndexers={() => navigate('config-indexers')}
      onOpenClients={() => navigate('config-clients')}
    />
  {:else if r === 'media-events'}
    <SportsEventsView
      {user} indexers={data.indexers} profiles={data.profiles}
      onBack={() => navigate('media-collection')}
      onOpenIndexers={() => navigate('config-indexers')}
      onRefresh={refreshAllData}
      onNotice={setNotice}
    />
  {:else if r === 'media-channels'}
    <CreatorChannelsView {user} onBack={() => navigate('media-collection')} onRefresh={refreshAllData} onNotice={setNotice} />
  {:else if r === 'media-import'}
    <ImportMediaView
      onBack={() => navigate('media-collection')}
      onOpenRoots={() => navigate('config-folders')}
      onRefresh={refreshAllData}
      onNotice={setNotice}
    />
  {:else if r === 'media-player'}
    {@const PlayerComp = lazyViews.player}
    {#if PlayerComp}
      <PlayerComp
        allowDevices={user?.role !== 'kid'}
        autoFullscreen={workspaceProfile.player_auto_fullscreen !== false}
        convertEnabled={workspaceProfile.module_media_convert}
        initialPath={router.params.path || ''}
        initialRootId={router.params.root_id || ''}
        initialTime={Number(router.params.t) || 0}
        initialLiveChannel={router.params.live === '1'}
        initialTitleId={Number(router.params.title_id) || 0}
        initialEpisodeId={Number(router.params.episode_id) || 0}
        initialMediaType={router.params.media_type || ''}
        initialTab={router.params.tab || ''}
        {isOwner}
        onBack={() => navigate('home')}
        onOpenRoots={() => navigate('config-folders')}
        onOpenConvert={() => navigate('convert-queue')}
        onOpenDiscover={() => navigate('requests-discover')}
        onSettingsPatched={applySettings}
        onProgressSaved={discovery.loadContinueWatching}
        onNotice={setNotice}
      />
    {:else}
      {@render lazyFallback('player')}
    {/if}
  {:else if r === 'media-iptv'}
    {@const IptvComp = lazyViews.iptv}
    {#if IptvComp}
      <IptvComp
        {isOwner}
        initialTab={router.params.tab || ''}
        onBack={() => navigate('home')}
        onSettingsPatched={applySettings}
        onNotice={setNotice}
      />
    {:else}
      {@render lazyFallback('iptv')}
    {/if}
  {:else if r === 'media-calendar'}
    <CalendarView
      {user}
      onBack={() => navigate('media-collection')}
      onOpenSeries={() => navigate('media-tv')}
      onOpenEvents={() => navigate('media-events')}
      onOpenVPN={() => navigate('config-vpn')}
      onOpenIndexers={() => navigate('config-indexers')}
      onOpenClients={() => navigate('config-clients')}
      onSyncUnsynced={data.syncUnsyncedTV}
      onNotice={setNotice}
    />
  {:else if r === 'config-profiles' || r === 'convert-queue' || r === 'convert-gpus' || r === 'system-doctor'}
    {@const ToolsComp = lazyViews.tools}
    {#if ToolsComp}
      <ToolsComp
        {user} profiles={data.profiles} optimizerInfo={data.optimizerInfo} doctor={data.doctor}
        initialTab={r === 'convert-queue' ? (router.params.tab === 'settings' ? 'settings' : 'media') : r === 'convert-gpus' ? 'gpus' : r === 'system-doctor' ? 'doctor' : 'simulator'}
        onNavigate={navigate}
        onReloadDoctor={data.reloadDoctor}
        onProfilesChanged={refreshAllData}
        onNotice={setNotice}
      />
    {:else}
      {@render lazyFallback('tools')}
    {/if}
  {:else if r === 'guard-stalled' || r === 'guard-malware' || r === 'guard-seeding'}
    <QueueGuardView
      initialTab={r === 'guard-malware' ? 'malware' : r === 'guard-seeding' ? 'seeding' : 'stalled'}
      torrentsEnabled={workspaceProfile.torrents_enabled}
      usenetEnabled={workspaceProfile.usenet_enabled}
      onBack={() => navigate('home')}
      onNotice={setNotice}
    />
  {:else if r === 'system-scheduling' || r === 'guard-storage'}
    <SchedulingView
      initialTab={r === 'guard-storage' ? 'cleanup' : 'schedules'}
      {workspaceProfile}
      onBack={() => navigate(r === 'guard-storage' ? 'home' : 'system-general')}
      onNotice={setNotice}
    />
  {:else if r === 'media-history'}
    <HistoryView onBack={() => navigate('system-doctor')} onNotice={setNotice} />
  {:else if r === 'system-logs'}
    {@const LogsComp = lazyViews.logs}
    {#if LogsComp}
      <LogsComp onBack={() => navigate('system-general')} onNotice={setNotice} />
    {:else}
      {@render lazyFallback('logs')}
    {/if}
  {:else if r === 'system-backups'}
    {@const BackupsComp = lazyViews.backups}
    {#if BackupsComp}
      <BackupsComp onBack={() => navigate('system-general')} onNotice={setNotice} />
    {:else}
      {@render lazyFallback('backups')}
    {/if}
  {:else}
    {@const SettingsComp = lazyViews.settings}
    {#if SettingsComp}
      <SettingsComp
        indexers={data.indexers} profiles={data.profiles} ledger={data.ledger}
        {isOwner}
        initialTab={
          r === 'config-indexers' ? 'indexers'
          : r === 'system-mcp' ? 'mcp'
          : r === 'config-migration' ? 'migration'
          : r === 'system-security' ? 'security'
          : 'general'
        }
        onBack={() => navigate('home')}
        onRefresh={refreshAllData}
        onSettingsChanged={applySettings}
        onNotice={setNotice}
      />
    {:else}
      {@render lazyFallback('settings')}
    {/if}
  {/if}
{/snippet}

{#if router.joinInviteCode}
  <JoinInviteView
    code={router.joinInviteCode}
    currentUser={session.authenticated ? user : null}
    onJoined={async (joinedName) => {
      router.joinInviteCode = '';
      await refreshAuth();
      maybeOpenWelcomeGuide(joinedName || session.user?.username);
    }}
    onBackToLogin={() => { router.joinInviteCode = ''; window.location.hash = '#home'; }}
  />
{:else if session.loading}
  <div class="auth-page"><RotatingBackdrop /><div class="login-glass"><p style="margin:0; text-align:center;">{t('Initializing Vibarr…')}</p></div></div>
{:else if session.setupRequired || session.setupResumeStep}
  {@const SetupComp = lazyViews.setup}
  {#if SetupComp}
    <SetupComp
      resumeStep={session.setupResumeStep}
      setupTokenRequired={session.setupTokenRequired}
      linkedSetupToken={session.linkedSetupToken}
      desktopDisabledByEnv={session.desktopDisabledByEnv}
      onComplete={(saved) => { noteUseNow(); return enterAfterSetup(saved); }}
    />
  {:else}
    <div class="auth-page">
      <RotatingBackdrop />
      <div class="login-glass">
        {#if lazyViewErrors.setup}
          {@render lazyFallback('setup')}
        {:else}
          <p style="margin:0; text-align:center;">{t('Initializing Vibarr…')}</p>
        {/if}
      </div>
    </div>
  {/if}
{:else if !session.authenticated || session.forceLoginScreen}
  <LoginView
    devResetEnabled={session.devResetEnabled}
    onSignedIn={handleSignedIn}
    onNotice={setNotice}
  />
{:else if lockActive && !lockOverPages}
  <DesktopLockScreen
    username={user?.username || 'admin'}
    onUnlock={unlockDesktop}
    onSignOut={signOutFromLock}
  />
{:else if isDesktopShellActive && desktopMod}
  {@const DesktopTopBar = desktopMod.DesktopTopBar}
  {@const DesktopDock = desktopMod.DesktopDock}
  {@const DesktopHome = desktopMod.DesktopHome}
  {@const DesktopWindow = desktopMod.DesktopWindow}
  {@const DesktopAppDrawer = desktopMod.DesktopAppDrawer}
  {@const DesktopBrowserWindow = desktopMod.DesktopBrowserWindow}
  {@const DesktopSystemSettingsModal = desktopMod.DesktopSystemSettingsModal}
  {@const DesktopCommandPalette = desktopMod.DesktopCommandPalette}
  {#snippet desktopSettingsTabs(activeRoute, onSelect)}
    {@const tabs = router.settingsTabsFor(activeRoute)}
    {#if tabs.length > 1}
      <nav class="settings-subtabs" aria-label={t('Settings sections')}>
        {#each tabs as st (st.route)}
          {@const active = st.route === activeRoute || (st.match && st.match.includes(activeRoute))}
          <button type="button" class="settings-subtab" class:active aria-current={active ? 'page' : undefined} onclick={() => onSelect(st.route)}>
            <st.icon size={14} />
            <span>{t(st.label)}</span>
          </button>
        {/each}
      </nav>
    {/if}
  {/snippet}
  <div class="dt-shell" inert={desktopLocked && isOwner ? true : undefined} style:display={lockOverPages ? 'none' : undefined}>
    <a class="skip-link" href="#main-content" onclick={skipToContent}>{t('Skip to content')}</a>
    <!-- Persistent Ambient Wallpaper behind Desktop Home and all floating OS windows -->
    <div class="dt-shell-wall" aria-hidden="true">
      {#if desktopPrefs.wallpaper_mode === 'custom' && desktopCustomWallpaper}
        <div class="dt-shell-wall-img" style="background-image: url('{desktopCustomWallpaper}'); filter: blur({desktopPrefs.wallpaper_blur ?? 10}px); transform: scale(1.06);"></div>
      {:else if desktopPrefs.wallpaper_mode === 'fanart' && desktopHeroFanart}
        <div class="dt-shell-wall-img" style="background-image: url('{desktopHeroFanart}'); filter: blur({desktopPrefs.wallpaper_blur ?? 10}px); transform: scale(1.06);"></div>
      {:else if desktopPrefs.wallpaper_mode === 'solid'}
        <div class="dt-shell-wall-solid" style="background: {desktopPrefs.wallpaper_color || '#0b1220'};"></div>
      {:else}
        <div class="dt-shell-wall-solid" style="background: {desktopWallpaperCss};"></div>
      {/if}
      <div class="dt-shell-wall-scrim" style="background: rgba(6, 10, 20, {(desktopPrefs.wallpaper_dim ?? 58) / 100});"></div>
    </div>

    <DesktopTopBar
      activeTitle={route === 'home' ? 'Desktop' : (ROUTE_TITLES[route] || 'Vibarr')}
      {route}
      splitRoute={desktopSplitRoute}
      {activeDownloadCount}
      downloadQueue={data.downloadQueue}
      {pendingRequests}
      liveEvents={liveEvents.items}
      drivesOverview={desktopDrives}
      systemPulse={desktopPulse}
      vpnStatus={desktopVpnStatus}
      doctor={data.doctor}
      {user}
      prefs={desktopPrefs}
      lockAvailable={desktopLockAvailable}
      splitCandidates={desktopSplitCandidates}
      updateStatus={isOwner ? updateStatus : null}
      onOpenUpdate={() => (updateModalOpen = true)}
      onOpenSupportBundle={isOwner ? () => (supportBundleOpen = true) : null}
      onOpenLauncher={() => (desktopLauncherOpen = true)}
      onNavigate={(dest) => { if (dest === 'home' && !setDesktopSplit('')) return; desktopTopFocus = 'app'; navigate(dest); }}
      onSetSplit={(sr) => openDesktopSplit(sr)}
      onSwapSplit={() => {
        if (!desktopSplitRoute) return;
        const prev = route;
        const next = desktopSplitRoute;
        if (setDesktopSplit(prev === 'home' ? '' : prev)) navigate(next);
      }}
      onApplySnap={(sp) => {
        if (setDesktopSplit(sp.right)) navigate(sp.left);
      }}
      onOpenCustomizer={(tName = 'appearance') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
      onUpdatePrefs={(nextPrefs) => { desktopWindowFloating = Boolean(nextPrefs.floating_windows); patchDesktopSetting({ desktop_prefs: nextPrefs }); }}
      onLockScreen={() => lockDesktopScreen(true)}
      onSwitchToClassic={requestSwitchToClassic}
      onOpenAccountSecurity={() => { ui.showAccountSecurity = true; }}
      onSignOut={signOut}
      onRefreshDrives={refreshDesktopDrives}
      onRefreshPulse={refreshDesktopPulse}
    />

    {#if !desktopLocked}
      <div class="dt-banners" bind:clientHeight={dtBannerHeight}>
        <ServerAnnouncementBar {isOwner} authenticated={session.authenticated} onNotice={setNotice} />
      </div>
    {/if}

    {#if ui.notice}
      <div class="toast dt-toast" class:err={ui.noticeIsError} role="status" aria-live="polite">
        <span>{ui.notice}</span>
        <button type="button" aria-label={t('Dismiss message')} onclick={() => (ui.notice = '')}>×</button>
      </div>
    {/if}

    <main class="dt-stage" style:--dt-banner-h="{dtBannerHeight}px" id={MAIN_CONTENT_ID} tabindex="-1" class:is-home={route === 'home' && !desktopSplitRoute} class:is-split={Boolean(desktopSplitRoute)}>
      {#if route === 'home' && !desktopSplitRoute}
        <DesktopHome
          {user}
          prefs={desktopPrefs}
          {workspaceProfile}
          heroFanart={desktopHeroFanart}
          customWallpaper={desktopCustomWallpaper}
          wallpaperCss={desktopWallpaperCss}
          continueWatching={discovery.continueWatching}
          downloadQueue={data.downloadQueue}
          drivesOverview={desktopDrives}
          systemPulse={desktopPulse}
          vpnStatus={desktopVpnStatus}
          pinnedApps={workspaceProfile.desktop_pinned_apps || []}
          externalApps={desktopExternalApps}
          desktopNotes={workspaceProfile.desktop_notes || ''}
          pinnedDisabled={Boolean(workspaceProfile.feature_locks?.disable_pinned_apps)}
          onNavigate={(dest) => { desktopWindowFloating = Boolean(desktopPrefs.floating_windows); desktopTopFocus = 'app'; navigate(dest); }}
          onResumeItem={(it) => workspaceProfile.module_web_player && navigate('media-player', { path: it.rel_path, ...(it.root_id ? { root_id: it.root_id } : {}), t: String(Math.floor(it.position_s || 0)) })}
          onOpenAppDrawer={() => (desktopAppDrawerOpen = true)}
          onOpenBrowser={() => { desktopBrowserOpen = true; desktopTopFocus = 'browser'; }}
          onOpenCustomizer={(tName = 'appearance') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
          onSaveNotes={(txt) => patchDesktopSetting({ desktop_notes: txt })}
          onToggleZen={() => patchDesktopSetting({ desktop_prefs: { ...desktopPrefs, zen_mode: !desktopPrefs.zen_mode } })}
          onLockScreen={() => lockDesktopScreen(true)}
        />
      {:else if desktopSplitRoute}
        <div class="dt-split-grid">
          <section class="dt-pane">
            <header class="dt-pane-bar">
              <div class="dt-pane-dots" aria-hidden="true"><span class="d-r"></span><span class="d-s"></span><span class="d-g"></span></div>
              <strong>{t(ROUTE_TITLES[route] || 'Vibarr')}</strong>
              <button type="button" class="dt-pane-btn" onclick={() => navigate('home')}>{t('Desktop')}</button>
            </header>
            <div class="dt-pane-scroll" data-home-back={isHomeBackRoute(route) ? '1' : undefined}>
              {@render desktopSettingsTabs(route, (dest) => navigate(dest))}
              {@render routeContent(route)}
            </div>
          </section>
          <section class="dt-pane">
            <header class="dt-pane-bar">
              <div class="dt-pane-dots" aria-hidden="true"><span class="d-r"></span><span class="d-s"></span><span class="d-g"></span></div>
              <strong>{t(ROUTE_TITLES[desktopSplitRoute] || 'Vibarr')}</strong>
              <button type="button" class="dt-pane-btn" onclick={() => setDesktopSplit('')} aria-label={t('Close Split')}>×</button>
            </header>
            <div class="dt-pane-scroll" data-home-back={isHomeBackRoute(desktopSplitRoute) ? '1' : undefined}>
              {@render desktopSettingsTabs(desktopSplitRoute, (dest) => { setDesktopSplit(dest); })}
              {@render routeContent(desktopSplitRoute, (dest) => { setDesktopSplit(dest); })}
            </div>
          </section>
        </div>
      {:else}
        <DesktopWindow
          title={ROUTE_TITLES[route] || 'Vibarr'}
          scrollKey={route}
          floating={desktopWindowFloating}
          hideHomeBack={isHomeBackRoute(route)}
          zIndex={desktopTopFocus === 'app' ? 35 : 22}
          onClose={() => { if (setDesktopSplit('')) navigate('home'); }}
          onMinimize={() => { navigate('home'); }}
          onToggleFloat={() => { desktopWindowFloating = !desktopWindowFloating; }}
          onToggleSplit={() => {
            const pick = desktopSplitCandidates.find((c) => c.route !== route);
            if (pick) setDesktopSplit(pick.route);
          }}
          onFocus={() => { desktopTopFocus = 'app'; }}
        >
          {@render desktopSettingsTabs(route, (dest) => navigate(dest))}
          {@render routeContent(route)}
        </DesktopWindow>
      {/if}
    </main>

    <!-- Independent Draggable & Resizable Floating Browser Window for Real Multitasking -->
    <DesktopBrowserWindow
      open={desktopBrowserOpen}
      paused={desktopLocked}
      zIndex={desktopTopFocus === 'browser' ? 45 : 25}
      externalApps={desktopExternalApps}
      pinnedApps={workspaceProfile.desktop_pinned_apps || []}
      onClose={() => { desktopBrowserOpen = false; }}
      onMinimize={() => { desktopBrowserOpen = false; }}
      onFocus={() => { desktopTopFocus = 'browser'; }}
      onOpenBrowserSettings={() => { desktopCustomizerTab = 'browser'; desktopCustomizerOpen = true; }}
      onNotice={setNotice}
    />

    <DesktopDock
      {route}
      splitRoute={desktopSplitRoute}
      {workspaceProfile}
      {activeDownloadCount}
      {pendingRequests}
      autoHide={desktopPrefs.auto_hide_dock}
      browserOpen={desktopBrowserOpen}
      appDrawerOpen={desktopAppDrawerOpen}
      externalApps={desktopExternalApps}
      downloadClients={data.downloadClients || []}
      pinnedApps={workspaceProfile.desktop_pinned_apps || []}
      pinnedAppsDisabled={Boolean(workspaceProfile.feature_locks?.disable_pinned_apps)}
      shortcutRoutes={desktopShortcutRoutes}
      onNavigate={(dest) => { if (dest === 'home' && !setDesktopSplit('')) return; desktopWindowFloating = Boolean(desktopPrefs.floating_windows); desktopTopFocus = 'app'; navigate(dest); }}
      onOpenSplit={(dest) => openDesktopSplit(dest)}
      onOpenAppDrawer={() => { desktopAppDrawerOpen = !desktopAppDrawerOpen; }}
      onOpenBrowser={() => { desktopBrowserOpen = true; desktopTopFocus = 'browser'; }}
      onOpenSettings={(tName = 'appearance') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
      onOpenCustomizer={(tName = 'browser') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
    />

    <DesktopAppDrawer
      open={desktopAppDrawerOpen}
      {workspaceProfile}
      externalApps={desktopExternalApps}
      pinnedApps={workspaceProfile.desktop_pinned_apps || []}
      pinnedDisabled={Boolean(workspaceProfile.feature_locks?.disable_pinned_apps)}
      onClose={() => { desktopAppDrawerOpen = false; }}
      onNavigate={(dest) => { desktopWindowFloating = Boolean(desktopPrefs.floating_windows); desktopTopFocus = 'app'; navigate(dest); }}
      onOpenBrowser={() => { desktopBrowserOpen = true; desktopTopFocus = 'browser'; }}
      onOpenSettings={(tName = 'appearance') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
    />

    <DesktopSystemSettingsModal
      open={desktopCustomizerOpen}
      initialTab={desktopCustomizerTab}
      prefs={desktopPrefs}
      pinnedApps={workspaceProfile.desktop_pinned_apps || []}
      customWallpaper={desktopCustomWallpaper}
      featureLocks={workspaceProfile.feature_locks || {}}
      drivesOverview={desktopDrives}
      lockAvailable={desktopLockAvailable}
      authMode={session.authMode}
      onClose={() => (desktopCustomizerOpen = false)}
      onSavePrefs={(nextPrefs) => { desktopWindowFloating = Boolean(nextPrefs.floating_windows); return patchDesktopSetting({ desktop_prefs: nextPrefs }); }}
      onSavePinnedApps={(nextApps) => patchDesktopSetting({ desktop_pinned_apps: nextApps })}
      onCustomWallpaperChange={(url) => { desktopCustomWallpaper = url; }}
      onLockNow={() => lockDesktopScreen(true)}
      onSwitchToClassic={requestSwitchToClassic}
      onNavigate={(dest) => { desktopTopFocus = 'app'; navigate(dest); }}
      onOpenBrowser={() => { desktopBrowserOpen = true; desktopTopFocus = 'browser'; }}
      onNotice={setNotice}
    />

    <DesktopCommandPalette
      open={desktopLauncherOpen}
      apps={desktopApps}
      externalApps={desktopExternalApps}
      pinnedApps={workspaceProfile.desktop_pinned_apps || []}
      onClose={() => (desktopLauncherOpen = false)}
      onNavigate={(dest) => { desktopTopFocus = 'app'; navigate(dest); }}
      onApplySnap={(sp) => { if (setDesktopSplit(sp.right)) navigate(sp.left); }}
      onOpenCustomizer={(tName = 'appearance') => { desktopCustomizerTab = tName; desktopCustomizerOpen = true; }}
      onLockScreen={() => lockDesktopScreen(true)}
      onSwitchToClassic={requestSwitchToClassic}
    />

    {#if desktopSwitchModalOpen}
      <div class="dt-switch-overlay" use:portal role="dialog" aria-modal="true" aria-label={t('Switch to Classic Interface Mode')}>
        <div class="dt-switch-card">
          <h3>{t('Switch back to Classic Interface Mode?')}</h3>
          <p>{t('You currently have pinned web app shortcuts saved for Desktop Mode. Would you like to keep them or remove them before switching?')}</p>
          <div class="dt-switch-acts">
            <button type="button" class="v-btn-ghost" onclick={() => (desktopSwitchModalOpen = false)}>{t('Cancel')}</button>
            <button type="button" class="v-btn-ghost" onclick={() => switchShellMode('classic', true)}>{t('Remove Shortcuts & Switch')}</button>
            <button type="button" class="v-btn" onclick={() => switchShellMode('classic', false)}>{t('Keep Shortcuts & Switch')}</button>
          </div>
        </div>
      </div>
    {/if}
  </div>

  {#if desktopLocked && isOwner && desktopLockAvailable}
    <DesktopLockScreen
      username={user?.username || 'admin'}
      onUnlock={unlockDesktop}
      onSignOut={signOutFromLock}
    />
  {:else}
    <!-- Shared modals in Desktop Mode (hidden while locked) -->
    <MediaDetailModal
      item={discovery.inspectItem}
      requested={discovery.isRequested(discovery.inspectItem)}
      canAdd={isOwner}
      requestsForMembers={workspaceProfile.requests_for_members}
      {setupAction}
      onSetup={(dest) => { discovery.inspectItem = null; navigate(dest); }}
      onClose={() => (discovery.inspectItem = null)}
      onSelectItem={(hit) => (discovery.inspectItem = hit)}
      onAdd={discovery.quickAdd}
      onRequest={discovery.quickRequest}
      onBlacklist={discovery.addBlacklist}
    />

    {#if ui.showAccountSecurity}
      <AccountSecurityModal {user} onClose={() => (ui.showAccountSecurity = false)} />
    {/if}
  {/if}
{:else}
  <div class="shell" class:app-mode={isAppWorkspace} class:app-menu={hasAppMenu}>
    <a class="skip-link" href="#main-content" onclick={skipToContent}>{t('Skip to content')}</a>
    {#if ui.mobileMenuOpen}
      <button type="button" class="mobile-backdrop" aria-label="Close navigation menu" onclick={() => (ui.mobileMenuOpen = false)}></button>
    {/if}
    <!-- Focus drill-down sidebar (slides in as a drawer on phones; hidden on desktop in App-in-App workspaces) -->
    <aside class="sidebar" class:mobile-open={ui.mobileMenuOpen} class:app-hidden={isAppWorkspace} inert={ui.isDrawerViewport && (!ui.mobileMenuOpen || hasAppMenu)}>
      <div class="sb-brand-row">
        <button type="button" class="sb-brand" onclick={() => navigate('home')}>
          <img class="sb-logo" src="./logo/128.png" alt="" />
          <span class="sb-wordmark">Vibarr</span>
        </button>
        {#if ui.mobileMenuOpen}
          <button type="button" class="sb-mobile-close" aria-label="Close menu" onclick={() => (ui.mobileMenuOpen = false)}>
            <X size={18} />
          </button>
        {/if}
      </div>

      <nav class="sb-nav" class:focused={router.openGroup !== ''} aria-label={t('Main navigation')}>
        {#if !isOwner}
          <!-- Request-only portal for members and child-safe accounts -->
          {@render nav({ to: 'home', icon: Home, label: 'Home', cls: 'nav-row nav-home', size: 15 })}
          {#if !session.hiddenRoutes.has('requests-discover')}
            {@render nav({ to: 'requests-discover', icon: Compass, label: 'Discover', cls: 'nav-row', size: 15 })}
          {/if}
          {#if !session.hiddenRoutes.has('requests-movies')}
            {@render nav({ to: 'requests-movies', icon: Film, label: 'Movies', cls: 'nav-row', size: 15 })}
          {/if}
          {#if !session.hiddenRoutes.has('requests-tv')}
            {@render nav({ to: 'requests-tv', icon: Tv, label: 'TV Shows', cls: 'nav-row', size: 15 })}
          {/if}
          {#if !session.hiddenRoutes.has('requests-queue')}
            {@render nav({ to: 'requests-queue', icon: Inbox, label: 'My Requests', cls: 'nav-row', size: 15, badge: pendingRequests, badgeCls: 'hdr-badge' })}
          {/if}
          {#if !session.hiddenRoutes.has('requests-personal-blacklist')}
            {@render nav({ to: 'requests-personal-blacklist', icon: EyeOff, label: 'Hidden Titles', cls: 'nav-row', size: 15 })}
          {/if}
          {#if workspaceProfile.module_web_player}
            {@render nav({ to: 'media-player', icon: Play, label: t('Watch'), cls: 'nav-row', size: 15 })}
          {/if}
          {#if workspaceProfile.module_iptv}
            {@render nav({ to: 'media-iptv', icon: Tv, label: t('Live TV (IPTV)'), cls: 'nav-row', size: 15 })}
          {/if}
          {@render nav({ to: 'system-security', icon: Lock, label: 'Account & 2FA', cls: 'nav-row', size: 15 })}
        {:else if mobileEverydayNav}
          <!-- Phone owner menu: everyday pages only; server configuration sits behind the switch below -->
          {@render nav({ to: 'home', icon: Home, label: 'Home', cls: 'nav-row nav-home mob-row', size: 15 })}
          {#if workspaceProfile.media_scope !== 'none'}
            {#if workspaceProfile.module_requests}
              {@render nav({ to: 'requests-discover', icon: Compass, label: 'Discover', cls: 'nav-row mob-row', size: 15 })}
              {#if workspaceProfile.requests_for_members}
                {@render nav({ to: 'requests-queue', icon: Inbox, label: 'Requests', cls: 'nav-row mob-row', size: 15, badge: pendingRequests, badgeCls: 'hdr-badge' })}
              {/if}
              {#if workspaceProfile.media_scope !== 'tv'}
                {@render nav({ to: 'requests-movies', icon: Film, label: 'Movies', cls: 'nav-row mob-row', size: 15 })}
              {/if}
              {#if workspaceProfile.media_scope !== 'movies'}
                {@render nav({ to: 'requests-tv', icon: Tv, label: 'TV Shows', cls: 'nav-row mob-row', size: 15 })}
              {/if}
            {:else if workspaceProfile.stack_mode !== 'apps_only'}
              {#if workspaceProfile.media_scope !== 'tv'}
                {@render nav({ to: 'media-collection', icon: Film, label: 'Movies', cls: 'nav-row mob-row', size: 15 })}
              {/if}
              {#if workspaceProfile.media_scope !== 'movies'}
                {@render nav({ to: 'media-tv', icon: Tv, label: 'TV Shows', cls: 'nav-row mob-row', size: 15 })}
              {/if}
            {/if}
          {/if}
          {#if workspaceProfile.module_web_player}
            {@render nav({ to: 'media-player', icon: Play, label: t('Watch'), cls: 'nav-row mob-row', size: 15 })}
          {/if}
          {#if workspaceProfile.module_iptv}
            {@render nav({ to: 'media-iptv', icon: Tv, label: t('Live TV (IPTV)'), cls: 'nav-row mob-row', size: 15 })}
          {/if}
          {#if workspaceProfile.media_scope !== 'none'}
            {@render nav({ to: 'media-queue', icon: Download, label: t('Download Manager'), cls: 'nav-row mob-row', size: 15 })}
            {@render nav({ to: 'media-calendar', icon: Calendar, label: 'Calendar', cls: 'nav-row mob-row', size: 15 })}
          {/if}
        {:else}
        {@render nav({ to: 'home', icon: Home, label: 'Home', cls: 'nav-row nav-home', size: 15 })}

        <!-- 1. REQUESTS -->
        {#if workspaceProfile.media_scope !== 'none' && workspaceProfile.module_requests}
        <div class="nav-group" class:is-open={router.openGroup === 'requests'}>
          {@render groupHeader({
            id: 'requests', to: 'requests-discover', icon: PlusCircle, label: 'Requests', badgeCls: 'hdr-badge', opensApp: true,
            badge: workspaceProfile.requests_for_members && router.openGroup !== 'requests' ? pendingRequests : 0,
          })}
          <div class="nav-children" class:open={router.openGroup === 'requests'} inert={router.openGroup !== 'requests'}>
            <div class="nav-children-inner">
              {@render nav({ to: 'requests-discover', icon: Compass, label: 'Discover' })}
              {#if workspaceProfile.media_scope !== 'movies'}
                {@render nav({ to: 'requests-tv', icon: Tv, label: 'TV Shows' })}
              {/if}
              {#if workspaceProfile.media_scope !== 'tv'}
                {@render nav({ to: 'requests-movies', icon: Film, label: 'Movies' })}
              {/if}
              {#if workspaceProfile.requests_for_members}
                <!-- Personal + household-wide hidden titles for multi-user households -->
                <button type="button" class="nav-sub sub-toggle" class:sub-open={router.openSubGroup === 'blacklist'} aria-expanded={router.openSubGroup === 'blacklist'} onclick={() => router.toggleSubGroup('blacklist')}>
                  <span class="ic-wrap"><EyeOff size={14} /></span><span class="hdr-label">{t('Hidden Titles')}</span>
                  <ChevronRight size={12} class="sub-chev" />
                </button>
                <div class="sub-body" class:open={router.openSubGroup === 'blacklist'} inert={router.openSubGroup !== 'blacklist'}>
                  {@render nav({ to: 'requests-personal-blacklist', icon: UserX, label: 'Personal', cls: 'nav-deep', size: 13 })}
                  {@render nav({ to: 'requests-global-blacklist', icon: Ban, label: 'Global', cls: 'nav-deep', size: 13 })}
                </div>
                <div class="nav-mini-label">USER SUPPORT</div>
                {@render nav({ to: 'requests-queue', icon: Inbox, label: 'Requests', badge: pendingRequests })}
              {:else}
                {@render nav({ to: 'requests-personal-blacklist', icon: EyeOff, label: 'Hidden Titles' })}
              {/if}
            </div>
          </div>
        </div>
        {/if}

        <!-- 2. LIBRARY (hidden when media_scope is 'none' unless Sports/Creators enabled) -->
        {#if workspaceProfile.media_scope !== 'none' || workspaceProfile.module_sports || workspaceProfile.module_creators}
        {#if workspaceProfile.media_scope !== 'none' && workspaceProfile.stack_mode === 'apps_only' && !workspaceProfile.module_sports && !workspaceProfile.module_creators}
          {@render nav({ to: 'media-calendar', icon: Calendar, label: 'Calendar', cls: 'nav-row nav-solo', size: 15 })}
        {:else}
        <div class="nav-group" class:is-open={router.openGroup === 'media'}>
          {@render groupHeader({ id: 'media', to: workspaceProfile.media_scope === 'none' ? (workspaceProfile.module_sports ? 'media-events' : 'media-channels') : workspaceProfile.stack_mode === 'apps_only' ? 'media-calendar' : 'media-collection', icon: Film, label: 'Library' })}
          <div class="nav-children" class:open={router.openGroup === 'media'} inert={router.openGroup !== 'media'}>
            <div class="nav-children-inner">
              {#if workspaceProfile.media_scope !== 'none' && workspaceProfile.stack_mode !== 'apps_only'}
                {@render nav({ to: 'media-collection', icon: FolderOpen, label: workspaceProfile.media_scope === 'movies' ? 'Movies' : workspaceProfile.media_scope === 'tv' ? 'TV Shows' : 'Movies & TV', count: libraryCount })}
              {/if}
              {#if workspaceProfile.module_sports && (user?.role !== 'kid' || (data.summary?.events_count ?? 0) > 0)}
                {@render nav({ to: 'media-events', icon: Trophy, label: 'Sports & Events', count: data.summary?.events_count ?? 0 })}
              {/if}
              {#if workspaceProfile.module_creators && (user?.role !== 'kid' || (data.summary?.channels_count ?? 0) > 0)}
                {@render nav({ to: 'media-channels', icon: MonitorPlay, label: 'Creator Channels', count: data.summary?.channels_count ?? 0 })}
              {/if}
              {#if workspaceProfile.media_scope !== 'none'}
                {@render nav({ to: 'media-calendar', icon: Calendar, label: 'Calendar' })}
                {#if isOwner && workspaceProfile.stack_mode !== 'apps_only'}
                  {@render nav({ to: 'media-import', icon: FileInput, label: 'Import Media' })}
                {/if}
              {/if}
            </div>
          </div>
        </div>
        {/if}
        {/if}

        <!-- 3. WATCH & LIVE TV (split into independent top-level App-in-App entries; hidden when turned off) -->
        {#if workspaceProfile.module_web_player}
          {@render nav({ to: 'media-player', icon: Play, label: t('Watch'), cls: 'nav-row nav-solo', size: 15 })}
        {/if}
        {#if workspaceProfile.module_iptv}
          {@render nav({ to: 'media-iptv', icon: Tv, label: t('Live TV (IPTV)'), cls: 'nav-row nav-solo', size: 15 })}
        {/if}

        <!-- 4. ACTIVITY & DOWNLOADS -->
        {#if workspaceProfile.media_scope !== 'none'}
        <div class="nav-group" class:is-open={router.openGroup === 'activity'}>
          {@render groupHeader({ id: 'activity', to: 'media-queue', icon: Activity, label: 'Activity', badge: activeDownloadCount, opensApp: true })}
          <div class="nav-children" class:open={router.openGroup === 'activity'} inert={router.openGroup !== 'activity'}>
            <div class="nav-children-inner">
              {@render nav({ to: 'media-queue', icon: Download, label: 'Download Queue', badge: activeDownloadCount, badgeCls: 'sub-cnt' })}
              {@render nav({ to: 'media-blocklist', icon: Ban, label: 'Blocklist' })}
              {@render nav({ to: 'media-logs', icon: Radio, label: 'Event Log' })}
            </div>
          </div>
        </div>
        {/if}

        <!-- 5. MEDIA CONVERT (GPU & Workers tab lives inside the view) -->
        {#if workspaceProfile.module_media_convert}
          {@render nav({ to: 'convert-queue', icon: Cpu, label: t('Media Convert'), cls: 'nav-row nav-solo', size: 15, active: route === 'convert-queue' || route === 'convert-gpus' })}
        {/if}

        <!-- 6. SETTINGS (categories; their pages render as tabs at the top) -->
        <div class="nav-group" class:is-open={router.openGroup === 'settings'}>
          {@render groupHeader({ id: 'settings', to: 'system-general', icon: Settings, label: t('Settings') })}
          <div class="nav-children" class:open={router.openGroup === 'settings'} inert={router.openGroup !== 'settings'}>
            <div class="nav-children-inner">
              {@render nav({ to: 'system-general', icon: SlidersHorizontal, label: t('General') })}
              {#if cats.sources.length > 0}
                {@render nav({ to: cats.sources[0].route, icon: HardDriveDownload, label: t('Sources & Folders'), active: catActive(cats.sources) })}
              {/if}
              {@render nav({ to: cats.automation[0].route, icon: CalendarClock, label: t('Automation'), active: catActive(cats.automation) })}
              {@render nav({ to: 'system-security', icon: Lock, label: t('Security & Keys'), active: catActive(cats.security) })}
              {@render nav({ to: 'system-doctor', icon: Stethoscope, label: t('Maintenance'), active: catActive(cats.maintenance) })}
              {#if appLinks.length > 0}
                <div class="nav-mini-label">{t('App Settings')}</div>
                {#each appLinks as a (a.id)}
                  <button type="button" class="nav-sub" title={t(a.hint)} onclick={() => navigate(a.route, a.query)}>
                    <span class="ic-wrap"><a.icon size={14} /></span><span>{t(a.label)}</span>
                  </button>
                {/each}
              {/if}
            </div>
          </div>
        </div>
        {/if}
        {#if ui.isMobileViewport && isOwner}
          <!-- Phone-only switch: shows or tucks away the desktop server-configuration sections -->
          <button type="button" class="nav-row mob-cfg-toggle" role="switch" aria-checked={ui.mobileShowDesktopAdmin} onclick={() => ui.setMobileDesktopAdmin(!ui.mobileShowDesktopAdmin)}>
            <span class="ic-wrap"><Server size={15} /></span>
            <span class="mob-cfg-label">{t('Show Desktop Config')}</span>
            <span class="mob-cfg-switch" class:on={ui.mobileShowDesktopAdmin} aria-hidden="true"></span>
          </button>
        {/if}
      </nav>

      <div class="owner-dock">
        <div class="dock-user">
          <div class="avatar">{userInitial}</div>
          <div class="dock-id">
            <strong>{user?.username || 'admin'}</strong>
            <span class="role-tag">{t(roleLabel(user?.role)).toUpperCase()}</span>
          </div>
          <div class="dock-icons">
            {#if isOwner}
              <button type="button" class="dock-ic" title="System Settings" aria-label={t('System Settings')} onclick={() => navigate('system-general')}><SlidersHorizontal size={14} /></button>
            {/if}
            <button type="button" class="dock-ic" title={t('Getting Started')} aria-label={t('Getting Started')} onclick={() => (welcomeOpen = true)}><Sparkles size={14} /></button>
            <button type="button" class="dock-ic" title="Password & sign-in" aria-label={t('Password & sign-in')} onclick={() => (ui.showAccountSecurity = true)}><KeyRound size={14} /></button>
            <button type="button" class="dock-ic" title="Sign out" aria-label={t('Sign out')} onclick={signOut}><LogOut size={14} /></button>
          </div>
        </div>
        <div class="dock-quick-row">
          {#if householdEnrolled || isOwner || session.authMode === 'login'}
            <button type="button" class="dock-quick-btn" onclick={() => (householdSwitcherOpen = true)}>
              <Users size={12} /> <span>{t('Switch Profile')}</span>
            </button>
          {/if}
          {#if supporterInfo?.enabled && user?.role !== 'kid'}
            <button type="button" class="dock-quick-btn sup" onclick={() => (supporterOpen = true)}>
              <Heart size={12} /> <span>{t('Support Server')}</span>
            </button>
          {/if}
        </div>
        <div class="dock-ver">
          <Globe size={12} />
          <span class="tnum">{data.summary?.version ? `v${data.summary.version}` : 'Vibarr'} · vibarr.com</span>
          {#if isOwner}
            <button type="button" class="dock-ic" title={t('Download Support Bundle')} aria-label={t('Download Support Bundle')} onclick={() => (supportBundleOpen = true)}><LifeBuoy size={14} /></button>
          {/if}
        </div>
      </div>
    </aside>

    <div class="main">
      {#if !isAppWorkspace}
      <header class="topbar">
        <h1 class="tb-title" data-no-i18n>{t(ROUTE_TITLES[route] || 'Vibarr')}</h1>
        <div class="tb-right">
          {#if headerFreeGb !== null && isOwner}
            <button type="button" class="tb-chip tnum" class:tb-chip-warn={data.summary?.ops?.storage?.brake_on} class:tb-desk-only={!data.summary?.ops?.storage?.brake_on} onclick={() => navigate('system-doctor')} title="System Doctor & Disk Health">
              <HardDrive size={12} /> {headerFreeGb.toFixed(0)} GB {t('Free')}
            </button>
          {/if}

          {#if canUseDesktopMode}
            <button type="button" class="tb-chip desktop-enter-chip tb-desk-only" onclick={() => switchShellMode('desktop')} title={t('Enter Vibarr Desktop Mode')}>
              <Monitor size={12} /> {t('Desktop')}
            </button>
          {/if}

          {#if isOwner && updateStatus?.update_available}
            <button type="button" class="tb-chip" class:tb-chip-warn={updateStatus.security_urgent} onclick={() => (updateModalOpen = true)} title={updateStatus.security_urgent ? t('Security Update Available') : t('Update Available')}>
              <Sparkles size={12} /> {updateStatus.security_urgent ? t('Security Update Available') : t('Update Available')}
            </button>
          {/if}

          <div class="lang-wrap" data-no-i18n>
            <button type="button" class="tb-chip lang-btn" title={t('Interface Language')} aria-haspopup="true" aria-expanded={ui.langMenuOpen} onclick={() => (ui.langMenuOpen = !ui.langMenuOpen)}>
              <span class="lang-flag">{activeLangMeta.flag}</span>
              <span class="lang-code">{activeLangMeta.short}</span>
              <ChevronDown size={11} />
            </button>
            {#if ui.langMenuOpen}
              <div class="lang-menu">
                {#each LANGUAGES as l (l.code)}
                  <button type="button" class="lang-item" class:active={l.code === activeLangMeta.code} aria-pressed={l.code === activeLangMeta.code} onclick={() => { setLang(l.code); ui.langMenuOpen = false; discovery.load(); }}>
                    <span class="lang-flag">{l.flag}</span>
                    <span class="lang-name">{l.name}</span>
                    <span class="lang-short">{l.short}</span>
                  </button>
                {/each}
              </div>
            {/if}
          </div>

          <button type="button" class="tb-chip tb-desk-only" onclick={() => (welcomeOpen = true)} title={t('Getting Started Guide')}>
            <Sparkles size={12} /> {t('Getting Started')}
          </button>

          {#if supporterInfo?.enabled && user?.role !== 'kid'}
            <button type="button" class="tb-chip owner-support-btn tb-desk-only" onclick={() => (supporterOpen = true)} title={supporterInfo?.headline || t('Support This Server')}>
              <Heart size={12} /> {t('Support Server')}
            </button>
          {:else if workspaceProfile.support_link_url && workspaceProfile.support_link_url.startsWith('https://') && user?.role !== 'kid'}
            <a href={workspaceProfile.support_link_url} target="_blank" rel="noopener noreferrer" class="tb-chip owner-support-btn tb-desk-only" title={workspaceProfile.support_link_label || t('Support This Server')}>
              <Heart size={12} /> {workspaceProfile.support_link_label || t('Support Server')}
            </a>
          {/if}
          {#if user?.role !== 'kid'}
            <a href="https://vibarr.com/sponsor" target="_blank" rel="noopener noreferrer" class="v-btn tb-btn sponsor-btn" title={t('Support Vibarr development')}>
              <Heart size={12} /> {t('Sponsor')}
            </a>
          {/if}
        </div>
      </header>
      {/if}

      <main class="page" id={MAIN_CONTENT_ID} tabindex="-1" class:app-page={isAppWorkspace}>
        <ServerAnnouncementBar {isOwner} authenticated={session.authenticated} onNotice={setNotice} />
        {#if expiryBanner}
          <div class="grace-strip" class:is-grace={expiryBanner.inGrace} role="status">
            <div class="grace-strip-txt">
              <Clock size={15} />
              <span>{expiryBanner.text}</span>
            </div>
            <button type="button" class="v-btn xs-b grace-renew-btn" onclick={() => (supporterOpen = true)}>
              <Heart size={12} /> {t('Renew / Support Access')}
            </button>
          </div>
        {/if}
        {#if workspaceProfile.server_announcement && workspaceProfile.server_announcement !== ui.dismissedAnnouncement}
          <div class="announce-banner" role="status">
            <span class="announce-txt">{workspaceProfile.server_announcement}</span>
            <button type="button" class="v-btn-ghost xs-b" aria-label={t('Dismiss announcement')} onclick={() => ui.dismissAnnouncement(workspaceProfile.server_announcement)}>×</button>
          </div>
        {/if}
        {#if session.authMode === 'no_auth' || session.bypassActive}
          {@const noAuth = session.authMode === 'no_auth'}
          <div class="bypass-banner" class:danger-banner={noAuth} class:open={authBannerOpen} role="note">
            <span class="bp-text">
              <strong>{noAuth ? t('Login Disabled (No Auth)') : t('Local Bypass Active (Owner Account)')}</strong><span class="bp-desc">{' — '}{noAuth
                ? t('Unrestricted Owner access with no password. External accounts & Desktop password lock are disabled. Never expose directly to the internet.')
                : t('Direct LAN devices skip login with full Owner access. Desktop password lock is disabled. External traffic still requires sign-in.')}</span>
            </span>
            <button type="button" class="bp-toggle" aria-expanded={authBannerOpen} onclick={() => (authBannerOpen = !authBannerOpen)}>
              {authBannerOpen ? t('Hide details') : t('Details')}
            </button>
            <button type="button" class="v-btn-ghost xs-b bp-auth" onclick={() => navigate('system-general')}>{t('Auth Settings')}</button>
          </div>
        {/if}
        {#if ui.notice}
          <div class="toast" class:err={ui.noticeIsError} role="status" aria-live="polite">
            <span>{ui.notice}</span>
            <button type="button" aria-label={t('Dismiss message')} onclick={() => (ui.notice = '')}>×</button>
          </div>
        {/if}

        {#if showMobileConfigPill}
          <div class="mobile-config-pill" role="note">
            <Monitor size={13} />
            <span>{t('Best configured on desktop — all controls remain accessible below')}</span>
            <button type="button" class="v-btn-ghost xs-b" aria-label={t('Dismiss message')} onclick={dismissMobileConfigPill}>×</button>
          </div>
        {/if}
        {#if !isAppWorkspace && router.activeSettingsTabs.length > 1}
          <nav class="settings-subtabs" aria-label={t('Settings sections')}>
            {#each router.activeSettingsTabs as st (st.route)}
              {@const active = st.route === route || (st.match && st.match.includes(route))}
              <button type="button" class="settings-subtab" class:active aria-current={active ? 'page' : undefined} onclick={() => navigate(st.route)}>
                <st.icon size={14} />
                <span>{t(st.label)}</span>
              </button>
            {/each}
          </nav>
        {/if}
        {@render routeContent(route)}
      </main>
    </div>

    <!-- Phone bottom tab bar (role-aware, 44px touch targets) -->
    <nav class="mobile-tabbar" aria-label="Mobile navigation">
      {@render tab('home', Home, 'Home', route === 'home')}
      {#if !isOwner}
        {#if workspaceProfile.module_web_player}
          {@render tab('media-player', Play, 'Watch', route === 'media-player')}
        {/if}
        {#if !session.hiddenRoutes.has('requests-discover')}
          {@render tab('requests-discover', Compass, 'Discover', route === 'requests-discover' || route === 'requests-smarthunt' || route === 'requests-smarthunt-config' || route === 'requests-movies' || route === 'requests-tv')}
        {/if}
        {#if !session.hiddenRoutes.has('requests-queue')}
          {@render tab('requests-queue', Inbox, 'Requests', route === 'requests-queue', pendingRequests)}
        {/if}
      {:else}
        {#if workspaceProfile.module_requests}
          {#if !session.hiddenRoutes.has('requests-discover')}
            {@render tab('requests-discover', Compass, 'Discover', route.startsWith('requests-') && route !== 'requests-queue')}
          {/if}
          {#if !session.hiddenRoutes.has('requests-queue')}
            {@render tab('requests-queue', Inbox, 'Requests', route === 'requests-queue', pendingRequests)}
          {/if}
        {:else}
          {#if !session.hiddenRoutes.has('media-calendar')}
            {@render tab('media-calendar', Calendar, 'Calendar', route === 'media-calendar')}
          {/if}
          {#if !session.hiddenRoutes.has('media-queue')}
            {@render tab('media-queue', Download, 'Queue', route === 'media-queue')}
          {/if}
        {/if}
        {#if !session.hiddenRoutes.has('media-collection')}
          {@render tab('media-collection', Film, 'Library', route === 'media-collection' || route === 'media-tv' || route === 'media-player')}
        {/if}
      {/if}
      <button type="button" class="mobile-menu-btn" class:active={ui.mobileMenuOpen} aria-expanded={ui.mobileMenuOpen} onclick={toggleMobileMenu}>
        {#if ui.mobileMenuOpen}<X size={18} />{:else}<Menu size={18} />{/if}<span>Menu</span>
      </button>
    </nav>
  </div>

  <!-- Poster detail / request / blacklist modal -->
  <MediaDetailModal
    item={discovery.inspectItem}
    requested={discovery.isRequested(discovery.inspectItem)}
    canAdd={isOwner}
    requestsForMembers={workspaceProfile.requests_for_members}
    {setupAction}
    onSetup={(r) => { discovery.inspectItem = null; navigate(r); }}
    onClose={() => (discovery.inspectItem = null)}
    onSelectItem={(hit) => (discovery.inspectItem = hit)}
    onAdd={discovery.quickAdd}
    onRequest={discovery.quickRequest}
    onBlacklist={discovery.addBlacklist}
  />

  {#if ui.showAccountSecurity}
    <AccountSecurityModal {user} onClose={() => (ui.showAccountSecurity = false)} />
  {/if}
{/if}

{#if session.authenticated && !(desktopLocked && isOwner && desktopLockAvailable)}
  <MiniPlayerDock {route} onNavigate={navigate} />
  <SupporterModal
    open={supporterOpen}
    initialSupporter={supporterInfo}
    {user}
    onClose={() => (supporterOpen = false)}
    onNotice={setNotice}
  />
  <WelcomeOnboardingModal
    open={welcomeOpen}
    username={user?.username || ''}
    supportEnabled={Boolean(supporterInfo?.enabled && user?.role !== 'kid')}
    onOpenSupport={() => (supporterOpen = true)}
    onClose={() => (welcomeOpen = false)}
  />
  <HouseholdSwitcherModal
    open={householdSwitcherOpen}
    currentUser={user}
    {isOwner}
    onSwitched={async () => { noteUseNow(); await refreshAuth(); await refreshAllData(); refreshSupporterAndHousehold(); }}
    onClose={() => (householdSwitcherOpen = false)}
    onNotice={setNotice}
  />
  {#if isOwner}
    <UpdateAvailableModal
      open={updateModalOpen}
      status={updateStatus}
      onStatusChange={(next) => (updateStatus = next)}
      onClose={() => (updateModalOpen = false)}
      onNotice={setNotice}
    />
  {/if}
  {#if isOwner && supportBundleOpen}
    <SupportBundleModal onClose={() => (supportBundleOpen = false)} onNotice={setNotice} />
  {/if}
  {#if !isDesktopShellActive}
    <DesktopCommandPalette
      open={classicCommandOpen}
      {isOwner}
      shellMode="classic"
      onClose={() => (classicCommandOpen = false)}
      onNavigate={(dest) => navigate(dest)}
      onQuickAction={(_action, fallbackRoute) => navigate(fallbackRoute)}
      onSwitchToDesktop={canUseDesktopMode ? () => switchShellMode('desktop', false) : null}
    />
  {/if}
{/if}

<ConfirmModal />

<style>
  :global(body.dt-pages-locked > :not(#app)) { display: none !important; }
  .auth-page {
    position: relative; min-height: 100vh; display: grid; place-items: center;
    padding: 24px; background: #0f1219; overflow: hidden;
  }
  .login-glass {
    position: relative; z-index: 2; width: 100%; max-width: 420px; padding: 36px 32px;
    border-radius: 20px; background: rgba(15, 23, 42, 0.78);
    backdrop-filter: blur(20px) saturate(1.1); -webkit-backdrop-filter: blur(20px) saturate(1.1);
    border: 1px solid rgba(148, 163, 184, 0.08); box-shadow: 0 8px 40px rgba(0, 0, 0, 0.42);
    color: #e2e8f0; display: flex; flex-direction: column; gap: 15px;
  }
  .skip-link {
    position: absolute; left: 12px; top: -60px; z-index: 300;
    padding: 10px 16px; border-radius: 10px;
    background: #4f46e5; color: #fff; font-weight: 700; font-size: 0.9rem; text-decoration: none;
    box-shadow: 0 8px 24px rgba(0, 0, 0, 0.45);
  }
  .skip-link:focus { top: 12px; outline: 2px solid #c7d2fe; outline-offset: 2px; }
  #main-content:focus { outline: none; }
  .dock-quick-row {
    display: flex; gap: 6px; flex-wrap: wrap;
  }
  .dock-quick-btn {
    flex: 1 1 auto; display: inline-flex; align-items: center; justify-content: center; gap: 5px;
    height: 28px; padding: 0 8px; border-radius: 7px;
    border: 1px solid rgba(129, 140, 248, 0.25); background: rgba(30, 41, 59, 0.55);
    color: #cbd5e1; font-size: 0.71rem; font-weight: 600; cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease, color 0.14s ease;
  }
  .dock-quick-btn:hover { background: rgba(99, 102, 241, 0.18); border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .dock-quick-btn.sup { border-color: rgba(244, 114, 182, 0.35); color: #fbcfe8; background: rgba(236, 72, 153, 0.1); }
  .dock-quick-btn.sup:hover { background: rgba(236, 72, 153, 0.22); color: #fff; }
  .grace-strip {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 11px; margin-bottom: 14px;
    background: linear-gradient(90deg, rgba(245, 158, 11, 0.18), rgba(217, 119, 6, 0.12));
    border: 1px solid rgba(251, 191, 36, 0.5); color: #fef3c7; font-size: 0.83rem;
  }
  .grace-strip.is-grace {
    background: linear-gradient(90deg, rgba(245, 158, 11, 0.24), rgba(239, 68, 68, 0.15));
    border-color: rgba(251, 191, 36, 0.65);
  }
  .grace-strip-txt { display: flex; align-items: center; gap: 8px; font-weight: 600; min-width: 0; }
  .grace-strip-txt :global(svg) { flex-shrink: 0; color: #fbbf24; }
  .grace-renew-btn {
    background: linear-gradient(135deg, #f59e0b, #d97706); border-color: rgba(253, 230, 138, 0.45); color: #0f172a; font-weight: 700;
  }

  .shell { display: block; min-height: 100vh; width: 100%; background: #0f172a; }
  .desktop-enter-chip {
    border-color: rgba(129, 140, 248, 0.36);
    background: rgba(99, 102, 241, 0.14);
    color: #c7d2fe;
  }
  .desktop-enter-chip:hover {
    border-color: rgba(129, 140, 248, 0.65);
    background: rgba(99, 102, 241, 0.24);
    color: #fff;
  }
  .dt-shell {
    position: relative;
    height: 100vh;
    overflow: hidden;
    background: #070c18;
    color: #e2e8f0;
  }
  .dt-shell-wall {
    position: fixed;
    inset: 38px 0 0 0;
    z-index: 0;
    overflow: hidden;
    pointer-events: none;
  }
  .dt-shell-wall-img {
    position: absolute;
    inset: 0;
    background-size: cover;
    background-position: center;
    transition: filter 0.25s ease;
  }
  .dt-shell-wall-solid, .dt-shell-wall-scrim { position: absolute; inset: 0; }
  .dt-stage {
    position: relative;
    padding-top: calc(38px + var(--dt-banner-h, 0px));
    height: 100vh;
    overflow: hidden;
  }
  .dt-pane-dots { display: inline-flex; gap: 5px; align-items: center; }
  .dt-pane-dots span { width: 9px; height: 9px; border-radius: 50%; display: block; }
  .dt-pane-dots .d-r { background: #f43f5e; }
  .dt-pane-dots .d-s { background: #38bdf8; }
  .dt-pane-dots .d-g { background: #34d399; }
  .dt-toast {
    position: fixed;
    top: 48px;
    right: 16px;
    z-index: 210;
    max-width: 440px;
  }
  .dt-banners {
    position: fixed;
    top: 44px;
    left: 16px;
    right: 16px;
    z-index: 88;
  }
  .dt-split-grid {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
    padding: 12px 14px 92px;
    height: calc(100vh - 38px);
  }
  .dt-pane {
    display: flex;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    border-radius: 14px;
    background: rgba(11, 18, 34, 0.88);
    border: 1px solid rgba(129, 140, 248, 0.24);
    overflow: hidden;
  }
  .dt-pane-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 8px 12px;
    background: rgba(8, 13, 26, 0.92);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    font-size: 0.78rem;
    color: #e2e8f0;
  }
  .dt-pane-btn {
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.75);
    color: #cbd5e1;
    border-radius: 6px;
    padding: 2px 8px;
    font-size: 0.74rem;
    cursor: pointer;
  }
  .dt-pane-btn:hover { border-color: #818cf8; color: #fff; }
  .dt-pane-scroll {
    flex: 1;
    overflow-y: auto;
    overflow-x: hidden;
    padding: 0 14px 18px;
    position: relative;
    container-type: inline-size;
    container-name: desktop-pane;
  }
  .rq-body {
    padding: 18px 24px 36px;
    max-width: 1520px;
    width: 100%;
    box-sizing: border-box;
    margin: 0 auto;
    min-width: 0;
  }
  .rq-body :global(.crumb-bar:not(:has(button:not(.crumb-back)))) {
    display: none !important;
  }
  .rq-body :global(.crumb-bar) {
    position: static !important;
    margin: 0 0 14px !important;
    padding: 10px 14px !important;
    border-radius: 12px !important;
    border: 1px solid rgba(148, 163, 184, 0.14) !important;
    background: rgba(15, 23, 42, 0.72) !important;
    box-shadow: none !important;
  }
  .rq-body :global(.crumb-bar .crumb-back) {
    display: none !important;
  }
  .dt-pane-scroll > :global(:first-child:not(.as-shell):not(.crumb-bar):not(.settings-subtabs):not(.settings-single):not(:has(.crumb-bar))) {
    margin-top: 12px;
  }
  .dt-pane-scroll :global(.as-shell) {
    margin: 0 -14px -18px;
    width: calc(100% + 28px);
    min-height: calc(100% + 18px);
  }
  .dt-pane-scroll :global(.as-menu) { height: auto; position: sticky; top: 0; }
  .dt-pane-scroll :global(.as-head) { display: none; }
  @container desktop-pane (max-width: 760px) {
    .dt-pane-scroll :global(.as-shell) { --as-w: 172px; }
    .dt-pane-scroll :global(.as-badge) { display: none; }
  }
  .dt-pane-scroll :global(.rq-body),
  .dt-pane-scroll :global(.cv-body) {
    padding: 14px 16px 24px;
  }
  .dt-pane-scroll :global(.settings-subtabs) {
    margin: 0 -14px 0 !important;
    padding: 8px 14px !important;
    border-radius: 0 !important;
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(11, 18, 32, 0.94);
  }
  .dt-pane-scroll :global(.crumb-bar) {
    position: sticky !important;
    top: 0 !important;
    border-radius: 0 !important;
    background: rgba(11, 18, 32, 0.98) !important;
  }
  .dt-pane-scroll :global(.crumb-bar) {
    margin: 0 -14px 14px !important;
    border-top: none !important;
    border-left: none !important;
    border-right: none !important;
  }
  .dt-pane-scroll :global(.rq-body .crumb-bar) {
    position: static !important;
    margin: 0 0 14px !important;
    padding: 10px 14px !important;
    border-radius: 12px !important;
    border: 1px solid rgba(148, 163, 184, 0.14) !important;
    background: rgba(15, 23, 42, 0.72) !important;
  }
  .dt-pane-scroll[data-home-back="1"] :global(.crumb-back),
  .dt-pane-scroll :global(.dl-cap-disk),
  .dt-pane-scroll :global(.dl-disk-sep),
  .dt-pane-scroll :global(.dl-limit-wrap),
  .dt-pane-scroll :global(.dl-live-chip) {
    display: none !important;
  }
  .dt-pane-scroll :global(.guide-scroll) {
    max-height: min(68vh, calc(100vh - 250px));
  }
  .dt-pane-scroll :global(.cp-shell) {
    max-height: min(76vh, calc(100vh - 210px));
  }
  .dt-pane-scroll :global(.save-bar) {
    position: sticky;
    left: auto;
    bottom: 12px;
    transform: none;
    margin: 16px auto 0;
    width: fit-content;
    max-width: 100%;
    z-index: 30;
  }
  @container desktop-pane (max-width: 720px) {
    .dt-pane-scroll :global(.dl-cap-meta),
    .dt-pane-scroll :global(.dl-cap-sep),
    .dt-pane-scroll :global(.wa-act-lbl) {
      display: none !important;
    }
    .dt-pane-scroll :global(.dls-grid),
    .dt-pane-scroll :global(.iptv-set-grid),
    .dt-pane-scroll :global(.cvo-grid),
    .dt-pane-scroll :global(.form-grid-2),
    .dt-pane-scroll :global(.form-grid-4) {
      grid-template-columns: 1fr;
    }
    .dt-pane-scroll :global(.cvo-kpi-strip) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  .dt-switch-overlay {
    position: fixed;
    inset: 0;
    z-index: 150;
    background: rgba(3, 7, 18, 0.76);
    backdrop-filter: blur(12px);
    display: grid;
    place-items: center;
    padding: 20px;
  }
  .dt-switch-card {
    width: min(460px, 100%);
    padding: 22px;
    border-radius: 16px;
    background: rgba(11, 18, 34, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.36);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.7);
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .dt-switch-card h3 { margin: 0; font-size: 1.04rem; color: #f8fafc; }
  .dt-switch-card p { margin: 0; font-size: 0.84rem; color: #94a3b8; line-height: 1.5; }
  .dt-switch-acts { display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap; margin-top: 4px; }

  .sidebar {
    position: fixed; top: 0; left: 0; bottom: 0; width: 224px; height: 100dvh;
    background: var(--sidebar-bg); border-right: 1px solid rgba(99, 102, 241, 0.06);
    color: var(--sidebar-text); display: flex; flex-direction: column; overflow: hidden; z-index: 30;
  }
  .sidebar::after {
    content: ''; position: absolute; top: 0; right: 0; bottom: 0; width: 1px;
    background: linear-gradient(180deg, rgba(99,102,241,0) 0%, rgba(99,102,241,0.25) 15%, rgba(129,140,248,0.5) 35%, rgba(165,180,252,0.6) 50%, rgba(129,140,248,0.5) 65%, rgba(99,102,241,0.25) 85%, rgba(99,102,241,0) 100%);
    pointer-events: none; z-index: 5;
  }
  .sidebar::before {
    content: ''; position: absolute; top: 0; right: 0; bottom: 0; width: 6px;
    background: linear-gradient(180deg, rgba(99,102,241,0) 0%, rgba(99,102,241,0.06) 30%, rgba(129,140,248,0.1) 50%, rgba(99,102,241,0.06) 70%, rgba(99,102,241,0) 100%);
    pointer-events: none; z-index: 4;
  }

  .sb-brand {
    position: relative; display: flex; align-items: center; justify-content: center; gap: 11px;
    padding: 16px 16px 15px; border: none; background: transparent; color: #e8ecf2; cursor: pointer; flex-shrink: 0;
  }
  .sb-brand::after {
    content: ''; position: absolute; bottom: 0; left: 20px; right: 20px; height: 1px;
    background: linear-gradient(90deg, transparent, rgba(99,102,241,0.3), rgba(129,140,248,0.45), rgba(99,102,241,0.3), transparent);
  }
  .sb-logo { width: 38px; height: 38px; border-radius: 10px; filter: drop-shadow(0 2px 8px rgba(99, 102, 241, 0.3)); }
  .sb-wordmark { font-size: 18px; font-weight: 700; letter-spacing: 0.4px; }

  .sb-nav {
    display: flex; flex-direction: column; padding: 8px 0 12px; flex: 1;
    overflow-y: auto; overflow-x: hidden; scrollbar-width: thin; scrollbar-color: rgba(255,255,255,0.08) transparent;
  }
  .sb-nav.focused .nav-group:not(.is-open) { display: none; }
  .sb-nav.focused .nav-solo { display: none; }

  .nav-row, .nav-group-hdr, .nav-sub, .nav-deep {
    position: relative; display: flex; align-items: center;
    width: calc(100% - 20px); height: 35px; padding: 0 12px; margin: 1px 10px;
    border-radius: 8px; border: none; background: transparent;
    color: rgba(203, 213, 225, 0.75); font-size: 13px; font-weight: 500;
    cursor: pointer; text-align: left; transition: background 0.18s ease, color 0.18s ease;
  }
  .nav-home { margin-bottom: 4px; font-weight: 600; }
  .nav-group-hdr { font-size: 12.5px; font-weight: 600; letter-spacing: 0.2px; }
  .hdr-label { flex: 1; }
  .ic-wrap { width: 22px; height: 22px; display: grid; place-items: center; margin-right: 9px; color: rgba(148,163,184,0.7); flex-shrink: 0; }

  .nav-row:hover, .nav-group-hdr:hover, .nav-sub:hover, .nav-deep:hover { background: rgba(99, 102, 241, 0.06); color: #e2e8f0; }
  .nav-row:hover .ic-wrap, .nav-group-hdr:hover .ic-wrap, .nav-sub:hover .ic-wrap, .nav-deep:hover .ic-wrap { color: rgba(165, 180, 252, 0.9); }

  .nav-group-hdr.expanded { color: rgba(165, 180, 252, 0.92); background: transparent; }
  .nav-group-hdr.expanded .ic-wrap { color: rgba(165, 180, 252, 0.92); }

  .nav-row.active, .nav-sub.active, .nav-deep.active {
    background: rgba(99, 102, 241, 0.1); color: #a5b4fc; font-weight: 600;
    box-shadow: inset 0 0 12px rgba(99, 102, 241, 0.04);
  }
  .nav-row.active .ic-wrap, .nav-sub.active .ic-wrap, .nav-deep.active .ic-wrap {
    color: #a5b4fc; filter: drop-shadow(0 0 4px rgba(99, 102, 241, 0.35));
  }
  .nav-row.active::before, .nav-sub.active::before, .nav-deep.active::before {
    content: ''; position: absolute; left: 0; top: 7px; bottom: 7px; width: 3px;
    border-radius: 0 4px 4px 0; background: linear-gradient(180deg, #818cf8, #6366f1);
    box-shadow: 0 0 6px rgba(99, 102, 241, 0.4), 0 0 12px rgba(99, 102, 241, 0.18);
  }

  .hdr-badge { width: 19px; height: 19px; border-radius: 50%; background: #dc2626; color: #fff; font-size: 0.65rem; font-weight: 700; display: grid; place-items: center; margin-right: 7px; }
  .sub-badge { margin-left: auto; padding: 1px 7px; border-radius: 999px; background: #dc2626; color: #fff; font-size: 0.66rem; font-weight: 700; }
  .sub-cnt { margin-left: auto; font-size: 0.7rem; color: var(--dim); font-weight: 600; }
  :global(.chev), :global(.sub-chev) { opacity: 0.45; transition: transform 0.24s cubic-bezier(0.4, 0, 0.2, 1), opacity 0.2s ease; flex-shrink: 0; }
  .nav-group-hdr.expanded :global(.chev), .sub-toggle.sub-open :global(.sub-chev) { transform: rotate(90deg); opacity: 0.85; color: #a5b4fc; }

  .nav-children { overflow: hidden; max-height: 0; opacity: 0; transition: max-height 0.3s cubic-bezier(0.4, 0, 0.2, 1), opacity 0.24s ease; }
  .nav-children.open { max-height: 900px; opacity: 1; padding: 2px 0; }
  .nav-children-inner { display: flex; flex-direction: column; gap: 1px; }
  .nav-sub { padding-left: 16px; }
  .nav-deep { padding-left: 30px; font-size: 12.5px; height: 32px; }
  .sub-body { overflow: hidden; max-height: 0; opacity: 0; transition: max-height 0.25s ease, opacity 0.2s ease; }
  .sub-body.open { max-height: 220px; opacity: 1; }

  .nav-mini-label {
    font-size: 10px; font-weight: 700; letter-spacing: 1.2px; color: var(--dim);
    padding: 12px 22px 4px; text-transform: uppercase; user-select: none;
  }

  .owner-dock {
    margin-top: auto; padding: 12px 12px 14px; border-top: 1px solid rgba(148, 163, 184, 0.08);
    display: flex; flex-direction: column; gap: 10px;
  }
  .dock-user { display: flex; align-items: center; gap: 9px; }
  .avatar {
    width: 30px; height: 30px; border-radius: 50%; flex-shrink: 0; display: grid; place-items: center;
    font-weight: 700; font-size: 0.82rem; background: rgba(99, 102, 241, 0.22); color: #a5b4fc;
    border: 1.5px solid rgba(99, 102, 241, 0.55);
  }
  .dock-id { display: flex; flex-direction: column; min-width: 0; flex: 1; }
  .dock-id strong { font-size: 0.84rem; color: #f1f5f9; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .role-tag { font-size: 0.62rem; font-weight: 800; letter-spacing: 0.08em; color: #eab308; }
  .dock-icons { display: flex; gap: 2px; }
  .dock-ic { width: 26px; height: 26px; border-radius: 7px; border: none; background: transparent; color: var(--dim); display: grid; place-items: center; cursor: pointer; }
  .dock-ic:hover { background: rgba(99, 102, 241, 0.12); color: #a5b4fc; }
  .dock-ver { display: flex; align-items: center; justify-content: center; gap: 6px; font-size: 0.72rem; color: var(--dim); }

  .main { position: relative; margin-left: 224px; min-height: 100vh; display: flex; flex-direction: column; min-width: 0; overflow-x: clip; background: var(--canvas-content); }
  .main::after {
    content: ''; position: fixed; top: 0; right: 0; bottom: 0; width: 2px;
    background: linear-gradient(180deg, rgba(99,102,241,0.15) 0%, rgba(99,102,241,0.5) 20%, #6366f1 40%, #818cf8 50%, #6366f1 60%, rgba(99,102,241,0.5) 80%, rgba(99,102,241,0.15) 100%);
    opacity: 0.85; pointer-events: none; z-index: 40;
  }

  .topbar {
    position: sticky; top: 0; z-index: 25; height: var(--topbar-h, 40px); min-height: var(--topbar-h, 40px);
    display: flex; justify-content: space-between; align-items: center; gap: 10px; padding: 0 22px;
    background: var(--topbar-bg); backdrop-filter: blur(16px); -webkit-backdrop-filter: blur(16px);
    border-bottom: 1px solid rgba(99, 102, 241, 0.05);
    box-shadow: 0 1px 0 rgba(255, 255, 255, 0.02) inset, 0 2px 10px rgba(0, 0, 0, 0.22);
  }
  .topbar::after {
    content: ''; position: absolute; left: 0; right: 0; bottom: -1px; height: 2px; opacity: 0.7;
    background: linear-gradient(90deg, transparent 0%, rgba(99,102,241,0.4) 15%, #6366f1 35%, #818cf8 50%, #6366f1 65%, rgba(99,102,241,0.4) 85%, transparent 100%);
    pointer-events: none;
  }
  .tb-title { margin: 0; font-size: 0.92rem; font-weight: 600; color: #e8ecf2; letter-spacing: 0.2px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tb-right { display: flex; align-items: center; gap: 7px; flex-shrink: 0; }
  .tb-chip {
    display: inline-flex; align-items: center; gap: 5px; height: 26px; padding: 0 9px;
    border-radius: 6px; border: 1px solid rgba(71, 85, 105, 0.4); background: rgba(30, 41, 59, 0.65);
    color: #cbd5e1; font-size: 0.74rem; font-weight: 600; cursor: pointer; transition: all 0.14s ease;
  }
  .tb-chip:hover { border-color: rgba(99, 102, 241, 0.55); color: #a5b4fc; }
  .tb-btn { height: 26px; padding: 0 10px; font-size: 0.74rem; border-radius: 6px; gap: 5px; text-decoration: none; }
  .sponsor-btn {
    background: linear-gradient(135deg, rgba(236, 72, 153, 0.22), rgba(99, 102, 241, 0.28));
    border: 1px solid rgba(244, 114, 182, 0.42);
    color: #fbcfe8;
  }
  .sponsor-btn:hover {
    background: linear-gradient(135deg, rgba(236, 72, 153, 0.34), rgba(99, 102, 241, 0.4));
    border-color: rgba(244, 114, 182, 0.68);
    color: #ffffff;
  }

  .tb-chip.tb-chip-warn { border-color: rgba(244, 63, 94, 0.55); color: #fda4af; }
  .lang-wrap { position: relative; }
  .lang-btn { gap: 4px; padding: 0 8px; }
  .lang-flag { font-size: 0.92rem; line-height: 1; }
  .lang-code { font-size: 0.7rem; font-weight: 700; letter-spacing: 0.04em; }
  .lang-menu {
    position: absolute; top: calc(100% + 6px); right: 0; min-width: 158px; padding: 5px;
    border-radius: 10px; background: #0f172a; border: 1px solid rgba(99, 102, 241, 0.35);
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.55); z-index: 80;
    display: flex; flex-direction: column; gap: 2px;
  }
  .lang-item {
    display: flex; align-items: center; gap: 8px; width: 100%; padding: 6px 9px;
    border: none; border-radius: 7px; background: transparent; color: #cbd5e1;
    font-size: 0.78rem; font-weight: 500; cursor: pointer; text-align: left;
  }
  .lang-item:hover { background: rgba(99, 102, 241, 0.14); color: #fff; }
  .lang-item.active { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; font-weight: 700; }
  .lang-name { flex: 1; }
  .lang-short { font-size: 0.68rem; color: var(--dim); font-weight: 700; }

  .page { padding: 22px 28px 56px; width: 100%; min-width: 0; }
  .shell.app-mode .sidebar.app-hidden { display: none; }
  .shell.app-mode .main { margin-left: 0; }
  .page.app-page { padding: 0; }
  .toast {
    position: fixed;
    right: 22px;
    bottom: 22px;
    z-index: 95;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    max-width: min(460px, calc(100vw - 32px));
    padding: 10px 14px;
    border-radius: 12px;
    background: rgba(11, 32, 26, 0.94);
    backdrop-filter: blur(16px);
    -webkit-backdrop-filter: blur(16px);
    border: 1px solid rgba(52, 211, 153, 0.4);
    color: #6ee7b7;
    font-size: 0.84rem;
    font-weight: 600;
    box-shadow: 0 14px 36px rgba(2, 6, 23, 0.62), inset 0 1px 0 rgba(255, 255, 255, 0.06);
  }
  /* A sticky save bar sits at the bottom too: keep the message above it. */
  .page:has(:global(.save-bar)) .toast { bottom: 92px; }
  .toast.err {
    background: rgba(42, 16, 28, 0.95);
    border-color: rgba(244, 63, 94, 0.48);
    color: #fda4af;
  }
  .toast button {
    background: transparent;
    border: none;
    color: inherit;
    font-size: 1.15rem;
    line-height: 1;
    padding: 2px 4px;
    border-radius: 6px;
    cursor: pointer;
    opacity: 0.82;
  }
  .toast button:hover { opacity: 1; background: rgba(255, 255, 255, 0.08); }
  .bypass-banner {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 9px 14px; border-radius: 10px; margin-bottom: 14px;
    background: rgba(245, 158, 11, 0.13); border: 1px solid rgba(245, 158, 11, 0.42); color: #fde68a; font-size: 0.82rem;
  }
  .bypass-banner > .bp-text { flex: 1 1 320px; min-width: 0; line-height: 1.45; }
  .bp-toggle { display: none; }
  .xs-b { height: 28px; padding: 0 11px; font-size: 0.76rem; flex-shrink: 0; }
  .bypass-banner.danger-banner {
    background: rgba(244, 63, 94, 0.16);
    border-color: rgba(244, 63, 94, 0.55);
    color: #fecdd3;
  }
  .announce-banner {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    padding: 10px 14px; border-radius: 10px; margin-bottom: 14px;
    background: rgba(99, 102, 241, 0.14); border: 1px solid rgba(129, 140, 248, 0.35);
    color: #e0e7ff; font-size: 0.84rem;
  }
  .announce-txt { white-space: pre-wrap; word-break: break-word; line-height: 1.45; }
  .owner-support-btn {
    border-color: rgba(236, 72, 153, 0.42); color: #fbcfe8;
    background: rgba(236, 72, 153, 0.12); text-decoration: none;
  }
  .owner-support-btn:hover { background: rgba(236, 72, 153, 0.22); }

  .mobile-tabbar { display: none; }
  .mobile-backdrop { display: none; }
  .sb-brand-row { display: flex; align-items: center; justify-content: space-between; }
  .sb-mobile-close {
    display: none; width: 38px; height: 38px; margin-right: 10px; border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.7);
    color: #e2e8f0; align-items: center; justify-content: center; cursor: pointer;
  }
  /* Phone-only (rendered only when < 768px): compact notice on advanced server-config views */
  .mobile-config-pill {
    display: flex; align-items: center; gap: 7px; width: fit-content; max-width: 100%; box-sizing: border-box;
    margin: 0 0 12px; padding: 6px 12px; border-radius: 12px;
    background: rgba(99, 102, 241, 0.12); border: 1px solid rgba(99, 102, 241, 0.35);
    color: #c7d2fe; font-size: 0.74rem; font-weight: 600; line-height: 1.3;
  }
  .mobile-config-pill span { min-width: 0; overflow-wrap: anywhere; }
  .mobile-config-pill :global(svg) { flex-shrink: 0; color: #a5b4fc; }
  /* Phone-only "Show Desktop Config" switch row in the menu drawer */
  .mob-row > span:not(.ic-wrap):not(.hdr-badge) { min-width: 0; flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .mob-cfg-toggle { height: auto; min-height: 44px; padding-block: 6px; margin-top: 10px; border-top: 1px solid rgba(148, 163, 184, 0.1); }
  .mob-cfg-label { flex: 1; min-width: 0; text-align: left; line-height: 1.25; overflow-wrap: anywhere; }
  .mob-cfg-switch {
    position: relative; flex-shrink: 0; width: 34px; height: 19px; margin-right: 6px; border-radius: 999px;
    background: rgba(71, 85, 105, 0.7); border: 1px solid rgba(148, 163, 184, 0.25); transition: background 0.16s ease;
  }
  .mob-cfg-switch::after {
    content: ''; position: absolute; top: 2px; left: 2px; width: 13px; height: 13px; border-radius: 50%;
    background: #e2e8f0; transition: transform 0.16s ease;
  }
  .mob-cfg-switch.on { background: #6366f1; border-color: rgba(129, 140, 248, 0.7); }
  .mob-cfg-switch.on::after { transform: translateX(15px); }

  @media (max-width: 900px) {
    .sidebar {
      position: fixed; top: 0; left: 0; bottom: 0; width: 272px; max-width: 82vw; height: 100dvh;
      z-index: 80; transform: translateX(-105%); transition: transform 0.2s ease;
      padding-bottom: env(safe-area-inset-bottom, 0px);
    }
    .sidebar.mobile-open { transform: translateX(0); box-shadow: 12px 0 36px rgba(0, 0, 0, 0.65); }
    .sb-mobile-close { display: inline-flex; }
    .mobile-backdrop {
      display: block; position: fixed; inset: 0; z-index: 75; border: none; padding: 0;
      background: rgba(2, 6, 23, 0.68); backdrop-filter: blur(4px); cursor: pointer;
    }
    :global(:root) { --mobile-tabbar-h: 56px; }
    .main { margin-left: 0; }
    /* Landscape phones: keep content clear of the notch side. */
    .topbar { padding: 0 max(14px, env(safe-area-inset-right, 0px)) 0 max(14px, env(safe-area-inset-left, 0px)); }
    .page {
      padding: 14px max(14px, env(safe-area-inset-right, 0px)) calc(var(--mobile-tabbar-h) + 30px + env(safe-area-inset-bottom, 0px)) max(14px, env(safe-area-inset-left, 0px));
    }
    .page.app-page {
      padding: 0 env(safe-area-inset-right, 0px) calc(var(--mobile-tabbar-h) + 14px + env(safe-area-inset-bottom, 0px)) env(safe-area-inset-left, 0px);
    }
    .toast {
      left: max(12px, env(safe-area-inset-left, 0px));
      right: max(12px, env(safe-area-inset-right, 0px));
      bottom: calc(var(--mobile-tabbar-h) + 12px + env(safe-area-inset-bottom, 0px));
      max-width: none;
    }
    .page:has(:global(.save-bar)) .toast { bottom: calc(var(--mobile-tabbar-h) + 78px + env(safe-area-inset-bottom, 0px)); }
    /* Sign-in warning banners: one line with a Details button on phones. */
    .bypass-banner { flex-wrap: nowrap; gap: 8px; padding: 2px 4px 2px 12px; }
    .bypass-banner .bp-text { flex: 1 1 auto; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .bypass-banner .bp-desc, .bypass-banner .bp-auth { display: none; }
    .bp-toggle {
      display: inline-flex; align-items: center; min-height: 40px; padding: 0 10px; flex-shrink: 0;
      border: none; background: transparent; color: inherit; font: inherit; font-weight: 700;
      text-decoration: underline; text-underline-offset: 3px; cursor: pointer;
    }
    .bypass-banner.open { flex-wrap: wrap; padding: 8px 4px 10px 12px; }
    .bypass-banner.open .bp-text { flex-basis: 100%; white-space: normal; order: -1; }
    .bypass-banner.open .bp-desc { display: inline; }
    .bypass-banner.open .bp-auth { display: inline-flex; height: 40px; }
    .shell.app-mode:not(.app-menu) .sidebar.app-hidden.mobile-open { display: flex; }
    .tb-btn, .tb-desk-only { display: none; }
    .mobile-tabbar {
      position: fixed; left: 0; right: 0; bottom: 0; z-index: 60;
      min-height: calc(56px + env(safe-area-inset-bottom, 0px));
      display: grid; grid-auto-flow: column; grid-auto-columns: 1fr;
      background: rgba(11, 17, 32, 0.96); backdrop-filter: blur(16px); -webkit-backdrop-filter: blur(16px);
      border-top: 1px solid rgba(99, 102, 241, 0.25);
      padding: 0 env(safe-area-inset-right, 0px) env(safe-area-inset-bottom, 0px) env(safe-area-inset-left, 0px);
    }
    .mobile-tabbar button {
      position: relative; display: flex; flex-direction: column; align-items: center; justify-content: center;
      min-height: 48px; gap: 3px; border: none; background: transparent; color: #94a3b8;
      font-size: 0.68rem; font-weight: 600; cursor: pointer;
    }
    .mobile-tabbar button.active { color: #a5b4fc; }
    .mobile-tabbar button.active::before {
      content: ''; position: absolute; top: 0; left: 22%; right: 22%; height: 2px;
      background: #818cf8; border-radius: 0 0 4px 4px;
    }
    .m-badge {
      position: absolute; top: 6px; right: calc(50% - 18px); min-width: 16px; height: 16px;
      padding: 0 4px; border-radius: 999px; background: #ef4444; color: #fff;
      font-size: 0.62rem; font-style: normal; font-weight: 700; display: grid; place-items: center;
    }
  }
  /* Touch phones and tablets: top-bar chips are real 40 px targets. */
  @media (max-width: 900px) and (pointer: coarse) {
    :global(:root) { --topbar-h: 48px; }
    .tb-chip { height: 40px; }
  }
  @media (max-width: 900px) and (max-height: 500px) and (pointer: coarse) {
    :global(:root) { --topbar-h: 44px; }
  }
  /* Phone held sideways: a shorter tab bar with icon and label side by side. */
  @media (max-width: 900px) and (max-height: 500px) {
    :global(:root) { --mobile-tabbar-h: 44px; }
    .mobile-tabbar { min-height: calc(44px + env(safe-area-inset-bottom, 0px)); }
    .mobile-tabbar button { flex-direction: row; gap: 6px; min-height: 44px; font-size: 0.74rem; }
    .m-badge { top: 4px; right: auto; left: calc(50% + 2px); }
  }
  .settings-subtabs {
    display: flex; align-items: center; gap: 6px; flex-wrap: wrap;
    margin-bottom: 16px; padding: 6px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .settings-subtab {
    display: inline-flex; align-items: center; gap: 7px; padding: 7px 13px; border-radius: 9px;
    border: 1px solid transparent; background: transparent; color: #94a3b8;
    font-size: 0.8rem; font-weight: 600; cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
  }
  .settings-subtab:hover { background: rgba(30, 41, 59, 0.7); color: #f8fafc; }
  .settings-subtab.active {
    background: rgba(99, 102, 241, 0.22); border-color: rgba(129, 140, 248, 0.5); color: #f8fafc;
  }
  .lazy-err-card {
    max-width: 480px; margin: 40px auto; padding: 20px; display: flex; flex-direction: column; gap: 10px;
  }
  .lazy-err-card p { margin: 0; color: #94a3b8; font-size: 0.88rem; }
  .lazy-err-acts { display: flex; gap: 10px; margin-top: 4px; }
</style>
