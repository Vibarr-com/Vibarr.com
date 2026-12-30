import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import ConnectionStatus, { holdSignInPrompt, sameAccount } from './ConnectionStatus.svelte';
import { connection } from '../lib/connection.svelte.js';
import { session } from '../lib/stores/workspace.svelte.js';

const dialogShown = () => render(ConnectionStatus).body.includes('cs-signin-title');

afterEach(() => {
  holdSignInPrompt(false);
  connection.signedOut = false;
  session.authenticated = false;
});

describe('signed-out dialog', () => {
  it('shows when the session ended under an open page', () => {
    session.authenticated = true;
    expect(dialogShown()).toBe(false);
    connection.signedOut = true;
    expect(dialogShown()).toBe(true);
  });

  it('stays away while the desktop lock owns the sign-in, and returns when the lock lets go', () => {
    session.authenticated = true;
    connection.signedOut = true;
    holdSignInPrompt(true);
    expect(dialogShown()).toBe(false);
    holdSignInPrompt(false);
    expect(dialogShown()).toBe(true);
  });
});

describe('signing in again in the dialog', () => {
  const member = { id: 7, username: 'sam', role: 'member', max_rating: '', can_stream_ondemand: true, can_download: false };

  it('keeps the page only for the same account with the same role and limits', () => {
    expect(sameAccount(member, { ...member })).toBe(true);
    expect(sameAccount(member, { ...member, id: 8 })).toBe(false);
    expect(sameAccount(null, member)).toBe(false);
    expect(sameAccount(member, undefined)).toBe(false);
  });

  it('reloads when the owner changed this account while it was signed out', () => {
    expect(sameAccount({ ...member, role: 'owner' }, member)).toBe(false);
    expect(sameAccount(member, { ...member, role: 'kid' })).toBe(false);
    expect(sameAccount(member, { ...member, max_rating: 'PG' })).toBe(false);
    expect(sameAccount(member, { ...member, can_stream_ondemand: false })).toBe(false);
    expect(sameAccount(member, { ...member, can_download: true })).toBe(false);
  });

  it('uses that check before it keeps the page', () => {
    const src = fs.readFileSync(fileURLToPath(new URL('./ConnectionStatus.svelte', import.meta.url)), 'utf8');
    expect(src).toMatch(/if \(sameAccount\(before, st\?\.user\)\) \{\s*connection\.signedIn\(\);/);
    expect(src).toContain('const before = session.user;');
  });
});
