import { describe, it, expect } from 'vitest';
import { downloaderReadiness } from './setupReadiness.js';
import { normalizeWorkspaceSettings, setupActionFor } from './stores/workspace.svelte.js';

describe('downloader readiness for the setup walkthrough', () => {
  it('does not count a left-over client from an older version or a switched-off provider', () => {
    const clients = [
      { id: 1, kind: 'sabnzbd', enabled: false, retired: true },
      { id: 2, kind: 'vibarr_usenet', enabled: false },
    ];
    const r = downloaderReadiness({ downloadClients: clients, usenetEnabled: true, torrentsEnabled: false });
    expect(r).toMatchObject({ usenet: 0, torrent: 0, retired: 1, ready: false, any: false, switchedOff: 1 });
  });

  it('prefers the server counts, which know the download mode and the torrent engine switch', () => {
    const ops = { download_clients: 2, downloaders: { ready_usenet: 1, ready_torrent: 0, retired: 0 } };
    const clients = [{ id: 1, kind: 'vibarr_usenet', enabled: true }, { id: 2, kind: 'vibarr_torrent', enabled: true }];
    const both = downloaderReadiness({ ops, downloadClients: clients, usenetEnabled: true, torrentsEnabled: true });
    expect(both).toMatchObject({ usenet: 1, torrent: 0, ready: false, any: true });
    const usenetOnly = downloaderReadiness({ ops, downloadClients: clients, usenetEnabled: true, torrentsEnabled: false });
    expect(usenetOnly.ready).toBe(true);
  });

  it('keeps Request and + Library locked while the only downloader is a left-over one', () => {
    const profile = normalizeWorkspaceSettings({});
    const summary = { ops: { download_clients: 1, downloaders: { ready_usenet: 0, ready_torrent: 0, retired: 1 }, indexers: { total: 1 } } };
    const old = [{ id: 1, kind: 'sabnzbd', enabled: false, retired: true }];
    expect(setupActionFor({ role: 'owner', profile, indexers: [{}], downloadClients: old, summary })?.route).toBe('config-clients');
    expect(setupActionFor({ role: 'owner', profile, indexers: [{}], downloadClients: old })?.route).toBe('config-clients');
  });
});
