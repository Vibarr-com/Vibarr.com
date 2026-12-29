import { describe, it, expect } from 'vitest';
import { MAX_CUSTOM_FLOWS, flowHasUnsavedEdits, flowsToSave, savePlanWithoutFlow } from './convert.js';

const flow = (id, name = id) => ({ id, name, nodes: [] });

describe('custom convert flows', () => {
  it('deletes a custom flow from the saved list', () => {
    const plan = savePlanWithoutFlow([flow('a'), flow('b')], 'a', 'b', 'builtin-1');
    expect(plan).toEqual({ flows: [flow('b')], active_flow_id: 'b' });
  });

  it('falls back to a built-in flow when the active one is deleted', () => {
    const plan = savePlanWithoutFlow([flow('a'), flow('b')], 'a', 'a', 'builtin-1');
    expect(plan.active_flow_id).toBe('builtin-1');
  });

  it('gets back under the server limit from a full list', () => {
    const full = Array.from({ length: MAX_CUSTOM_FLOWS }, (_, i) => flow(`c${i}`));
    const { flows } = savePlanWithoutFlow(full, 'c0', '', 'builtin-1');
    expect(flowsToSave(flows, flow('new'))).toHaveLength(MAX_CUSTOM_FLOWS);
  });

  it('saves a new copy or an edited flow only when it is the one being edited', () => {
    expect(flowsToSave([flow('a')], null)).toEqual([flow('a')]);
    expect(flowsToSave([flow('a')], flow('new'))).toEqual([flow('a'), flow('new')]);
    expect(flowsToSave([flow('a'), flow('b')], flow('a', 'Renamed'))).toEqual([flow('a', 'Renamed'), flow('b')]);
  });

  it('counts a changed flow and a never-saved copy as unsaved', () => {
    expect(flowHasUnsavedEdits([flow('a')], null)).toBe(false);
    expect(flowHasUnsavedEdits([flow('a')], flow('a'))).toBe(false);
    expect(flowHasUnsavedEdits([flow('a')], flow('a', 'Renamed'))).toBe(true);
    expect(flowHasUnsavedEdits([flow('a')], flow('new'))).toBe(true);
  });
});
