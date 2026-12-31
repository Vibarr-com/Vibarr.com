import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./SetupWizard.svelte', import.meta.url)), 'utf8');
const phoneStart = source.indexOf('@media (max-width: 820px)');
const phone = source.slice(phoneStart).split('\n  }\n')[0];

function phoneRule(selector) {
  const at = phone.indexOf(`\n    ${selector} {`);
  return at < 0 ? '' : phone.slice(at, phone.indexOf('}', at));
}

describe('setup on a phone', () => {
  it('keeps the language picker and the copy buttons tall enough to tap', () => {
    expect(phoneRule('.rail-lang')).toMatch(/min-height:\s*40px/);
    expect(phoneRule('.copy-emerald, .sm-copy')).toMatch(/min-height:\s*40px/);
  });

  it('moves a long step name to its own line instead of cutting it off', () => {
    expect(phoneRule('.rail-brand')).toMatch(/flex-wrap:\s*wrap/);
  });
});

describe('sign-in choices', () => {
  it('lets a long badge drop under the title instead of sticking out of its card', () => {
    const rule = source.slice(source.indexOf('\n  .auth-tile-top {')).split('}')[0];
    expect(rule).toMatch(/flex-wrap:\s*wrap/);
  });
});

describe('recovery key step', () => {
  it('offers a way back to the earlier choices', () => {
    const block = source.slice(source.indexOf('{:else if step === 5}')).split('\n        {:else}\n')[0];
    expect(block).toMatch(/onclick=\{\(\) => \(step = 4\)\}[^\n]*t\('Back'\)/);
  });
});

describe('recovery key wording', () => {
  const block = source.slice(source.indexOf('{:else if step === 5}')).split('\n        {:else}\n')[0];

  it('never says the key brings back a lost password', () => {
    expect(source).not.toContain('only way');
    expect(source).not.toContain('if you lose your password or 2FA device');
    expect(block).toContain("sign in with your password and this key instead of the 6-digit code.')");
  });

  it('names the reset file and defaults local file reset to off with a warning when enabled', () => {
    expect(source).toContain('let allowOwnerResetFile = $state(false);');
    expect(block).toContain('id="setup-allow-owner-reset-file"');
    expect(block).toContain('name="setup_allow_owner_reset_file"');
    expect(block).toContain('<code class="rec-file">reset-owner-password</code>');
    expect(block).toContain('{#if allowOwnerResetFile}');
    expect(block).toContain("t('Security warning:')");
    expect(source).toContain('owner_reset_file_enabled: allowOwnerResetFile,');
  });

  it('asks for a key only when two-factor sign-in is on', () => {
    expect(block).toMatch(/disabled=\{totpVerified && !recoveryKey\}/);
    const at = source.indexOf('async function loadRecoveryKey()');
    expect(source.slice(at, source.indexOf('await fetch(', at))).toMatch(/if \(!totpVerified \|\|/);
  });
});

describe('recovery key without a password session', () => {
  function recovery(status, body) {
    const at = source.indexOf('async function loadRecoveryKey()');
    const fn = source.slice(at, source.indexOf('\n  }\n', at) + 4);
    return new Function('fetch', `
      const t = (s) => s;
      const plainRecoveryError = (s) => s;
      let recoveryKey = '', recoveryLoading = false, recoveryError = '', recoveryPassword = '';
      let recoveryOtp = '123456', totpVerified = true, recoveryRefused = false;
      ${fn}
      return { run: loadRecoveryKey, refused: () => recoveryRefused };
    `)(async () => ({ ok: status === 200, status, json: async () => body }));
  }

  it('can be skipped when the server refuses to make a key for this sign-in', async () => {
    const w = recovery(403, { detail: 'Sign in with a password session to generate a recovery key' });
    await w.run();
    expect(w.refused()).toBe(true);
    const block = source.slice(source.indexOf('{:else if step === 5}')).split('\n        {:else}\n')[0];
    expect(block).toMatch(/\{#if totpVerified && !recoveryKey && recoveryRefused\}\s*<button[^\n]*onclick=\{goFinish\}>\{t\('Skip for now'\)\}/);
  });

  it('cannot be skipped after a wrong code or once a key is made', async () => {
    const wrong = recovery(403, { detail: 'wrong code', code: 'reconfirm_failed' });
    await wrong.run();
    expect(wrong.refused()).toBe(false);
    const made = recovery(200, { recovery_key: 'a-b-c' });
    await made.run();
    expect(made.refused()).toBe(false);
  });
});

describe('locking off desktop mode', () => {
  it('says the lock is final instead of naming ways back that do not exist', () => {
    const label = source.slice(source.indexOf('for="setup-lock-desktop-off"')).split('</label>')[0];
    expect(label).not.toMatch(/re-running Setup|VIBARR_DISABLE_DESKTOP/);
    expect(label).toContain('cannot be turned on again after setup');
  });
});

describe('desktop mode preview', () => {
  it('shows the whole language picker in the narrow side rail', () => {
    const rule = source.slice(source.indexOf('\n  .setup-shell-frame.os-window .rail-brand {')).split('}')[0];
    expect(rule).toMatch(/flex-wrap:\s*wrap/);
  });
});
