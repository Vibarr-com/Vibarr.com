import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import ja from '../lib/locales/ja.js';
import ko from '../lib/locales/ko.js';
import tr from '../lib/locales/tr.js';
import zhCN from '../lib/locales/zh-CN.js';
import zhTW from '../lib/locales/zh-TW.js';

const view = fs.readFileSync(fileURLToPath(new URL('./SchedulingView.svelte', import.meta.url)), 'utf8');

describe('confirming a live file deletion', () => {
  const start = view.indexOf('<label class="v-field" for="confirm-del">');
  const label = view.slice(start, view.indexOf('</label>', start));

  it('asks for the word in one full sentence that every language can translate', () => {
    expect(start).toBeGreaterThan(-1);
    const key = label.match(/\{t\('([^']+)'\)\} <code>DELETE<\/code>/)?.[1];
    expect(key).toBeTruthy();
    for (const map of [ja, ko, tr, zhCN, zhTW]) {
      expect(map[key]).toBeTruthy();
      expect(map[key]).not.toContain(map.Type);
    }
  });

  it('never translates the word the button waits for', () => {
    expect(label).toMatch(/<input id="confirm-del"[^>]* placeholder="DELETE" data-no-i18n/);
  });
});

describe('letting the cleanup schedule delete files', () => {
  it('shows and switches the schedule mode, asking first', () => {
    const row = view.slice(view.indexOf("{#if tab === 'schedules'}"), view.indexOf('class="sc-controls"'));
    expect(row).toContain("{#if sc.task === 'smart_cleanup'}");
    expect(row).toContain('toggleCleanupSchedule(sc)');
  });

  function load(name, params) {
    const start = view.indexOf(`async function ${name}(`);
    expect(start).toBeGreaterThan(-1);
    const src = view.slice(start, view.indexOf('\n  }\n', start) + 4);
    return new Function(...params, `${src}\n return ${name};`);
  }

  it('sends the live mode only after a yes and keeps the other settings', async () => {
    const make = load('toggleCleanupSchedule', ['confirmAction', 't', 'updateSchedule']);
    const sent = [];
    const save = (sc, patch) => sent.push(patch);
    const sc = { id: 4, task: 'smart_cleanup', payload: { dry_run: true, rule_ids: [2] } };
    await make(async () => false, (s) => s, save)(sc);
    expect(sent).toEqual([]);
    await make(async () => true, (s) => s, save)(sc);
    expect(sent).toEqual([{ payload: { dry_run: false, rule_ids: [2] } }]);
    await make(async () => { throw new Error('no question when switching off'); }, (s) => s, save)({ ...sc, payload: { dry_run: false } });
    expect(sent[1]).toEqual({ payload: { dry_run: true } });
  });

  it('offers the schedule switch right after a rule is armed', () => {
    const start = view.indexOf('async function toggleRuleDryRun(');
    const src = view.slice(start, view.indexOf('\n  }\n', start));
    expect(src).toMatch(/if \(!u\.dry_run && sc && sc\.payload\?\.dry_run !== false\) await toggleCleanupSchedule\(sc\);/);
  });
});

describe('a new cleanup rule', () => {
  it('starts without a profile filter, so files found by a scan match too', () => {
    const start = view.match(/let selectedProfiles = \$state\((\[[^\]]*\])\)/)?.[1];
    expect(start).toBe('[]');
    expect(view).toContain("match_profiles_csv: selectedProfiles.join(',')");
  });
});

describe('restoring from the recycle bin', () => {
  it('shows why it was refused in the chosen language', () => {
    const start = view.indexOf('async function restoreTrash(');
    const src = view.slice(start, view.indexOf('\n  }\n', start));
    expect(src).toContain('d.detail ? t(d.detail)');
    expect(ja['not restored: this title already has another file, or a download for it is running']).toBeTruthy();
  });
});

describe('confirming a database restore', () => {
  it('never translates the word the button waits for', () => {
    const backups = fs.readFileSync(fileURLToPath(new URL('./BackupsView.svelte', import.meta.url)), 'utf8');
    const box = backups.match(/<input\b[^>]*id="vbrbak-restore-confirm"[^>]*>/)?.[0] || '';
    expect(backups).toContain("confirmText.trim() !== 'RESTORE'");
    expect(box).toMatch(/placeholder="RESTORE"\s+data-no-i18n/);
  });
});
