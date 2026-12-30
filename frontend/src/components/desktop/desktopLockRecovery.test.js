import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopLockScreen.svelte', import.meta.url)), 'utf8');
const RECOVERY_KEY = 'word-word-word-word-word-word-42';

// Runs the lock screen's own unlock code with a filled-in form.
function unlock(reply) {
  const fetchMock = vi.fn(async () => ({ ok: true, json: async () => reply }));
  const onUnlock = vi.fn();
  const handler = source.match(/\n {2}async function handleUnlock\([\s\S]*?\n {2}}\n/)[0];
  const run = new Function('fetch', 'onUnlock', 'otp', `
    let username = 'owner', password = 'test-password', needs2FA = true, busy = false, err = '', recovered = false;
    const t = (s) => s;
    ${handler}
    return async () => { await handleUnlock({ preventDefault() {} }); return { recovered, err }; };
  `)(fetchMock, onUnlock, RECOVERY_KEY);
  return { run, fetchMock, onUnlock };
}

describe('unlocking the desktop with the recovery key', () => {
  it('has a code field that takes the whole key', () => {
    const input = source.match(/<input\s+id="desktop-lock-otp"[\s\S]*?\/>/)[0];
    const max = input.match(/maxlength="(\d+)"/);
    expect(max ? Number(max[1]) : Infinity).toBeGreaterThanOrEqual(80);
    expect(input).not.toContain('inputmode="numeric"');
    expect(source).toContain("t('Authenticator code or recovery key')");
  });

  it('sends the key unchanged and says two-factor is now off before unlocking', async () => {
    const { run, fetchMock, onUnlock } = unlock({ recovered_with_key: true });
    const after = await run();
    expect(JSON.parse(fetchMock.mock.calls[0][1].body).totp_code).toBe(RECOVERY_KEY);
    expect(after.recovered).toBe(true);
    expect(onUnlock).not.toHaveBeenCalled();
    expect(source).toMatch(/\{#if recovered\}[\s\S]*Two-factor authentication has been turned off[\s\S]*onclick=\{\(\) => onUnlock\?\.\(\)\}/);
  });

  it('unlocks at once with an ordinary code', async () => {
    const { run, onUnlock } = unlock({});
    expect((await run()).recovered).toBe(false);
    expect(onUnlock).toHaveBeenCalledTimes(1);
  });
});
