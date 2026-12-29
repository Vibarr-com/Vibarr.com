// Runtime reverse-proxy Base URL subpath support (e.g. https://example.com/vibarr/).
// Go injects window.__VIBARR_BASE__ into index.html when base_url is configured.
// When accessed through the reverse proxy subpath (/vibarr/...), all API fetches, SSE streams,
// media streams, and export links are prefixed with /vibarr. Direct LAN root access (/) stays untouched.

export function getConfiguredBase() {
  if (typeof window === 'undefined') return '';
  const raw = typeof window.__VIBARR_BASE__ === 'string' ? window.__VIBARR_BASE__.trim() : '';
  if (!raw || raw === '/') return '';
  return ('/' + raw.replace(/^\/+|\/+$/g, '')).replace(/\/+$/, '');
}

export function getBasePath() {
  const cfg = getConfiguredBase();
  if (!cfg || typeof window === 'undefined') return '';
  const p = window.location.pathname || '/';
  if (p === cfg || p.startsWith(cfg + '/')) {
    return cfg;
  }
  return '';
}

export function apiUrl(path) {
  if (typeof path !== 'string') return path;
  const base = getBasePath();
  if (!base) return path;
  if (path === base || path.startsWith(base + '/')) return path;
  if (path.startsWith('/api/') || path === '/api' || path === '/ping') {
    return base + path;
  }
  return path;
}

let shimsInstalled = false;

export function installBasePathShims() {
  if (shimsInstalled || typeof window === 'undefined') return;
  shimsInstalled = true;

  const origFetch = window.fetch.bind(window);
  window.fetch = function vibarrFetch(input, init) {
    if (typeof input === 'string') {
      return origFetch(apiUrl(input), init);
    }
    if (input instanceof URL && input.origin === window.location.origin) {
      const rewritten = apiUrl(input.pathname) + input.search + input.hash;
      if (rewritten !== input.pathname + input.search + input.hash) {
        return origFetch(rewritten, init);
      }
    }
    return origFetch(input, init);
  };

  if (typeof window.EventSource === 'function') {
    const OrigEventSource = window.EventSource;
    window.EventSource = function VibarrEventSource(url, config) {
      const nextURL = typeof url === 'string' ? apiUrl(url) : url;
      return new OrigEventSource(nextURL, config);
    };
    window.EventSource.prototype = OrigEventSource.prototype;
    window.EventSource.CONNECTING = OrigEventSource.CONNECTING;
    window.EventSource.OPEN = OrigEventSource.OPEN;
    window.EventSource.CLOSED = OrigEventSource.CLOSED;
  }
}
