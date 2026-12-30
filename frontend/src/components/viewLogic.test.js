import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

const source = (name) => readFileSync(new URL(`./${name}`, import.meta.url), 'utf8');

// Cuts one statement out of a component's script, from its first words to the end of its outer braces.
function cut(src, start) {
  const from = src.indexOf(start);
  if (from < 0) throw new Error(`not found: ${start}`);
  let depth = 0;
  for (let i = src.indexOf('{', from); i < src.length; i += 1) {
    if (src[i] === '{') depth += 1;
    if (src[i] === '}' && --depth === 0) return src.slice(from, i + 1);
  }
  throw new Error(`not closed: ${start}`);
}

describe('Settings: leaving General', () => {
  function settings() {
    const src = source('SettingsView.svelte');
    const props = src.slice(src.indexOf('let tab = $state'), src.indexOf('const tabMeta'));
    return new Function(`
      const $state = (v) => v;
      const untrack = (fn) => fn();
      let effect;
      const $effect = (fn) => { effect = fn; };
      let initialTab = 'general';
      const router = { route: 'system-general' };
      let saved = { instance_name: 'Home' };
      let draft = { instance_name: 'Edited' };
      let tmdbInput = 'typed';
      let fieldErrors = {};
      ${props}
      ${cut(src, 'function discardGeneral()')}
      return {
        go(next) { router.route = 'config-' + next; initialTab = next; effect(); },
        goInPane(next) { initialTab = next; effect(); },
        get state() { return { tab, name: draft.instance_name, tmdbInput }; },
      };
    `)();
  }

  it('drops the unsaved edits when another tab opens', () => {
    const s = settings();
    s.go('indexers');
    expect(s.state).toEqual({ tab: 'indexers', name: 'Home', tmdbInput: '' });
  });

  it('keeps the edits in the split pane, which changes tabs without asking', () => {
    const s = settings();
    s.goInPane('indexers');
    expect(s.state).toEqual({ tab: 'indexers', name: 'Edited', tmdbInput: 'typed' });
  });

  it('keeps the edits while General stays open', () => {
    const s = settings();
    s.go('general');
    expect(s.state).toEqual({ tab: 'general', name: 'Edited', tmdbInput: 'typed' });
  });
});

describe('Setup wizard: two-factor step', () => {
  function wizard(ok) {
    const src = source('SetupWizard.svelte');
    return new Function('fetch', `
      const t = (s) => s;
      let step = 2;
      let error = '';
      let verifying2FA = false;
      let totpVerified = false;
      let totpSecret = 'SECRET';
      let qrDataURL = 'data:image/png;base64,AA';
      let otpCode = '123456';
      let recoveryPassword = 'typed at step 1';
      ${cut(src, 'async function verify2FA(e)')}
      return {
        verify: () => verify2FA({ preventDefault() {} }),
        get state() { return { step, totpVerified, totpSecret, qrDataURL, otpCode, recoveryPassword }; },
      };
    `)(async () => ({ ok, json: async () => ({}) }));
  }

  it('forgets the secret, the QR code and the password once the code is accepted', async () => {
    const w = wizard(true);
    await w.verify();
    expect(w.state).toEqual({ step: 3, totpVerified: true, totpSecret: '', qrDataURL: '', otpCode: '', recoveryPassword: '' });
  });

  it('keeps them after a wrong code, so the owner can try again', async () => {
    const w = wizard(false);
    await w.verify();
    expect(w.state).toMatchObject({ step: 2, totpVerified: false, totpSecret: 'SECRET', recoveryPassword: 'typed at step 1' });
  });

  it('shows that two-factor is on instead of asking for it again', () => {
    const src = source('SetupWizard.svelte');
    const step2 = src.slice(src.indexOf('{:else if step === 2'), src.indexOf('{:else if step === 3}'));
    const on = step2.slice(0, step2.indexOf('{:else if step === 2}'));
    expect(on).toContain('step === 2 && totpVerified');
    expect(on).toContain("t('Two-factor authentication enabled.')");
    expect(on).not.toMatch(/totpSecret|qrDataURL|recoveryPassword|otpCode/);
  });
});

describe('Activity History: events that arrive while scrolled down', () => {
  function history() {
    const src = source('HistoryView.svelte');
    return new Function(`
      const $state = (v) => v;
      const window = { scrollY: 500 };
      const matchesActiveFilters = () => true;
      let liveTail = true;
      let nextBeforeId = 0;
      let items = [{ id: 1 }];
      let reloads = 0;
      const loadFirstPage = () => { reloads += 1; };
      ${src.slice(src.indexOf('let pendingNew'), src.indexOf('let unsubSSE'))}
      ${cut(src, 'const onEv = (e) =>')}
      ${cut(src, 'function flushPending()')}
      return {
        arrive(n) { for (let i = 0; i < n; i += 1) onEv({ data: JSON.stringify({ id: 2 + i }) }); },
        flush: flushPending,
        get state() { return { shown: items.length, reloads }; },
      };
    `)();
  }

  it('reloads the list when more arrived than were kept, so none are missing', () => {
    const h = history();
    h.arrive(101);
    h.flush();
    expect(h.state).toEqual({ shown: 1, reloads: 1 });
  });

  it('adds them on top when all were kept', () => {
    const h = history();
    h.arrive(100);
    h.flush();
    expect(h.state).toEqual({ shown: 101, reloads: 0 });
  });
});
