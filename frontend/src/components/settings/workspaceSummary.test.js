import { describe, it, expect } from 'vitest';
import { effectiveDownloadModes, stackLabelFor, protocolLabelFor, downloaderLabelFor, shownToolCountFor } from './workspaceSummary.js';

describe('effectiveDownloadModes', () => {
  it('prefers the workspace profile over saved settings', () => {
    expect(effectiveDownloadModes({ torrents_enabled: true, usenet_enabled: false }, { torrents_enabled: false }))
      .toEqual({ torrentsEnabled: true, usenetEnabled: false, downloaderMode: 'builtin' });
  });

  it('defaults to built-in Usenet when nothing is loaded yet', () => {
    expect(effectiveDownloadModes(null, null)).toEqual({ torrentsEnabled: false, usenetEnabled: true, downloaderMode: 'builtin' });
  });

  it('always resolves downloaderMode to builtin', () => {
    expect(effectiveDownloadModes(null, { downloader_mode: 'external', torrents_enabled: true }).downloaderMode).toBe('builtin');
  });
});

describe('workspace summary labels', () => {
  it('maps stack modes, including legacy names', () => {
    expect(stackLabelFor({ stack_mode: 'bridge' })).toBe('Mixed Use');
    expect(stackLabelFor({ stack_mode: 'companion' })).toBe('3rd-Party Apps Only');
    expect(stackLabelFor(null)).toBe('Vibarr Only');
  });

  it('hands protocol and downloader over to 3rd-party apps in apps-only mode', () => {
    const saved = { stack_mode: 'apps_only', download_mode: 'torrent' };
    expect(protocolLabelFor(saved)).toBe('Handled by your 3rd-party apps');
    expect(downloaderLabelFor(saved)).toBe('Handled by your 3rd-party apps');
  });

  it('describes Vibarr built-in downloaders for each protocol choice', () => {
    expect(protocolLabelFor({ download_mode: 'both' })).toBe('Both (Usenet & Torrents)');
    expect(protocolLabelFor({})).toBe('Usenet Only (Recommended)');
    expect(downloaderLabelFor({ download_mode: 'torrent' })).toBe('Vibarr Built-In Torrents');
    expect(downloaderLabelFor({ download_mode: 'both' })).toBe('Vibarr Built-In (Usenet & Torrents)');
    expect(downloaderLabelFor({ download_mode: 'usenet' })).toBe('Vibarr Built-In Usenet');
    expect(downloaderLabelFor({})).toBe('Vibarr Built-In Usenet');
  });

  it('counts only tools that are switched on', () => {
    expect(shownToolCountFor({ module_requests: true, module_sports: true, module_cleanup: false, other: true })).toBe(2);
    expect(shownToolCountFor(null)).toBe(0);
  });
});
