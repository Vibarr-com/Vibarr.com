package desktopbrowser

import (
	"archive/zip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIsOfficialDownloadURLAllowlist(t *testing.T) {
	good := []string{
		"https://storage.googleapis.com/chrome-for-testing-public/136.0.0.0/linux64/chrome-linux64.zip",
	}
	for _, u := range good {
		if !isOfficialDownloadURL(u) {
			t.Errorf("isOfficialDownloadURL(%q) = false, want true", u)
		}
	}
	bad := []string{
		"http://storage.googleapis.com/chrome.zip",
		"https://evil.example.com/chrome.zip",
		"https://user:pass@storage.googleapis.com/chrome.zip",
		"https://storage.googleapis.com.evil.example/chrome.zip",
	}
	for _, u := range bad {
		if isOfficialDownloadURL(u) {
			t.Errorf("isOfficialDownloadURL(%q) = true, want false", u)
		}
	}
}

func TestExtractZipSafeBlocksSymlinkChainEscape(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	escapeTarget := filepath.Join(dir, "outside.txt")
	zipPath := filepath.Join(dir, "symlink_chain.zip")

	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	// 1. Symlink directory "a/b/c" -> ".." (lexically looks inside outDir).
	h1 := &zip.FileHeader{Name: "a/b/c", Method: zip.Store}
	h1.SetMode(os.ModeSymlink | 0o777)
	w1, err := zw.CreateHeader(h1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w1.Write([]byte(".."))

	// 2. Entry traversing through the symlink directory "a/b/c/evil.txt".
	w2, err := zw.Create("a/b/c/evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("pwned"))
	_ = zw.Close()
	_ = f.Close()

	if err := extractZipSafe(zipPath, outDir); err == nil {
		t.Fatalf("expected symlink directory traversal in zip to be rejected")
	}
	if _, err := os.Stat(escapeTarget); !os.IsNotExist(err) {
		t.Fatalf("escape target was unexpectedly created")
	}

	// Also test regular file colliding with an existing symlink entry.
	zipPath2 := filepath.Join(dir, "symlink_collide.zip")
	f2, err := os.Create(zipPath2)
	if err != nil {
		t.Fatal(err)
	}
	zw2 := zip.NewWriter(f2)
	hs := &zip.FileHeader{Name: "sub/link", Method: zip.Store}
	hs.SetMode(os.ModeSymlink | 0o777)
	ws, _ := zw2.CreateHeader(hs)
	_, _ = ws.Write([]byte("target"))
	wf, _ := zw2.Create("sub/link")
	_, _ = wf.Write([]byte("overwrite"))
	_ = zw2.Close()
	_ = f2.Close()

	if err := extractZipSafe(zipPath2, filepath.Join(dir, "out2")); err == nil {
		t.Fatalf("expected regular file colliding with symlink to be rejected")
	}
}

func TestBrowserProcCloseConcurrentAndStopIfActive(t *testing.T) {
	bp := &browserProc{done: make(chan struct{})}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bp.close()
		}()
	}
	wg.Wait()

	// stopIfActive must not stop a newer active session when an old idle timer fires.
	m := NewManager(t.TempDir())
	oldBP := &browserProc{done: make(chan struct{})}
	newBP := &browserProc{done: make(chan struct{})}
	m.sessMu.Lock()
	m.active = newBP
	m.sessMu.Unlock()

	m.stopIfActive(oldBP)
	select {
	case <-newBP.done:
		t.Fatalf("stopIfActive(oldBP) closed newer active session")
	default:
	}
	if !m.Running() {
		t.Fatalf("expected newer session to remain active")
	}
	m.stopIfActive(newBP)
	if m.Running() {
		t.Fatalf("expected stopIfActive(newBP) to stop idle current session")
	}
}

func TestSanitizeNavigateURLBlocksSelfLoopback(t *testing.T) {
	for _, blocked := range []string{
		"http://192.168.1.10:9705/",
		"http://127.0.0.1:9705/",
		"http://127.1:9705/",
		"http://2130706433:9705/",
		"http://0x7f000001:9705/",
		"http://localhost:9705/#settings",
		"http://localhost.:9705/",
		"http://sub.localhost:9705/",
		"http://[::1]:9705/api/v1/health",
	} {
		if _, err := SanitizeNavigateURL(blocked, "192.168.1.10:9705"); err == nil {
			t.Errorf("SanitizeNavigateURL(%q) succeeded, want error blocking self-navigation", blocked)
		}
	}
	for _, allowed := range []string{
		"http://127.0.0.1:8080/",
		"https://example.com/",
	} {
		if _, err := SanitizeNavigateURL(allowed, "192.168.1.10:9705"); err != nil {
			t.Errorf("SanitizeNavigateURL(%q) = %v, want allowed", allowed, err)
		}
	}
}

func TestBrowserChildEnvStripsVibarrSecrets(t *testing.T) {
	t.Setenv("VIBARR_TEST_SECRET_TOKEN", "do-not-leak")
	env := browserChildEnv("/tmp/profile")
	for _, kv := range env {
		if strings.HasPrefix(kv, "VIBARR_") || strings.Contains(kv, "do-not-leak") {
			t.Fatalf("browserChildEnv leaked sensitive parent env var: %q", kv)
		}
	}
}

func TestCDPCallSurfacesProtocolError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		raw, err := ws.ReadText()
		if err != nil {
			return
		}
		var req struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(raw, &req)
		reply, _ := json.Marshal(map[string]any{
			"id":    req.ID,
			"error": map[string]any{"code": -32601, "message": "Method not allowed"},
		})
		_ = ws.WriteText(reply)
		_, _ = ws.ReadText()
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, err := DialLocalWS(wsURL, 2*time.Second)
	if err != nil {
		t.Fatalf("DialLocalWS: %v", err)
	}
	bp := &browserProc{
		cdp:     conn,
		pending: map[int64]chan cdpReply{},
		done:    make(chan struct{}),
	}
	go bp.readCDPLoop()
	defer bp.close()

	if _, err := bp.cdpCall("Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}); err == nil || !strings.Contains(err.Error(), "Method not allowed") {
		t.Fatalf("cdpCall on CDP error reply = %v, want protocol error", err)
	}
}

func TestBuiltInBrowserNeverAsksForTheSystemKeychain(t *testing.T) {
	args := browserLaunchArgs(t.TempDir(), 1024, 640)
	for _, want := range []string{"--use-mock-keychain", "--password-store=basic"} {
		found := false
		for _, a := range args {
			if a == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("launch arguments lack %s: %v", want, args)
		}
	}
	if args[len(args)-1] != "about:blank" {
		t.Fatalf("the start page must stay the last argument, got %q", args[len(args)-1])
	}
}
