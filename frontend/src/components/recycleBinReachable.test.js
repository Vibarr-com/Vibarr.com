import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./SchedulingView.svelte', import.meta.url)), 'utf8');
const expression = source.match(/let cleanupVisible = \$derived\((.*)\);/)[1];
const cleanupOn = source.match(/let cleanupOn = \$derived\((.*)\);/)?.[1] ?? 'false';
const visible = (workspaceProfile, trashItems, tab = 'schedules') =>
  new Function('workspaceProfile', 'trashItems', 'tab', `const cleanupOn = ${cleanupOn}; return ${expression};`)(workspaceProfile, trashItems, tab);

describe('the recycle bin on the Scheduling page', () => {
  it('can be opened while it holds files, also with Storage Cleanup switched off', () => {
    expect(visible({ module_cleanup: false }, [{ id: 1 }])).toBe(true);
  });

  it('stays out of the way when the tool is off and the bin is empty', () => {
    expect(visible({ module_cleanup: false }, [])).toBe(false);
  });

  it('is always there with Storage Cleanup on', () => {
    expect(visible({ module_cleanup: true }, [])).toBe(true);
    expect(visible(null, [])).toBe(true);
  });

  it('is the first thing on its page when the tool is off, and shown once either way', () => {
    const page = source.slice(source.indexOf("{:else if tab === 'cleanup'}"));
    expect(page).toMatch(/^\{:else if tab === 'cleanup'\}\s*\{#if !cleanupOn\}\{@render recycleBin\(\)\}\{\/if\}/);
    expect(page.match(/\{@render recycleBin\(\)\}/g)).toHaveLength(2);
    expect(page).toContain('{#if cleanupOn}{@render recycleBin()}{/if}');
  });
});
