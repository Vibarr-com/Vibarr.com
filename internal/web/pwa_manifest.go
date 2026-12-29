package web

import (
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
)

type webManifest struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	ShortName       string            `json:"short_name"`
	Description     string            `json:"description"`
	StartURL        string            `json:"start_url"`
	Scope           string            `json:"scope"`
	Display         string            `json:"display"`
	Orientation     string            `json:"orientation"`
	BackgroundColor string            `json:"background_color"`
	ThemeColor      string            `json:"theme_color"`
	Categories      []string          `json:"categories"`
	Icons           []webManifestIcon `json:"icons"`
}

type webManifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

// normalizeManifestBase cleans a configured reverse-proxy base path into "" (for root) or
// "/subpath" with no trailing slash, stripping any scheme, host, query, or traversal segments.
func normalizeManifestBase(basePath string) string {
	raw := strings.TrimSpace(basePath)
	if raw == "" || raw == "/" {
		return ""
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if idx := strings.Index(raw, "://"); idx >= 0 {
		rest := raw[idx+3:]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			raw = rest[slash:]
		} else {
			return ""
		}
	}
	raw = strings.TrimLeft(raw, "/")
	if raw == "" {
		return ""
	}
	cleaned := path.Clean("/" + raw)
	if cleaned == "/" || cleaned == "." {
		return ""
	}
	return cleaned
}

func buildManifestJSON(basePath string) ([]byte, error) {
	prefix := normalizeManifestBase(basePath)
	appRoot := prefix + "/"

	m := webManifest{
		ID:              appRoot,
		Name:            "Vibarr",
		ShortName:       "Vibarr",
		Description:     "Self-hosted media library and player",
		StartURL:        appRoot,
		Scope:           appRoot,
		Display:         "standalone",
		Orientation:     "any",
		BackgroundColor: "#090d16",
		ThemeColor:      "#090d16",
		Categories:      []string{"entertainment", "multimedia"},
		Icons: []webManifestIcon{
			{Src: appRoot + "logo/32.png", Sizes: "32x32", Type: "image/png", Purpose: "any"},
			{Src: appRoot + "logo/64.png", Sizes: "64x64", Type: "image/png", Purpose: "any"},
			{Src: appRoot + "logo/128.png", Sizes: "128x128", Type: "image/png", Purpose: "any"},
			{Src: appRoot + "logo/256.png", Sizes: "256x256", Type: "image/png", Purpose: "any"},
		},
	}
	return json.Marshal(m)
}

// ServeManifest returns an HTTP handler that serves manifest.webmanifest with subpath-safe
// start_url, scope, and icon URLs matching basePath ("" / "/" for root, or e.g. "/vibarr").
func ServeManifest(basePath string) http.HandlerFunc {
	payload, err := buildManifestJSON(basePath)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err != nil {
			http.Error(w, "manifest unavailable", http.StatusInternalServerError)
			return
		}
		writeManifestResponse(w, r, payload)
	}
}

// ServeManifestDynamic serves manifest.webmanifest reading the live reverse-proxy base path per request.
func ServeManifestDynamic(baseFn func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		base := ""
		if baseFn != nil {
			base = baseFn()
		}
		payload, err := buildManifestJSON(base)
		if err != nil {
			http.Error(w, "manifest unavailable", http.StatusInternalServerError)
			return
		}
		writeManifestResponse(w, r, payload)
	}
}

func writeManifestResponse(w http.ResponseWriter, r *http.Request, payload []byte) {
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}
