import { describe, it, expect } from 'vitest';
import { buildClientURL, clientKindLabel, editFormFor, formatClientMeta, isAuthRejected, retiredClients } from './downloadClients.js';

describe('buildClientURL', () => {
  it('builds an encrypted built-in Usenet URL with a clamped connection count', () => {
    expect(buildClientURL({ host: ' news.example.com ', port: 563, tls: true, conns: 250 }))
      .toBe('nntps://news.example.com:563?conns=100');
  });

  it('falls back to the plain or TLS default port and 12 connections', () => {
    expect(buildClientURL({ host: 'news.example.com', port: '', tls: false, conns: '' }))
      .toBe('nntp://news.example.com:119?conns=12');
    expect(buildClientURL({ host: 'news.example.com', port: 0, tls: true, conns: 8 }))
      .toBe('nntps://news.example.com:563?conns=8');
  });

  it('returns an empty URL for a built-in provider without a host', () => {
    expect(buildClientURL({ host: '  ', port: 563, tls: true, conns: 12 })).toBe('');
  });
});

describe('editFormFor', () => {
  it('carries whether the provider is switched on', () => {
    expect(editFormFor({ kind: 'vibarr_usenet', name: 'Off', base_url: 'nntps://news.example.com:563', enabled: false }).enabled).toBe(false);
    expect(editFormFor({ kind: 'vibarr_usenet', name: 'On', base_url: 'nntps://news.example.com:563', enabled: true }).enabled).toBe(true);
  });

  it('reads host, port, TLS and connections back from a built-in Usenet URL', () => {
    const form = editFormFor({ kind: 'vibarr_usenet', name: 'Main', base_url: 'nntps://news.example.com:443?conns=20', username: 'me' });
    expect(form).toMatchObject({ kind: 'vibarr_usenet', name: 'Main', user: 'me', category: 'vibarr', tls: true, host: 'news.example.com', port: 443, conns: 20 });
  });

  it('keeps safe defaults when the saved URL does not parse', () => {
    const form = editFormFor({ kind: 'vibarr_usenet', name: 'Bad', base_url: 'not a url' });
    expect(form).toMatchObject({ kind: 'vibarr_usenet', name: 'Bad', url: 'not a url', user: '', category: 'vibarr', tls: true, port: 563, conns: 12 });
  });
});

describe('formatClientMeta', () => {
  it('summarizes built-in Usenet providers and built-in BitTorrent', () => {
    expect(formatClientMeta({ kind: 'vibarr_usenet', base_url: 'nntp://news.example.com?conns=4' })).toBe('news.example.com:119 · Plain NNTP · 4 conns');
    expect(formatClientMeta({ kind: 'vibarr_torrent', base_url: 'vibarr://torrent' })).toBe('Built-In BitTorrent Engine · VPN Guard');
  });
});

describe('isAuthRejected', () => {
  it('spots rejected sign-ins only on failed tests', () => {
    expect(isAuthRejected({ ok: false, detail: 'NNTP 481 Authentication failed' })).toBe(true);
    expect(isAuthRejected({ ok: false, detail: 'connection refused' })).toBe(false);
    expect(isAuthRejected({ ok: true, detail: '401' })).toBe(false);
    expect(isAuthRejected(null)).toBe(false);
  });
});

describe('clientKindLabel', () => {
  it('names the built-in downloaders in plain words instead of their internal kind', () => {
    expect(clientKindLabel('vibarr_usenet')).toBe('Built-In Usenet');
    expect(clientKindLabel('vibarr_torrent')).toBe('Built-In Torrents');
    expect(clientKindLabel('other')).toBe('OTHER');
  });
});

describe('retiredClients', () => {
  it('lists entries an older version saved for download apps Vibarr no longer uses', () => {
    const list = [
      { id: 1, kind: 'vibarr_usenet', name: 'Primary' },
      { id: 2, kind: 'sabnzbd', name: 'Home SAB' },
      { id: 3, kind: 'vibarr_torrent', name: 'Torrent' },
      { id: 4, kind: 'qBittorrent', name: 'qb' },
    ];
    expect(retiredClients(list)).toEqual([
      { id: 2, name: 'Home SAB', label: 'SABnzbd', torrent: false },
      { id: 4, name: 'qb', label: 'qBittorrent', torrent: true },
    ]);
    expect(retiredClients([])).toEqual([]);
    expect(retiredClients(null)).toEqual([]);
  });
});
