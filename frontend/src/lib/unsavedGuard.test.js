import { describe, it, expect } from 'vitest';
import { registerUnsaved, hasUnsaved, confirmLeave } from './unsavedGuard.js';

describe('unsaved changes guard', () => {
  it('lets the user leave freely when nothing is unsaved', () => {
    let asked = false;
    expect(confirmLeave(() => { asked = true; return false; })).toBe(true);
    expect(asked).toBe(false);
  });

  it('asks before leaving while a screen reports unsaved edits, and stops asking once it is removed', () => {
    let dirty = true;
    const remove = registerUnsaved(() => dirty);
    expect(hasUnsaved()).toBe(true);
    expect(confirmLeave(() => false)).toBe(false);
    expect(confirmLeave(() => true)).toBe(true);
    dirty = false;
    expect(hasUnsaved()).toBe(false);
    dirty = true;
    remove();
    expect(hasUnsaved()).toBe(false);
  });

  it('ignores a check that throws', () => {
    const remove = registerUnsaved(() => { throw new Error('gone'); });
    expect(hasUnsaved()).toBe(false);
    remove();
  });
});
