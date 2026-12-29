import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

const source = readFileSync(fileURLToPath(new URL('./PlayerView.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

describe('the report sent when a file cannot be decoded', () => {
  it('uses only a source the server accepts', () => {
    const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === 'autoFlagHardDecodeFailure');
    const fetch = vi.fn(() => Promise.resolve());
    const ctx = vm.createContext({
      Number, String, JSON, Math, fetch, autoFlaggedDecodeKeys: new Set(), videoEl: { error: { code: 3 } },
      playbackMode: 'transcode', fileKey: (f) => f.rel_path, displayTitleFor: () => 'Film',
      currentAbsPositionSec: () => 12, buildPlayerDiagnosticsJson: () => '{}',
    });
    vm.runInContext(source.slice(node.start, node.end), ctx);
    ctx.autoFlagHardDecodeFailure({ rel_path: 'film.mkv', media_type: 'movie' }, {});
    expect(fetch).toHaveBeenCalledTimes(1);
    const body = JSON.parse(fetch.mock.calls[0][1].body);
    expect(['', 'user']).toContain(body.source ?? '');
    expect(body).toMatchObject({ rel_path: 'film.mkv', category: 'corrupt_file' });
  });
});
