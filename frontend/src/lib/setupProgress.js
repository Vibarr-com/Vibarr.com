// Remembers which first-run setup step the owner reached, so a browser refresh returns to that step
// instead of dropping into the dashboard with the remaining steps skipped.

const KEY = 'vibarr_setup_step';
const SHELL_KEY = 'vibarr_setup_shell';
const FIRST_RESUMABLE = 2;
const LAST_STEP = 6;
const MAX_AGE_MS = 24 * 60 * 60 * 1000;

// An unfinished setup is only resumed for a day; after that the owner simply lands in the app.
export function readSetupStep() {
  try {
    const [rawStep, rawAt] = String(window.localStorage?.getItem(KEY) || '').split(':');
    const step = Number(rawStep);
    const savedAt = Number(rawAt);
    if (!Number.isInteger(step) || step < FIRST_RESUMABLE || step > LAST_STEP) return 0;
    if (!Number.isFinite(savedAt) || Date.now() - savedAt > MAX_AGE_MS) return 0;
    return step;
  } catch {
    return 0;
  }
}

export function saveSetupStep(step) {
  if (!Number.isInteger(step) || step < FIRST_RESUMABLE || step > LAST_STEP) return;
  try {
    window.localStorage?.setItem(KEY, `${step}:${Date.now()}`);
  } catch {}
}

export function readSetupShellChoice() {
  try {
    const raw = window.localStorage?.getItem(SHELL_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') return null;
    if (!Number.isFinite(parsed.savedAt) || Date.now() - parsed.savedAt > MAX_AGE_MS) return null;
    return {
      shell: parsed.shell === 'desktop' ? 'desktop' : 'classic',
      lockDesktopOff: Boolean(parsed.lockDesktopOff),
    };
  } catch {
    return null;
  }
}

export function saveSetupShellChoice(shell, lockDesktopOff) {
  try {
    window.localStorage?.setItem(SHELL_KEY, JSON.stringify({
      shell: shell === 'desktop' ? 'desktop' : 'classic',
      lockDesktopOff: Boolean(lockDesktopOff),
      savedAt: Date.now(),
    }));
  } catch {}
}

export function clearSetupStep() {
  try {
    window.localStorage?.removeItem(KEY);
    window.localStorage?.removeItem(SHELL_KEY);
  } catch {}
}

export function browserTimeZone() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || '';
  } catch {
    return '';
  }
}

// Answers the first-run wizard shows in plainer words than the server sends them.
const PASSWORD_MAX_BYTES = 72;
export const PASSWORD_TOO_LONG = 'That password is too long. Use 72 characters or fewer; accented letters and emoji count as more than one.';
export const SETUP_TOKEN_WRONG = 'That setup token is not correct. Copy it again from the Vibarr startup logs.';

// Takes the setup token out of a "#setup=..." link and out of the address bar.
export function takeSetupToken() {
  const match = /^#setup=(.+)$/.exec(window.location.hash);
  if (!match) return '';
  window.history.replaceState(null, '', window.location.pathname + window.location.search);
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return '';
  }
}

// The server stores at most 72 bytes of a password, so letters outside plain ASCII count for more.
export function passwordTooLong(value) {
  const text = String(value ?? '');
  try {
    return new TextEncoder().encode(text).length > PASSWORD_MAX_BYTES;
  } catch {
    return text.length > PASSWORD_MAX_BYTES;
  }
}

export function plainSetupError(detail, { status = 0, tokenEntered = false } = {}) {
  const text = typeof detail === 'string' ? detail : '';
  if (text === 'password must be 72 bytes or fewer') return PASSWORD_TOO_LONG;
  if (status === 403 && tokenEntered && /requires the one-time setup token/i.test(text)) return SETUP_TOKEN_WRONG;
  return text;
}

export const RECOVERY_CODE_REFUSED = 'That code did not work. Wait for your authenticator app to show a new code, then enter it.';

// The code typed a moment ago at the two-factor step cannot be used twice.
export function plainRecoveryError(detail, { twoFactor = false } = {}) {
  const text = typeof detail === 'string' ? detail : '';
  if (twoFactor && /^a fresh 6-digit authenticator code is required/i.test(text)) return RECOVERY_CODE_REFUSED;
  return text;
}
