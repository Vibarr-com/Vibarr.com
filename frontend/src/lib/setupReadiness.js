/**
 * How many downloaders can take a download right now, per protocol. The server counts know the
 * download mode and the torrent engine switch; the client list is the fallback.
 *
 * @param {{ ops?: any, downloadClients?: any[], usenetEnabled?: boolean, torrentsEnabled?: boolean }} [ctx]
 */
export function downloaderReadiness({ ops = null, downloadClients = [], usenetEnabled = true, torrentsEnabled = false } = {}) {
  const list = downloadClients || [];
  const usable = list.filter((c) => !c.retired && c.enabled !== false);
  const server = ops?.downloaders;
  const usenet = server ? server.ready_usenet || 0 : usable.filter((c) => c.kind !== 'vibarr_torrent').length;
  const torrent = server ? server.ready_torrent || 0 : usable.filter((c) => c.kind === 'vibarr_torrent').length;
  const retired = server ? server.retired || 0 : list.filter((c) => c.retired).length;
  const switchedOff = list.filter((c) => !c.retired && c.enabled === false).length;
  const ready = (!usenetEnabled || usenet > 0) && (!torrentsEnabled || torrent > 0) && (usenetEnabled || torrentsEnabled);
  return { usenet, torrent, retired, switchedOff, ready, any: usenet + torrent > 0 };
}
