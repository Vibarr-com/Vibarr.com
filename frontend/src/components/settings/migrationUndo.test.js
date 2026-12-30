import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import MigrationSettings from './MigrationSettings.svelte';

const source = readFileSync(fileURLToPath(new URL('./MigrationSettings.svelte', import.meta.url)), 'utf8');

// Runs the page's undo handler as it is right after a reload: no import result on screen.
async function undoAfterReload(reply, answer = true) {
  const body = source.slice(source.indexOf('async function runUndo'));
  const fn = body.slice(0, body.indexOf('\n  }\n') + 5);
  const post = vi.fn(async () => reply);
  const notices = [];
  const error = await new Function('post', 't', 'tf', 'confirmAction', 'onNotice', 'onRefresh', `
    let migBusy = ''; let migReport = null; let migError = '';
    ${fn}
    return runUndo().then(() => migError);`)(
    post, (s) => s, (s) => s, async () => answer, (m) => notices.push(m), async () => {},
  );
  return { post, notices, error };
}

describe('undoing an import', () => {
  it('still offers the undo when the page is opened again', () => {
    expect(render(MigrationSettings, { props: {} }).body).toContain('data-test="mig-undo-last"');
  });

  it('takes back the last import without its result on screen', async () => {
    const { post, notices } = await undoAfterReload({ ok: true, status: 200, d: { titles: 3, indexers: 0 } });
    expect(post).toHaveBeenCalledWith('/api/v1/bridge/undo');
    expect(notices).toHaveLength(1);
  });

  it('says so when there is nothing to take back', async () => {
    const { error } = await undoAfterReload({ ok: false, status: 409, d: { detail: 'there is no recent import to undo' } });
    expect(error).toBe('There is no recent import to undo.');
  });

  it('does nothing when declined', async () => {
    const { post } = await undoAfterReload({ ok: true, status: 200, d: {} }, false);
    expect(post).not.toHaveBeenCalled();
  });
});
