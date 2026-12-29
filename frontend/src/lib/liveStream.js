function loadHls() {
  return import('hls.js');
}

// Svelte action for a Live TV <video>. Internet HLS channels arrive as a playlist, which some browsers
// cannot play on their own. When the <video> refuses a stream that turns out to be a playlist, hls.js
// plays it; other errors go to onError.
// A replaced or closed <video> must drop its stream at once; a detached element keeps downloading
// otherwise and holds one of the provider's connections.
export function playLiveStream(node, { url, onError: report }) {
  let hls = null;
  let gone = false;
  let trying = false;
  let recoveries = 0;
  const probe = new AbortController();

  async function isPlaylist() {
    const timer = setTimeout(() => probe.abort(), 15000);
    try {
      const res = await fetch(url, { signal: probe.signal });
      return res.ok && /mpegurl/i.test(res.headers.get('Content-Type') || '');
    } catch {
      return false;
    } finally {
      clearTimeout(timer);
      probe.abort(); // only the headers are needed
    }
  }

  function fail() {
    hls?.destroy();
    hls = null;
    if (!gone) report?.();
  }

  async function onError() {
    if (hls || trying || gone) return;
    const refused = node.error?.code === 4; // MEDIA_ERR_SRC_NOT_SUPPORTED
    if (!refused || node.canPlayType('application/vnd.apple.mpegurl')) {
      fail();
      return;
    }
    trying = true;
    try {
      if (!(await isPlaylist()) || gone) return fail();
      const { default: Hls } = await loadHls();
      if (gone || !Hls.isSupported()) return fail();
      node.removeAttribute('src');
      node.load();
      const player = new Hls();
      hls = player;
      player.on(Hls.Events.ERROR, (_event, data) => {
        if (hls !== player || !data?.fatal) return;
        if (data.type === Hls.ErrorTypes.MEDIA_ERROR && recoveries < 2) {
          recoveries += 1;
          player.recoverMediaError();
          return;
        }
        fail();
      });
      player.loadSource(url);
      player.attachMedia(node);
    } catch {
      fail();
    } finally {
      trying = false;
    }
  }

  node.addEventListener('error', onError);
  return {
    destroy() {
      gone = true;
      node.removeEventListener('error', onError);
      probe.abort();
      hls?.destroy();
      hls = null;
      try {
        node.pause();
        node.removeAttribute('src');
        node.load();
      } catch {}
    },
  };
}
