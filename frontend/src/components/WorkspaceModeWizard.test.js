import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the component's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./WorkspaceModeWizard.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

function functionSource(name) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
  return node ? source.slice(node.start, node.end) : '';
}

const reply = (status, body) => ({ ok: status >= 200 && status < 300, status, json: async () => body });

function wizard(variant, impact, patchReply = reply(200, {})) {
  const saves = [];
  const ctx = vm.createContext({
    URLSearchParams, Boolean, String, t: (s) => s, onSaved() {},
    variant, impact: null, error: '', busy: false, tools: {},
    mediaScope: 'both', deliveryMode: 'both', stack: 'apps_only', protocol: 'usenet', hostingMode: 'personal',
    queueGuard: false, requestsRequired: false, requestsForMembers: false,
    fetch: async (_url, opts) => {
      if (!opts) return reply(200, impact);
      saves.push(JSON.parse(opts.body));
      return patchReply;
    },
  });
  vm.runInContext(['payload', 'impactMessage', 'save'].map(functionSource).join('\n'), ctx);
  return { ctx, saves };
}

const idle = { disabled_protocols: ['usenet'], torrent_active: 0, usenet_active: 0, active_count: 0 };
const active = { ...idle, usenet_active: 2, active_count: 2 };

describe('switching a protocol off', () => {
  it('says so before saving, even when nothing is downloading', async () => {
    const { ctx, saves } = wizard('modal', idle);
    await ctx.save(false);
    expect(saves).toEqual([]);
    expect(ctx.impact).toEqual(idle);
    expect(ctx.impactMessage(ctx.impact)).toMatch(/Usenet indexers .* turned off/);

    await ctx.save(true);
    expect(saves).toHaveLength(1);
  });

  it('asks again when a download started after the notice', async () => {
    const { ctx, saves } = wizard('modal', idle, reply(409, { impact: active }));
    await ctx.save(false);
    await ctx.save(true);
    expect(saves[0].confirm_stop).toBe(false);
    expect(ctx.impact).toEqual(active);

    await ctx.save(true);
    expect(saves[1].confirm_stop).toBe(true);
  });

  it('is saved at once when no protocol goes off', async () => {
    const { ctx, saves } = wizard('modal', { ...idle, disabled_protocols: [] });
    await ctx.save(false);
    expect(saves).toHaveLength(1);
  });

  it('does not hold up first-run setup, where nothing is set up yet', async () => {
    const { ctx, saves } = wizard('setup', idle);
    await ctx.save(false);
    expect(saves).toHaveLength(1);
  });
});
