import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';
import es from '../lib/locales/es.js';

// There is no DOM here, so each test runs the component's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./UsersView.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

function functionSource(name) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
  return node ? source.slice(node.start, node.end) : '';
}

function run(names, state) {
  const ctx = vm.createContext({
    Number, Math, JSON, Date, Set, URL, clearTimeout, setTimeout, encodeURIComponent,
    t: (s) => s,
    tf: (s, v) => s.replace(/\{(\w+)\}/g, (_, k) => v[k]),
    notices: [],
    ...state,
  });
  ctx.onNotice = (m) => ctx.notices.push(m);
  vm.runInContext(names.map(functionSource).join('\n'), ctx);
  return ctx;
}

const reply = (status, body) => ({ ok: status >= 200 && status < 300, status, json: async () => body });

describe('library titles approved for a child', () => {
  // The server lists picks only; approvals stored by title id are never sent back.
  function open() {
    const picks = [];
    const titleIds = new Set();
    const calls = [];
    const library = [{ id: 7, title: 'Old Film', year: 1960, media_type: 'movie', tmdb_id: 700 }];
    const fetch = async (url, opts = {}) => {
      const method = opts.method || 'GET';
      if (method !== 'GET') calls.push(`${method} ${url}`);
      const body = opts.body ? JSON.parse(opts.body) : null;
      if (method === 'POST' && url === '/api/v1/users/3/allowlist') {
        picks.push({ id: 1, ...body });
        titleIds.add(7);
      } else if (method === 'POST' && url === '/api/v1/users/3/title-allowlist') {
        titleIds.add(body.title_id);
      } else if (method === 'DELETE' && url === '/api/v1/users/3/title-allowlist/7') {
        titleIds.delete(7);
        picks.length = 0;
      }
      return reply(200, method === 'GET' ? [...picks] : {});
    };
    const ctx = run(['isLibraryTitleAllowed', 'openAllowlist', 'toggleLibraryAllowed'], {
      fetch, library, libraryTitles: library, libraryLoadedFor: '', libraryLoading: false, allowlist: [], allowedTitleIds: new Set(),
      allowlistSeq: 0, searchSeq: 0, searchTimer: 0, libraryTimer: 0, allowlistBusy: false, activeKid: null,
      loadUsers: async () => {}, loadLibraryForAllowlist: async () => {},
    });
    return { ctx, calls, titleIds, item: library[0] };
  }

  it('stay marked after reopening the panel, so the next click takes the title away', async () => {
    const { ctx, calls, titleIds, item } = open();
    const kid = { id: 3, username: 'sam' };
    await ctx.openAllowlist(kid);
    await ctx.toggleLibraryAllowed(item);
    expect(titleIds.has(7)).toBe(true);

    await ctx.openAllowlist(kid);
    expect(ctx.isLibraryTitleAllowed(item)).toBe(true);
    await ctx.toggleLibraryAllowed(item);
    expect(calls.at(-1)).toBe('DELETE /api/v1/users/3/title-allowlist/7');
    expect(titleIds.has(7)).toBe(false);
    expect(ctx.isLibraryTitleAllowed(item)).toBe(false);
  });

  it('without a TMDB id are still approved by library title', async () => {
    const { ctx, calls } = open();
    await ctx.openAllowlist({ id: 3, username: 'sam' });
    await ctx.toggleLibraryAllowed({ id: 7, title: 'Home Video', media_type: 'movie', tmdb_id: 0 });
    expect(calls).toEqual(['POST /api/v1/users/3/title-allowlist']);
  });
});

describe('bedtime and daily limit', () => {
  const stored = { enabled: true, start_hhmm: '21:00', end_hhmm: '07:00', daily_limit_min: 90, tz: 'America/New_York' };

  async function save(curfew, edit) {
    const bodies = [];
    const ctx = run(['parseUserCurfew', 'openManageUser', 'saveManageUser'], {
      Intl: { DateTimeFormat: () => ({ resolvedOptions: () => ({ timeZone: 'Europe/London' }) }) },
      fetch: async (_url, opts) => { bodies.push(JSON.parse(opts.body)); return reply(200, {}); },
      savingManage: false, canChangeManageRole: true, onDemandEnabled: true, loadUsers: async () => {},
    });
    ctx.openManageUser({ id: 3, username: 'sam', role: 'kid', curfew_json: JSON.stringify(curfew) });
    Object.assign(ctx, edit);
    await ctx.saveManageUser({ preventDefault() {} });
    const raw = bodies[0].curfew_json;
    return raw === undefined ? undefined : JSON.parse(raw);
  }

  it('are left alone when only another setting changes', async () => {
    expect(await save(stored, { manageQuota: 4 })).toBeUndefined();
  });

  it('keep their time zone when the hours are changed from somewhere else', async () => {
    expect(await save(stored, { manageCurfewStart: '20:30' })).toEqual({ ...stored, start_hhmm: '20:30' });
  });

  it('start in the time zone of the owner who first turns them on', async () => {
    expect(await save({}, { manageCurfewEnabled: true })).toEqual({ ...stored, daily_limit_min: 0, tz: 'Europe/London' });
  });

  it('allow a daily limit without a bedtime, and show it that way again', async () => {
    const saved = await save(stored, { manageCurfewStart: '', manageCurfewWake: '' });
    expect(saved).toEqual({ ...stored, start_hhmm: '', end_hhmm: '' });
    const ctx = run(['parseUserCurfew'], {});
    expect(ctx.parseUserCurfew({ curfew_json: JSON.stringify(saved) })).toMatchObject({ bedtime_start: '', wake_time: '' });
  });
});

describe('server settings panel', () => {
  const blank = {
    opsLoading: false, opsSaving: false, supLoadFailed: false, supEnabled: true, supHeadline: 'Help', supMessage: '',
    supDefaultGraceDays: 3, supPaypalUrl: '', supStripeUrl: '', supKofiUrl: '', supCashappUrl: '', supVenmoUrl: '',
    supBtcpayUrl: '', supCustomLabel: '', supCustomUrl: '', supTiers: [], supWallets: [], supWelcomeSteps: [],
    supWebhookEnabled: true, supWebhookSecret: '', sleepPolicyEnabled: false, sleepMinMinutes: 30, sleepMaxIdleMinutes: 120,
  };
  const submit = { preventDefault() {} };

  function panel(state, config) {
    const calls = [];
    const fetch = async (url, opts = {}) => {
      const method = opts.method || 'GET';
      calls.push({ call: `${method} ${url}`, body: opts.body ? JSON.parse(opts.body) : null });
      if (url === '/api/v1/supporter/config') return method === 'GET' ? config : reply(200, {});
      if (url === '/api/v1/supporter/public') return reply(200, { enabled: true });
      return reply(404, {});
    };
    const ctx = run(['loadOpsHub', 'saveSupporterConfig', 'saveSleepPolicy'], { ...blank, ...state, fetch });
    return { ctx, calls, saves: () => calls.filter((c) => c.call.startsWith('PUT')) };
  }

  it('refuses to save over the stored settings when they could not be read', async () => {
    const { ctx, calls, saves } = panel({}, reply(500, {}));
    await ctx.loadOpsHub();
    await ctx.saveSupporterConfig(submit);
    await ctx.saveSleepPolicy(submit);
    expect(saves()).toEqual([]);
    expect(calls.map((c) => c.call)).not.toContain('GET /api/v1/supporter/public');
  });

  it('can be saved again after a reload succeeds', async () => {
    const { ctx, saves } = panel({ supLoadFailed: true }, reply(200, { enabled: true, webhook_enabled: true }));
    await ctx.loadOpsHub();
    await ctx.saveSupporterConfig(submit);
    expect(saves()).toHaveLength(1);
    expect(saves()[0].body.webhook_enabled).toBe(true);
  });

  it('never sends more grace days than the server accepts', async () => {
    const { ctx, saves } = panel({ supDefaultGraceDays: 45 }, null);
    await ctx.saveSupporterConfig(submit);
    expect(saves()[0].body.default_grace_days).toBe(30);
  });

  it('caps unattended playback at 720 minutes and saves it in one request', async () => {
    const { ctx, saves } = panel({ sleepPolicyEnabled: true, sleepMaxIdleMinutes: 900 }, null);
    await ctx.saveSleepPolicy(submit);
    expect(saves()).toEqual([{
      call: 'PUT /api/v1/supporter/config',
      body: { sleep_policy: { enabled: true, min_minutes: 30, max_idle_minutes: 720 } },
    }]);
  });

  it('keeps a stored 0, meaning no limit, when shown and saved', async () => {
    const stored = { enabled: true, min_minutes: 0, max_idle_minutes: 0 };
    const { ctx, saves } = panel({}, reply(200, { sleep_policy: stored }));
    await ctx.loadOpsHub();
    expect([ctx.sleepMinMinutes, ctx.sleepMaxIdleMinutes]).toEqual([0, 0]);
    await ctx.saveSleepPolicy(submit);
    expect(saves().at(-1).body).toEqual({ sleep_policy: stored });
  });
});

describe('library titles offered for approval', () => {
  const movies = Array.from({ length: 150 }, (_, i) => ({ id: i + 1, title: `Movie ${String(i + 1).padStart(3, '0')}`, year: 1990, tmdb_id: 1000 + i }));

  function library() {
    const paths = new Set();
    const fetch = async (url) => {
      const u = new URL(url, 'http://localhost');
      paths.add(u.pathname);
      if (u.pathname === '/api/v1/tv') return reply(200, { items: [], total: 0 });
      if (u.pathname !== '/api/v1/movies') return reply(404, {});
      const q = (u.searchParams.get('q') || '').toLowerCase();
      const hits = movies.filter((m) => m.title.toLowerCase().includes(q)).reverse();
      return reply(200, { items: hits.slice(0, Number(u.searchParams.get('limit'))), total: hits.length });
    };
    const ctx = run(['loadLibraryForAllowlist', 'onLibraryFilter'], {
      fetch, libraryTitles: [], libraryTotal: 0, libraryFilter: '', libraryLoading: false, libraryLoadedFor: null, librarySeq: 0, libraryTimer: 0,
      setTimeout: (fn) => { ctx.pending = fn; return 1; },
    });
    return { ctx, paths };
  }

  it('include one older than the newest page once it is typed in the filter', async () => {
    const { ctx, paths } = library();
    await ctx.loadLibraryForAllowlist();
    ctx.libraryFilter = 'Movie 001';
    ctx.onLibraryFilter?.();
    await ctx.pending?.();
    expect(ctx.libraryTitles.map((it) => it.title)).toContain('Movie 001');
    expect([...paths].sort()).toEqual(['/api/v1/movies', '/api/v1/tv']);
  });

  it('are counted in full, not only the loaded page', async () => {
    const { ctx } = library();
    await ctx.loadLibraryForAllowlist();
    expect(ctx.libraryTotal).toBe(150);
  });
});

describe('translated text', () => {
  const productNames = new Set(['PayPal', 'Stripe', 'Ko-fi', 'Cash App', 'Venmo', 'BTCPay', '2FA', '+1yr', 'QR']);
  // Values stored by the server or typed by the owner, and sample addresses.
  const samples = /^(https?:|[\w.]+@|Mainnet|e\.g\. \$5|\/api\/)/;
  const wordy = (s) => /[A-Za-z]{2,}/.test(s) && !productNames.has(s.trim()) && !samples.test(s.trim());

  function scan() {
    const raw = [];
    const keys = new Set();
    const line = (n) => source.slice(0, n.start).split('\n').length;
    const literal = (n) => (n?.type === 'Literal' && typeof n.value === 'string' ? n.value : null);
    // Collects the strings a shown value can take, skipping what already goes through t() or tf().
    function shown(n) {
      if (!n) return;
      if (literal(n) !== null) { if (wordy(n.value)) raw.push(`${line(n)}: ${n.value}`); }
      else if (n.type === 'TemplateLiteral') {
        if (n.quasis.some((q) => wordy(q.value.cooked))) raw.push(`${line(n)}: ${source.slice(n.start, n.end)}`);
        n.expressions.forEach(shown);
      } else if (n.type === 'ConditionalExpression') { shown(n.consequent); shown(n.alternate); }
      else if (n.type === 'LogicalExpression') { shown(n.left); shown(n.right); }
    }
    function walk(n) {
      if (!n || typeof n !== 'object') return;
      if (Array.isArray(n)) { n.forEach(walk); return; }
      if (n.type === 'Text' && wordy(n.data)) raw.push(`${line(n)}: ${n.data.trim()}`);
      if (n.type === 'ExpressionTag') shown(n.expression);
      if (n.type === 'CallExpression') {
        const name = n.callee.name || n.callee.expression?.name || '';
        if (name === 't' || name === 'tf') { const k = literal(n.arguments[0]); if (k !== null) keys.add(k); }
      }
      if (n.type === 'ChainExpression' && n.expression.callee?.name === 'onNotice') shown(n.expression.arguments[0]);
      if (n.type === 'AssignmentExpression' && ['loadError', 'createdInviteEmailMsg'].includes(n.left.name)) shown(n.right);
      // Choices and presets are translated where they are shown.
      if (n.type === 'ObjectExpression' && n.properties.some((p) => ['value', 'summary'].includes(p.key?.name))) {
        for (const p of n.properties) if (['label', 'summary'].includes(p.key?.name) && literal(p.value)) keys.add(p.value.value);
      }
      if (n.type === 'Attribute') {
        if (['placeholder', 'title', 'aria-label', 'alt', 'unit'].includes(n.name)) walk(n.value);
        else [n.value].flat().forEach((v) => v?.type === 'ExpressionTag' && walk({ ...v, type: 'Handler' }));
        return;
      }
      for (const [k, v] of Object.entries(n)) if (k !== 'loc' && v && typeof v === 'object') walk(v);
    }
    walk(ast.instance.content.body);
    walk(ast.fragment);
    return { raw, keys };
  }

  it('leaves no English text outside t() and tf()', () => {
    expect(scan().raw).toEqual([]);
  });

  it('has every text in the language files', () => {
    const known = new Set(Object.keys(es));
    expect([...scan().keys].filter((k) => /[A-Za-z]{2,}/.test(k) && !known.has(k))).toEqual([]);
  });
});

describe('extend buttons', () => {
  it('are offered only for an account that has an end date', () => {
    const conditions = [];
    const walk = (node, tests) => {
      if (!node || typeof node !== 'object') return;
      if (Array.isArray(node)) return node.forEach((n) => walk(n, tests));
      if (node.type === 'Attribute' && (node.name === 'onclick' || node.name === 'onchange') && source.slice(node.start, node.end).includes('extendUserAccess(')) {
        conditions.push(tests);
        return;
      }
      if (node.type === 'IfBlock') {
        walk(node.consequent, [...tests, source.slice(node.test.start, node.test.end)]);
        walk(node.alternate, tests);
        return;
      }
      for (const [key, value] of Object.entries(node)) if (key !== 'parent') walk(value, tests);
    };
    walk(ast.fragment, []);
    expect(conditions).toHaveLength(5);
    for (const tests of conditions) expect(tests.some((c) => c === 'u.expires_at' || c === 'manageUser.expires_at')).toBe(true);
  });
});
