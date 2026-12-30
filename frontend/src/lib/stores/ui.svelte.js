// @ts-check
import { getLang, applyDomTranslation } from '../i18n.svelte.js';
import { session as defaultSession } from './workspace.svelte.js';

const MOBILE_MAX_PX = 767;
const DESKTOP_MIN_PX = 960;
// Below this width the sidebar is a slide-in drawer opened from the bottom tab bar (matches App.svelte CSS).
const DRAWER_MAX_PX = 900;
const MOBILE_ADMIN_KEY = 'vibarr_mobile_desktop_admin';
const ANNOUNCEMENT_KEY = 'vibarr_dismissed_announcement';
// Notices arrive already translated, so failures are matched in every bundled language.
const ERROR_NOTICE = new RegExp([
  'fail|error|unable|denied|blocked|could not|cannot|invalid|must be|required|not allowed|already exists|already requested|not saved|not found|timed out|unreachable',
  'no se pud|no se guard|falló|fallid|inválid|denegad|no encontrad',
  'impossible|erreur|échec|échoué|n.ont pas été|refusé|introuvable',
  'konnte.? nicht|nicht gespeichert|nicht möglich|nicht erreichbar|fehler|fehlgeschlagen|ungültig|verweigert|nicht gefunden',
  'não foi possível|não foram|não pôde|\\berros?\\b|falha|negad|não encontrad',
  'impossibile|errore|non sono stat|non riuscit|fallit|non valid|non trovat',
  '\\bkon |\\bkonden |kan [^.]*niet|niet opgeslagen|niet bereikbaar|fout|mislukt|ongeldig|geweigerd|niet gevonden',
  'ませんでした|できません|失敗|エラー|見つかりません|拒否',
].join('|'), 'i');

/** @param {string} key */
function readPref(key) {
  try {
    return globalThis.localStorage?.getItem(key) || '';
  } catch {
    return '';
  }
}

/** @param {string} key @param {string} value */
function writePref(key, value) {
  try {
    globalThis.localStorage?.setItem(key, value);
  } catch {}
}

/** Each account on a shared browser closes the announcement for itself. @param {unknown} userId */
function announcementKey(userId) {
  return userId === undefined || userId === null || userId === '' ? ANNOUNCEMENT_KEY : `${ANNOUNCEMENT_KEY}_${userId}`;
}

/** Shell state that is not server data: the notice banner, menus and phone layout. */
export class ShellUi {
  #session = defaultSession;
  /** @type {Record<string, string>} */
  #dismissed = $state({});

  constructor(session = defaultSession) {
    this.#session = session;
  }

  notice = $state('');
  #errorNotice = $state('');
  noticeIsError = $derived(this.notice !== '' && (this.notice === this.#errorNotice || ERROR_NOTICE.test(this.notice)));
  isMobileViewport = $state(typeof window !== 'undefined' ? window.innerWidth <= MOBILE_MAX_PX : false);
  isDesktopViewport = $state(typeof window !== 'undefined' ? window.innerWidth >= DESKTOP_MIN_PX : true);
  isDrawerViewport = $state(typeof window !== 'undefined' ? window.innerWidth <= DRAWER_MAX_PX : false);
  mobileMenuOpen = $state(false);
  langMenuOpen = $state(false);
  showAccountSecurity = $state(false);
  // Phones show everyday pages only until "Show Desktop Config" is switched on.
  mobileShowDesktopAdmin = $state(readPref(MOBILE_ADMIN_KEY) === '1');

  get dismissedAnnouncement() {
    const key = announcementKey(this.#session.user?.id);
    return this.#dismissed[key] ?? readPref(key);
  }

  /** @param {string} msg */
  setNotice = (msg) => {
    this.notice = msg || '';
  };

  /** Show a notice styled as an error whatever its wording or language. @param {string} msg */
  setError = (msg) => {
    this.#errorNotice = msg || '';
    this.notice = msg || '';
  };

  /** @param {boolean} on */
  setMobileDesktopAdmin(on) {
    this.mobileShowDesktopAdmin = !!on;
    writePref(MOBILE_ADMIN_KEY, on ? '1' : '0');
  }

  /** @param {string} msg */
  dismissAnnouncement(msg) {
    const key = announcementKey(this.#session.user?.id);
    this.#dismissed = { ...this.#dismissed, [key]: msg || '' };
    writePref(key, msg || '');
  }

  /** Clear a notice after a few seconds (longer for errors); returns the cleanup for an effect. */
  scheduleNoticeDismiss() {
    const msg = this.notice;
    if (!msg) return undefined;
    const timer = setTimeout(() => {
      if (this.notice === msg) this.notice = '';
    }, this.noticeIsError ? 9000 : 5000);
    return () => clearTimeout(timer);
  }

  /** Track the phone breakpoint, close the language menu and phone menu on outside clicks or Escape, hide broken posters. */
  bindWindow() {
    const onResize = () => {
      this.isMobileViewport = window.innerWidth <= MOBILE_MAX_PX;
      this.isDesktopViewport = window.innerWidth >= DESKTOP_MIN_PX;
      this.isDrawerViewport = window.innerWidth <= DRAWER_MAX_PX;
      if (!this.isDrawerViewport) this.mobileMenuOpen = false;
    };
    const onDocClick = (/** @type {MouseEvent} */ e) => {
      const el = /** @type {Element | null} */ (e.target);
      if (this.langMenuOpen && !el?.closest?.('.lang-wrap')) this.langMenuOpen = false;
    };
    const onKeyDown = (/** @type {KeyboardEvent} */ e) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return;
      if (this.langMenuOpen) {
        this.langMenuOpen = false;
        /** @type {HTMLElement | null} */ (document.querySelector('.lang-btn'))?.focus();
      } else if (this.mobileMenuOpen) {
        this.mobileMenuOpen = false;
        /** @type {HTMLElement | null} */ (document.querySelector('.mobile-menu-btn'))?.focus();
      }
    };
    const onImgError = (/** @type {Event} */ e) => {
      const el = e.target;
      if (el instanceof HTMLImageElement && /^https?:/i.test(el.getAttribute('src') || '')) el.style.visibility = 'hidden';
    };
    const onImgLoad = (/** @type {Event} */ e) => {
      const el = e.target;
      if (el instanceof HTMLImageElement && el.style.visibility === 'hidden') el.style.visibility = '';
    };
    window.addEventListener('resize', onResize);
    document.addEventListener('click', onDocClick);
    document.addEventListener('keydown', onKeyDown);
    document.addEventListener('error', onImgError, true);
    document.addEventListener('load', onImgLoad, true);
    return () => {
      window.removeEventListener('resize', onResize);
      document.removeEventListener('click', onDocClick);
      document.removeEventListener('keydown', onKeyDown);
      document.removeEventListener('error', onImgError, true);
      document.removeEventListener('load', onImgLoad, true);
    };
  }
}

/**
 * Translate text that views render after load. Added nodes are batched per frame; a large burst
 * falls back to one sweep of the whole page.
 *
 * @returns {() => void} stops observing
 */
export function observeDomTranslation() {
  let rafId = 0;
  /** @type {Set<Element>} */
  const dirtyRoots = new Set();
  let fullSweep = false;

  const flush = () => {
    rafId = 0;
    const lang = getLang();
    if (lang === 'en' || fullSweep) {
      const sweep = fullSweep && lang !== 'en';
      fullSweep = false;
      dirtyRoots.clear();
      if (sweep) applyDomTranslation(document.body, lang);
      return;
    }
    const roots = Array.from(dirtyRoots);
    dirtyRoots.clear();
    for (const r of roots) {
      if (!r.isConnected) continue;
      const nested = roots.some((other) => other !== r && other.isConnected && other.contains(r));
      if (!nested) applyDomTranslation(r, lang);
    }
  };

  const obs = new MutationObserver((records) => {
    if (getLang() === 'en') return;
    outer: for (const rec of records) {
      if (fullSweep) break;
      // Text or a tooltip that a view changed in place is translated again too.
      const changed = rec.type === 'childList' ? rec.addedNodes : [rec.target];
      for (const node of changed) {
        const target = node.nodeType === 3 ? node.parentElement : node;
        if (target && target.nodeType === 1) {
          dirtyRoots.add(/** @type {Element} */ (target));
          if (dirtyRoots.size > 50) {
            fullSweep = true;
            dirtyRoots.clear();
            break outer;
          }
        }
      }
    }
    if ((fullSweep || dirtyRoots.size > 0) && !rafId) rafId = requestAnimationFrame(flush);
  });
  obs.observe(document.body, {
    childList: true,
    subtree: true,
    characterData: true,
    attributes: true,
    attributeFilter: ['title', 'placeholder', 'aria-label'],
  });
  if (getLang() !== 'en') {
    document.documentElement.lang = getLang();
    applyDomTranslation(document.body, getLang());
  }
  return () => {
    obs.disconnect();
    if (rafId) cancelAnimationFrame(rafId);
  };
}

export const ui = new ShellUi();
