// Subpath-safe Service Worker for Vibarr PWA.
// Caches only immutable content-hashed static bundles under <scope>assets/
// and leaves HTML navigations, /api/, /mcp, SSE, HLS, and media streams live on the network.

const CACHE_PREFIX = 'vibarr-assets-';
const CACHE_VERSION = 'v1';
const CACHE_NAME = `${CACHE_PREFIX}${CACHE_VERSION}`;
const MAX_CACHE_ENTRIES = 128;

const STATIC_ASSET_EXT_RE = /\.(?:js|mjs|css|woff2?|ttf|otf|svg|png|webp|avif|jpe?g|gif|ico|wasm)$/i;
const FORBIDDEN_STREAM_EXT_RE = /\.(?:m3u8?|ts|m4s|mp4|mkv|webm|avi|mov|mp3|m4a|flac|ogg|wav|vtt|srt)$/i;

function getScopeInfo() {
  const scopeUrl = new URL(self.registration.scope);
  const scopePath = scopeUrl.pathname.endsWith('/')
    ? scopeUrl.pathname
    : `${scopeUrl.pathname}/`;
  return {
    origin: scopeUrl.origin,
    scopePath,
    assetsPrefix: `${scopePath}assets/`,
  };
}

function isCacheableStaticAsset(request, url) {
  if (!request || request.method !== 'GET') return false;
  if (request.mode === 'navigate' || request.destination === 'document') return false;
  if (request.headers.has('range')) return false;

  const accept = request.headers.get('accept') || '';
  if (accept.includes('text/event-stream')) return false;

  const { origin, scopePath, assetsPrefix } = getScopeInfo();
  if (url.origin !== origin) return false;

  const pathname = url.pathname;
  if (
    pathname === '/api' ||
    pathname.startsWith('/api/') ||
    pathname === `${scopePath}api` ||
    pathname.startsWith(`${scopePath}api/`) ||
    pathname === '/mcp' ||
    pathname.startsWith('/mcp/') ||
    pathname === `${scopePath}mcp` ||
    pathname.startsWith(`${scopePath}mcp/`)
  ) {
    return false;
  }

  if (!pathname.startsWith(assetsPrefix)) return false;

  const rel = pathname.slice(assetsPrefix.length);
  if (!rel || rel.includes('..')) return false;
  // A proxy may decode an escaped or doubled path into another route, and a query never names a bundle file.
  if (url.search || /[%\\]|^\/|\/\//.test(rel)) return false;
  if (FORBIDDEN_STREAM_EXT_RE.test(rel)) return false;
  return STATIC_ASSET_EXT_RE.test(rel);
}

// A proxy sign-in or error answer kept under a script address would break the app until the cache is cleared.
function contentTypeFits(pathname, contentType) {
  if (contentType.includes('text/html') || contentType.includes('text/event-stream')) return false;
  if (/\.m?js$/i.test(pathname)) return contentType.includes('javascript');
  if (/\.css$/i.test(pathname)) return contentType.includes('text/css');
  return true;
}

async function trimCache(cache, maxEntries) {
  const keys = await cache.keys();
  const excess = keys.length - maxEntries;
  for (let i = 0; i < excess; i += 1) {
    await cache.delete(keys[i]);
  }
}

async function cacheFirstAsset(request) {
  // Full or unavailable browser storage must not stop the file from loading.
  let cache = null;
  try {
    cache = await caches.open(CACHE_NAME);
    const cached = await cache.match(request);
    if (cached) return cached;
  } catch {
    cache = null;
  }

  const response = await fetch(request);
  if (
    cache &&
    response &&
    response.ok &&
    response.status === 200 &&
    response.type === 'basic' &&
    !response.redirected
  ) {
    const contentType = (response.headers.get('content-type') || '').toLowerCase();
    if (contentTypeFits(new URL(request.url).pathname, contentType)) {
      try {
        await cache.put(request, response.clone());
        await trimCache(cache, MAX_CACHE_ENTRIES);
      } catch {
        // keep serving from the network
      }
    }
  }
  return response;
}

self.addEventListener('install', () => {
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      const names = await caches.keys();
      await Promise.all(
        names
          .filter((name) => name.startsWith(CACHE_PREFIX) && name !== CACHE_NAME)
          .map((name) => caches.delete(name)),
      );
      await self.clients.claim();
    })(),
  );
});

self.addEventListener('fetch', (event) => {
  let url;
  try {
    url = new URL(event.request.url);
  } catch {
    return;
  }
  if (!isCacheableStaticAsset(event.request, url)) {
    return;
  }
  event.respondWith(cacheFirstAsset(event.request));
});
