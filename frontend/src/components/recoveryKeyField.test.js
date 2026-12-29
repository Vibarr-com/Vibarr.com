import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const read = (name) => fs.readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');
const RECOVERY_KEY = 'word-word-word-word-word-word-42';

describe('signing in with the recovery key', () => {
  for (const [file, id] of [['./LoginView.svelte', 'app-input-3'], ['./ConnectionStatus.svelte', 'cs-signin-otp']]) {
    it(`${file} has a code field that takes the whole key`, () => {
      const src = read(file);
      const input = src.match(new RegExp(`<input\\s+id="${id}"[\\s\\S]*?/>`))[0];
      const max = input.match(/maxlength="(\d+)"/);
      expect(max ? Number(max[1]) : Infinity).toBeGreaterThanOrEqual(80);
      expect(input).not.toContain('inputmode="numeric"');
      expect(src).toContain("t('Authenticator code or recovery key')");
    });
  }

  it('tells the person two-factor is off after signing in again on an open page', async () => {
    const src = read('./ConnectionStatus.svelte');
    const handler = src.match(/\n {2}async function signIn\([\s\S]*?\n {2}}\n/)[0];
    const run = async (recoveredWithKey) => {
      const login = vi.fn(async () => ({ ok: true, recoveredWithKey }));
      const ui = { notice: '' };
      await new Function('session', 'connection', 'ui', 'fetch', 'sameAccount', 'otp', `
        let username = 'owner', password = 'test-password', needsOtp = true, busy = false, error = '';
        const t = (s) => s;
        ${handler}
        return signIn({ preventDefault() {} });
      `)({ user: {}, login }, { signedIn() {} }, ui, async () => ({ json: async () => ({ user: {} }) }), () => true, ` ${RECOVERY_KEY} `);
      return { sent: login.mock.calls[0][0].totp_code, notice: ui.notice };
    };
    const withKey = await run(true);
    expect(withKey.sent).toBe(RECOVERY_KEY);
    expect(withKey.notice).toContain('Two-factor authentication has been turned off');
    expect((await run(false)).notice).toBe('');
  });
});
