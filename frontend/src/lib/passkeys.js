// Every browser passkey call lives here (W3C Web Authentication, section 5).
import { t } from './i18n.svelte.js';

function toBase64url(buffer) {
  const bytes = new Uint8Array(buffer);
  let text = '';
  for (const b of bytes) text += String.fromCharCode(b);
  return btoa(text).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function fromBase64url(text) {
  const padded = text.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (text.length % 4)) % 4);
  const raw = atob(padded);
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i += 1) bytes[i] = raw.charCodeAt(i);
  return bytes.buffer;
}

// Why this browser tab cannot use passkeys, or '' when it can.
export function passkeyBlocker() {
  if (typeof window === 'undefined') return 'unsupported';
  if (!window.isSecureContext) return 'insecure';
  if (!window.PublicKeyCredential || !navigator.credentials) return 'unsupported';
  return '';
}

export function passkeyBlockerMessage(blocker) {
  if (blocker === 'insecure') {
    return t('Passkeys need a secure address: open Vibarr at its https address, or at http://localhost on the computer it runs on.');
  }
  if (blocker === 'unsupported') return t('This browser does not support passkeys.');
  return '';
}

function promptErrorMessage(err) {
  switch (err?.name) {
    case 'NotAllowedError':
      return t('The passkey prompt was cancelled or timed out.');
    case 'InvalidStateError':
      return t('This device already has a passkey for this account.');
    case 'SecurityError':
      return t('Passkeys are not available at this address');
    case 'NotSupportedError':
    case 'ConstraintError':
      return t('This device has no passkey or security key that fits.');
    case 'AbortError':
      return t('The passkey prompt was closed.');
    default:
      return t('The passkey did not work. Try again.');
  }
}

async function postJSON(path, body) {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body ?? {}),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(t(data.detail || 'The passkey did not work. Try again.'));
  return data;
}

function credentialToJSON(cred) {
  const r = cred.response;
  const out = { id: cred.id, rawId: toBase64url(cred.rawId), type: cred.type, response: { clientDataJSON: toBase64url(r.clientDataJSON) } };
  if (r.attestationObject) out.response.attestationObject = toBase64url(r.attestationObject);
  if (r.authenticatorData) out.response.authenticatorData = toBase64url(r.authenticatorData);
  if (r.signature) out.response.signature = toBase64url(r.signature);
  if (r.userHandle) out.response.userHandle = toBase64url(r.userHandle);
  return out;
}

async function prompt(run) {
  try {
    return await run();
  } catch (err) {
    throw new Error(promptErrorMessage(err));
  }
}

export async function passkeyStatus() {
  const res = await fetch('/api/v1/auth/passkeys/status?origin=' + encodeURIComponent(window.location.origin));
  if (!res.ok) return { available: false, enrolled_here: false, enrolled: false };
  return res.json();
}

export async function listPasskeys() {
  const res = await fetch('/api/v1/auth/passkeys?origin=' + encodeURIComponent(window.location.origin));
  const data = await res.json().catch(() => ({}));
  if (!res.ok) return { refused: t(data.detail || 'The passkey did not work. Try again.'), items: [] };
  return data;
}

export async function addPasskey({ password, totpCode, name }) {
  const opts = await postJSON('/api/v1/auth/passkeys/register/begin', { password, totp_code: totpCode });
  const pk = opts.publicKey;
  const publicKey = {
    ...pk,
    challenge: fromBase64url(pk.challenge),
    user: { ...pk.user, id: fromBase64url(pk.user.id) },
    excludeCredentials: (pk.excludeCredentials || []).map((c) => ({ ...c, id: fromBase64url(c.id) })),
  };
  const cred = await prompt(() => navigator.credentials.create({ publicKey }));
  return postJSON('/api/v1/auth/passkeys/register/finish', { ceremony: opts.ceremony, name, credential: credentialToJSON(cred) });
}

export async function signInWithPasskey() {
  const opts = await postJSON('/api/v1/auth/passkeys/login/begin');
  const publicKey = { ...opts.publicKey, challenge: fromBase64url(opts.publicKey.challenge) };
  const cred = await prompt(() => navigator.credentials.get({ publicKey }));
  return postJSON('/api/v1/auth/passkeys/login/finish', { ceremony: opts.ceremony, credential: credentialToJSON(cred) });
}

export async function renamePasskey(id, name) {
  const res = await fetch('/api/v1/auth/passkeys/' + id, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name }),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(t(data.detail || 'The passkey did not work. Try again.'));
  return data;
}

export async function removePasskey(id) {
  const res = await fetch('/api/v1/auth/passkeys/' + id, { method: 'DELETE' });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(t(data.detail || 'The passkey did not work. Try again.'));
  return data;
}

// How many saved passkeys would stop working if the trusted origins became this list.
// Returns null if the check fails so callers can warn instead of silently skipping confirmation.
export async function passkeysLostByAddressChange(trustedOrigins) {
  const res = await fetch('/api/v1/auth/passkeys/address-impact', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ trusted_origins: trustedOrigins }),
  });
  if (!res.ok) return null;
  const data = await res.json().catch(() => null);
  return typeof data?.passkeys === 'number' ? data.passkeys : null;
}
