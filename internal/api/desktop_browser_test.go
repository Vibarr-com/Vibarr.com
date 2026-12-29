package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopBrowserOwnerOnlyValidationAndHistoryCleanup(t *testing.T) {
	srv, ts := newTestServer(t)
	_ = srv

	do := func(c *http.Cookie, method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	// Setup owner + member
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/setup", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	req.Header.Set("Content-Type", "application/json")
	setup, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	owner := setup.Cookies()[0]
	setup.Body.Close()

	if code, _ := do(owner, "POST", "/api/v1/users", `{"username":"member1","password":"MemberPassword1!","role":"member"}`); code >= 300 {
		t.Fatalf("create member = %d", code)
	}
	lreq, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"member1","password":"MemberPassword1!"}`))
	lreq.Header.Set("Content-Type", "application/json")
	lresp, err := ts.Client().Do(lreq)
	if err != nil {
		t.Fatal(err)
	}
	member := lresp.Cookies()[0]
	lresp.Body.Close()

	// Member gets 403 on all desktop browser endpoints
	if code, _ := do(member, "GET", "/api/v1/desktop/browser", ""); code != http.StatusForbidden {
		t.Fatalf("member GET browser = %d, want 403", code)
	}
	if code, _ := do(member, "PUT", "/api/v1/desktop/browser", `{"engine":"firefox"}`); code != http.StatusForbidden {
		t.Fatalf("member PUT browser = %d, want 403", code)
	}
	if code, _ := do(member, "POST", "/api/v1/desktop/browser/clear-history", `{"mode":"history"}`); code != http.StatusForbidden {
		t.Fatalf("member clear history = %d, want 403", code)
	}

	// Owner rejects dangerous URLs and invalid engine
	for _, bad := range []string{
		`{"engine":"opera"}`,
		`{"engine":"firefox","stream_url":"javascript:alert(1)"}`,
		`{"engine":"firefox","stream_url":"http://user:pass@localhost:3000"}`,
		`{"engine":"chromium","home_url":"file:///etc/passwd"}`,
	} {
		if code, _ := do(owner, "PUT", "/api/v1/desktop/browser", bad); code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d, want 400", bad, code)
		}
	}

	// Owner saves valid Firefox browser sidecar config
	code, saved := do(owner, "PUT", "/api/v1/desktop/browser", `{"engine":"firefox","stream_url":"http://127.0.0.1:3000","home_url":"https://duckduckgo.com"}`)
	if code != http.StatusOK {
		t.Fatalf("owner PUT valid browser = %d (%v)", code, saved)
	}
	dataDir, _ := saved["data_dir"].(string)
	if dataDir == "" {
		t.Fatalf("expected non-empty browser data_dir: %v", saved)
	}

	// Seed profile files: setup file (preserved) + history/cache files (deleted on mode=history)
	profileSub := filepath.Join(dataDir, "profile")
	if err := os.MkdirAll(filepath.Join(profileSub, "cache2"), 0o700); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(profileSub, "prefs.js")
	histFile := filepath.Join(profileSub, "places.sqlite")
	cacheFile := filepath.Join(profileSub, "cache2", "entry.bin")
	for _, f := range []string{keepFile, histFile, cacheFile} {
		if err := os.WriteFile(f, []byte("test-data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Clear history preserves prefs.js while removing places.sqlite and cache2
	code, cleared := do(owner, "POST", "/api/v1/desktop/browser/clear-history", `{"mode":"history"}`)
	if code != http.StatusOK {
		t.Fatalf("clear history = %d (%v)", code, cleared)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("expected prefs.js to be preserved, got: %v", err)
	}
	if _, err := os.Stat(histFile); !os.IsNotExist(err) {
		t.Fatalf("expected places.sqlite to be removed")
	}
	if _, err := os.Stat(cacheFile); !os.IsNotExist(err) {
		t.Fatalf("expected cache2 to be removed")
	}

	// Clear all wipes entire browser data folder and resets engine to none
	code, wiped := do(owner, "POST", "/api/v1/desktop/browser/clear-history", `{"mode":"all"}`)
	if code != http.StatusOK {
		t.Fatalf("clear all = %d (%v)", code, wiped)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("expected browser data_dir to be removed on mode=all")
	}
}
