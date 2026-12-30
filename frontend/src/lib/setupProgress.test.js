import { describe, it, expect, vi, afterEach } from 'vitest';
import {
  passwordTooLong, plainSetupError, plainRecoveryError, PASSWORD_TOO_LONG, SETUP_TOKEN_WRONG, RECOVERY_CODE_REFUSED,
  takeSetupToken,
} from './setupProgress.js';
import de from './locales/de.js';
import es from './locales/es.js';
import fr from './locales/fr.js';
import itLoc from './locales/it.js';
import ja from './locales/ja.js';
import nl from './locales/nl.js';
import pt from './locales/pt.js';

const CODE_REFUSED = 'A fresh 6-digit authenticator code is required while two-factor authentication is enabled';
const TOKEN_REFUSED = "First-run setup requires the one-time Setup Token printed in Vibarr's startup logs.";

describe('first-run wizard messages', () => {
  it('measures the password the way the server stores it', () => {
    expect(passwordTooLong('x'.repeat(72))).toBe(false);
    expect(passwordTooLong('x'.repeat(73))).toBe(true);
    expect(passwordTooLong('пароль密码🔑'.repeat(3))).toBe(false);
    expect(passwordTooLong('пароль密码🔑'.repeat(4))).toBe(true);
    expect(passwordTooLong('')).toBe(false);
    expect(passwordTooLong(undefined)).toBe(false);
  });

  it('puts the too-long answer in plain words', () => {
    expect(plainSetupError('password must be 72 bytes or fewer')).toBe(PASSWORD_TOO_LONG);
    expect(PASSWORD_TOO_LONG).not.toMatch(/bytes/i);
  });

  it('says the token is wrong only when one was typed and refused', () => {
    expect(plainSetupError(TOKEN_REFUSED, { status: 403, tokenEntered: true })).toBe(SETUP_TOKEN_WRONG);
    expect(plainSetupError(TOKEN_REFUSED, { status: 403, tokenEntered: false })).toBe(TOKEN_REFUSED);
    expect(plainSetupError('Too many setup token attempts. Try again in 30 seconds.', { status: 429, tokenEntered: true }))
      .toBe('Too many setup token attempts. Try again in 30 seconds.');
  });

  it('passes other answers through and survives a missing one', () => {
    expect(plainSetupError('username must be at least 3 characters')).toBe('username must be at least 3 characters');
    expect(plainSetupError(undefined)).toBe('');
    expect(plainSetupError({ nested: true })).toBe('');
  });

  it('tells an owner with two-factor sign-in to wait for the next code', () => {
    expect(plainRecoveryError(CODE_REFUSED, { twoFactor: true })).toBe(RECOVERY_CODE_REFUSED);
    expect(plainRecoveryError(CODE_REFUSED, { twoFactor: false })).toBe(CODE_REFUSED);
    expect(plainRecoveryError('Current password is not correct', { twoFactor: true })).toBe('Current password is not correct');
    expect(plainRecoveryError(undefined, { twoFactor: true })).toBe('');
  });

  it('has every wizard answer in all 7 languages', () => {
    const keys = [PASSWORD_TOO_LONG, SETUP_TOKEN_WRONG, TOKEN_REFUSED, 'Current password is not correct', RECOVERY_CODE_REFUSED, CODE_REFUSED,
      'username must be 32 characters or fewer'];
    for (const [code, map] of Object.entries({ de, es, fr, it: itLoc, ja, nl, pt })) {
      for (const k of keys) {
        expect(typeof map[k], `${code} is missing: ${k}`).toBe('string');
        expect(map[k].length, `${code} is empty: ${k}`).toBeGreaterThan(0);
        expect(map[k], `${code} is not translated: ${k}`).not.toBe(k);
      }
    }
  });
});

describe('the setup link Vibarr prints at its first start', () => {
  afterEach(() => vi.unstubAllGlobals());
  const open = (hash) => {
    const replaceState = vi.fn();
    vi.stubGlobal('window', { location: { hash, pathname: '/vibarr/', search: '?lang=de' }, history: { replaceState } });
    return { token: takeSetupToken(), replaceState };
  };

  it('hands over the token and clears it from the address bar', () => {
    const { token, replaceState } = open('#setup=a%20b%2Bc%23d%2F0123456789');
    expect(token).toBe('a b+c#d/0123456789');
    expect(replaceState).toHaveBeenCalledWith(null, '', '/vibarr/?lang=de');
  });

  it('leaves every other address alone', () => {
    for (const hash of ['', '#home', '#settings/setup', '#setup']) {
      const { token, replaceState } = open(hash);
      expect(token).toBe('');
      expect(replaceState).not.toHaveBeenCalled();
    }
  });

  it('ignores a broken link', () => {
    expect(open('#setup=%E0%A4%A').token).toBe('');
  });
});
