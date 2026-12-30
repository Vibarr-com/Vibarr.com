package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Answers that depend on who is signed in must never be stored by a browser or by a caching
// proxy in front of Vibarr: account data, settings and API errors say no-store, and a library
// video may be kept by the viewer's own browser only.
func TestSignedInAnswersAreNotCacheable(t *testing.T) {
	srv, _, dbm, ownerC, memberC, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	for _, path := range []string{"/api/v1/auth/me", "/api/v1/settings", "/api/v1/users", "/api/v1/auth/api-keys", "/api/v1/indexers", "/api/v1/no-such-route"} {
		rr := doAs(h, http.MethodGet, path, "", "203.0.113.9:4000", ownerC, nil)
		if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("GET %s (%d): Cache-Control %q, want no-store", path, rr.Code, cc)
		}
	}
	rr := doAs(h, http.MethodGet, "/api/v1/settings", "", "203.0.113.9:4000", nil, nil)
	if cc := rr.Header().Get("Cache-Control"); rr.Code != http.StatusUnauthorized || !strings.Contains(cc, "no-store") {
		t.Errorf("signed-out GET /api/v1/settings: %d Cache-Control %q, want 401 with no-store", rr.Code, cc)
	}

	mediaDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(mediaDir, "clip.mp4"), []byte("not really a video"), 0o644); err != nil {
		t.Fatal(err)
	}
	rr = doAs(h, http.MethodPatch, "/api/v1/settings", `{"media_dir":"`+filepath.ToSlash(mediaDir)+`","module_web_player":true}`, "203.0.113.9:4000", ownerC, map[string]string{"Content-Type": "application/json"})
	if rr.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", rr.Code, rr.Body.String())
	}
	_ = dbm
	rr = doAs(h, http.MethodGet, "/api/v1/player/stream?path=clip.mp4", "", "203.0.113.9:4000", memberC, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("stream: %d %s", rr.Code, rr.Body.String())
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("library video: Cache-Control %q, want private", cc)
	}
}
