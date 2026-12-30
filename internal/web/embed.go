package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:dist
var embeddedFS embed.FS

// contentSecurityPolicy is sent with the app shell. The UI loads everything from its own origin
// except posters and channel logos (any http/https image host). Scripts are the bundled files only,
// plus the one inline Base URL snippet, which is allowed by its hash.
func contentSecurityPolicy(inlineScript []byte) string {
	scriptSrc := "script-src 'self'"
	if len(inlineScript) > 0 {
		sum := sha256.Sum256(inlineScript)
		scriptSrc += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'self'; " + scriptSrc + "; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob: http: https:; media-src 'self' blob:; font-src 'self' data:; " +
		"connect-src 'self'; worker-src 'self' blob:; frame-src 'self' https://www.youtube-nocookie.com; " +
		"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"
}

// staticAsset is what is remembered about one embedded file after its first request: a validator so
// browsers can revalidate with a 304, and a gzip copy when the file is text and shrinks.
type staticAsset struct {
	etag     string
	gzipETag string
	gzipped  []byte
}

// gzipMinAssetBytes is the smallest embedded file that gets a compressed copy.
const gzipMinAssetBytes = 1024

func compressibleAsset(name string) bool {
	switch path.Ext(name) {
	case ".js", ".css", ".html", ".svg", ".json", ".map", ".txt", ".webmanifest":
		return true
	}
	return false
}

func loadStaticAsset(sub fs.FS, name string) (*staticAsset, error) {
	data, err := fs.ReadFile(sub, name)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:8])
	asset := &staticAsset{etag: `"` + tag + `"`}
	if len(data) >= gzipMinAssetBytes && compressibleAsset(name) {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		_, _ = zw.Write(data)
		_ = zw.Close()
		if buf.Len() < len(data)*9/10 {
			asset.gzipped = buf.Bytes()
			asset.gzipETag = `"` + tag + `-gz"`
		}
	}
	return asset, nil
}

func clientAcceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			q := strings.TrimSpace(params)
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

func etagMatches(r *http.Request, etag string) bool {
	for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if candidate == etag || candidate == "*" {
			return true
		}
	}
	return false
}

// SPAHandlerWithBase serves the embedded Svelte 5 static bundle and injects the configured
// reverse-proxy Base URL subpath (e.g. "/vibarr") into index.html so relative assets, API fetches,
// SSE streams, and downloads work cleanly behind Nginx, Caddy, Traefik, and Cloudflare Tunnel.
func SPAHandlerWithBase(baseFn func() string) http.Handler {
	sub, err := fs.Sub(embeddedFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	return newSPAHandler(sub, baseFn)
}

// maxShellDepth is the deepest nested address whose shell links are rewritten.
const maxShellDepth = 32

func newSPAHandler(sub fs.FS, baseFn func() string) http.Handler {
	fileServer := http.FileServer(http.FS(sub))
	var assets sync.Map // file name -> *staticAsset; bounded by the embedded file set
	assetFor := func(name string) *staticAsset {
		if cached, ok := assets.Load(name); ok {
			return cached.(*staticAsset)
		}
		asset, err := loadStaticAsset(sub, name)
		if err != nil {
			return nil
		}
		actual, _ := assets.LoadOrStore(name, asset)
		return actual.(*staticAsset)
	}

	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		indexBytes, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// The shell links its files as "./..."; on a nested path those must climb back to the app root.
		// Capped so a very long address cannot multiply the size of the reply.
		if depth := strings.Count(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/"); depth > 0 && depth <= maxShellDepth {
			indexBytes = bytes.ReplaceAll(indexBytes, []byte(`="./`), []byte(`="`+strings.Repeat("../", depth)))
		}
		var inlineScript []byte
		if baseFn != nil {
			if base := strings.TrimSpace(baseFn()); base != "" {
				encoded, _ := json.Marshal(base)
				inlineScript = append([]byte("window.__VIBARR_BASE__="), encoded...)
				inlineScript = append(inlineScript, ';')
				snippet := append([]byte("<script>"), inlineScript...)
				snippet = append(snippet, []byte("</script>\n</head>")...)
				indexBytes = bytes.Replace(indexBytes, []byte("</head>"), snippet, 1)
			}
		}
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy(inlineScript))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexBytes)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The bundle and the shell are only ever read.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" || clean == "index.html" {
			serveIndex(w, r)
			return
		}
		if f, err := sub.Open(clean); err == nil {
			info, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !info.IsDir() {
				// Vite content-hashes every file under assets/, so a given URL never changes content:
				// let browsers keep the split vendor/i18n chunks across upgrades. index.html stays no-store.
				if strings.HasPrefix(clean, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				asset := assetFor(clean)
				if asset == nil {
					fileServer.ServeHTTP(w, r)
					return
				}
				if asset.gzipped == nil {
					w.Header().Set("ETag", asset.etag)
					fileServer.ServeHTTP(w, r)
					return
				}
				w.Header().Add("Vary", "Accept-Encoding")
				if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.Header.Get("Range") != "" || !clientAcceptsGzip(r) {
					w.Header().Set("ETag", asset.etag)
					fileServer.ServeHTTP(w, r)
					return
				}
				w.Header().Set("ETag", asset.gzipETag)
				if etagMatches(r, asset.gzipETag) {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				if ctype := mime.TypeByExtension(path.Ext(clean)); ctype != "" {
					w.Header().Set("Content-Type", ctype)
				}
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(asset.gzipped)))
				if r.Method != http.MethodHead {
					_, _ = w.Write(asset.gzipped)
				}
				return
			}
		}
		// A missing hashed bundle (stale tab after an upgrade, or a relative ./assets/ link resolved
		// under the wrong subpath) must 404 rather than return index.html as JavaScript/CSS.
		if strings.HasPrefix(clean, "assets/") {
			http.NotFound(w, r)
			return
		}
		// Fallback to index.html for client-side routes
		serveIndex(w, r)
	})
}
