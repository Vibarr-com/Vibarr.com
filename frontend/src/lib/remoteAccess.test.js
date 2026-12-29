import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import RemoteAccessCard from '../components/RemoteAccessCard.svelte';
import es from './locales/es.js';
import {
  CHECK_TITLES, DETAIL_TEXT, STATE_VIEW, STATUS_LABELS, checkLine, checkTitle, leadCheck, nextStep, normalizeReport,
} from './remoteAccess.js';

const tf = (text, values = {}) => text.replace(/\{(\w+)\}/g, (all, k) => (k in values ? String(values[k]) : all));
const check = (id, status, detail_key, params = {}) => ({ id, status, detail_key, params });
const line = (status, detailKey, params = {}) => checkLine({ status, detailKey, params }, tf, () => '2h ago');

describe('reading the server answer', () => {
  it('survives an empty or damaged answer', () => {
    for (const raw of [null, undefined, {}, { checks: 'no' }, { checks: [null, {}, { id: 'dns', status: 'odd' }] }, { state: 'constructor' }]) {
      const r = normalizeReport(raw);
      expect(r.state).toBe('unknown');
      expect(r.checkedAt).toBe(0);
      expect(r.checks.every((c) => c.status === 'skip')).toBe(true);
    }
  });

  it('puts problems first and keeps the server order inside each status', () => {
    const r = normalizeReport({ checks: [
      check('listen', 'ok'), check('dns', 'skip'), check('tls', 'warn'), check('range', 'ok'), check('self_request', 'fail'), check('listen', 'fail'),
    ] });
    expect(r.checks.map((c) => c.id)).toEqual(['self_request', 'tls', 'listen', 'range', 'dns']);
  });

  it('treats a missing or zero time as never tested', () => {
    expect(normalizeReport({ checked_at: '' }).checkedAt).toBe(0);
    expect(normalizeReport({ checked_at: '0001-01-01T00:00:00Z' }).checkedAt).toBe(0);
    expect(normalizeReport({ checked_at: '2026-01-02T03:04:05Z' }).checkedAt).toBeGreaterThan(0);
  });
});

describe('the cause named in the banner', () => {
  const lead = (state, ...checks) => leadCheck(normalizeReport({ state, checks }))?.id ?? null;

  it.each([
    ['certificate before the failed request it caused', 'tls', 'unreachable', check('self_request', 'fail'), check('tls', 'fail')],
    ['shared provider address before a closed port', 'cgnat', 'unreachable', check('self_request', 'fail'), check('cgnat', 'fail')],
    ['a failure before an earlier warning', 'self_request', 'unreachable', check('dns', 'warn'), check('self_request', 'fail')],
    ['a home address before the container reminder', 'dns', 'home_only', check('container', 'warn'), check('dns', 'warn')],
    ['nothing when it works', null, 'reachable', check('container', 'warn')],
    ['nothing when unsure', null, 'unknown', check('container', 'warn')],
  ])('%s', (_name, want, state, ...checks) => {
    expect(lead(state, ...checks)).toBe(want);
  });
});

describe('sentences', () => {
  it('fills in the values', () => {
    expect(line('fail', 'self_request_timeout', { port: 443 })).toContain('No answer on port 443.');
    expect(line('fail', 'trusted_proxy_missing', { address: '192.0.2.5' })).toContain('192.0.2.5');
    expect(line('ok', 'outside_evidence_ok', { at: '2026-01-02T03:04:05Z', kind: 'stream' })).toBe('Last visit from outside: 2h ago (a video).');
  });

  it('uses the general line for an unknown key or a missing value', () => {
    const general = line('fail', 'something_new');
    expect(general).toMatch(/found a problem/);
    expect(line('fail', 'self_request_timeout')).toBe(general);
    expect(line('fail', 'constructor')).toBe(general);
    expect(checkTitle('something_new')).toBe('Other check');
  });

  it('never shows a raw placeholder', () => {
    const params = {
      port: 443, app_port: 9705, host: 'media.example.com', address: '192.0.2.5', status: 502, days: 9,
      tested_mb: 101, limit_mb: 100, at: '2026-01-02T03:04:05Z', kind: 'page',
    };
    for (const key of Object.keys(DETAIL_TEXT)) {
      expect(line('warn', key, params), key).not.toMatch(/[{}]|undefined|This may cause trouble/);
    }
  });

  it('has every text in the locale files', () => {
    const card = readFileSync(fileURLToPath(new URL('../components/RemoteAccessCard.svelte', import.meta.url)), 'utf8');
    const texts = [
      ...[...card.matchAll(/\btf?\('([^']+)'/g)].map((m) => m[1]),
      ...Object.values(DETAIL_TEXT).flat(), ...Object.values(CHECK_TITLES), ...Object.values(STATUS_LABELS),
      ...Object.values(STATE_VIEW).flatMap((v) => [v.title, v.text]),
    ];
    expect(texts.filter((s) => !(s in es))).toEqual([]);
  });

  it('offers the matching setting only for a problem', () => {
    expect(nextStep({ status: 'fail', detailKey: 'trusted_proxy_missing' }).target).toBe('host-trusted-proxies');
    expect(nextStep({ status: 'fail', detailKey: 'cgnat_shared_address' }).target).toBe('secure-tunnel-settings');
    expect(nextStep({ status: 'ok', detailKey: 'trusted_proxy_ok' })).toBe(null);
  });
});

describe('the card', () => {
  const show = (initial) => render(RemoteAccessCard, { props: { initial } }).body;

  it('shows the state, the cause and a status word for every check', () => {
    const html = show({
      state: 'unreachable', checked_at: '2026-01-02T03:04:05Z', public_url: 'https://media.example.com',
      checks: [check('listen', 'ok', 'listen_ok', { port: 9705 }), check('self_request', 'fail', 'self_request_refused', { port: 443 })],
    });
    expect(html).toContain('Not reachable');
    expect(html).toContain('Nothing answers on port 443.');
    expect(html).toContain('https://media.example.com');
    expect(html).toContain('Failed');
    expect(html).toContain('Test again');
  });

  it('asks for a first test when none ran yet', () => {
    const html = show({ state: 'unknown', checked_at: '', checks: [] });
    expect(html).toContain('Not tested yet');
    expect(html).toContain('Test now');
    expect(html).not.toContain('Last checked');
  });

  it('names the missing address instead of asking for a test that has nothing to test', () => {
    const html = show({
      state: 'home_only', checked_at: '',
      checks: [check('container', 'warn', 'container_check_port', { port: 9705 }), check('dns', 'skip', 'dns_no_address')],
    });
    expect(html).toContain('Works at home only');
    expect(html.indexOf('No public address is entered yet.')).toBeLessThan(html.indexOf('Publish port 9705'));
    expect(html).not.toContain('Not tested yet');
  });
});
