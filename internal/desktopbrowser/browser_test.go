package desktopbrowser

import (
	"archive/zip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWSRoundtripSmallAndLargeFrames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			t.Errorf("UpgradeWS: %v", err)
			return
		}
		defer ws.Close()
		for {
			msg, err := ws.ReadText()
			if err != nil {
				return
			}
			if err := ws.WriteText(msg); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	cl, err := DialLocalWS(wsURL, 3*time.Second)
	if err != nil {
		t.Fatalf("DialLocalWS: %v", err)
	}
	defer cl.Close()

	// Small (<126), medium (126..65535), and large (>65535 JPEG-sized) messages.
	for _, size := range []int{24, 4096, 90000} {
		want := strings.Repeat("A", size)
		if err := cl.WriteText([]byte(want)); err != nil {
			t.Fatalf("WriteText(%d): %v", size, err)
		}
		got, err := cl.ReadText()
		if err != nil {
			t.Fatalf("ReadText(%d): %v", size, err)
		}
		if string(got) != want {
			t.Fatalf("mismatch at size %d: got len %d", size, len(got))
		}
	}
}

func TestSanitizeNavigateURL(t *testing.T) {
	// Allows standard URLs and turns search terms into DuckDuckGo search
	u, err := SanitizeNavigateURL("example.com", "198.51.100.10:9705")
	if err != nil || u != "https://example.com" {
		t.Fatalf("example.com -> %q, %v", u, err)
	}
	u, err = SanitizeNavigateURL("weather today", "198.51.100.10:9705")
	if err != nil || !strings.HasPrefix(u, "https://duckduckgo.com/?q=") {
		t.Fatalf("search -> %q, %v", u, err)
	}
	// Blocks dangerous schemes and self-origin loops
	for _, bad := range []string{
		"file:///etc/passwd",
		"chrome://settings",
		"javascript:alert(1)",
		"http://198.51.100.10:9705/",
		"http://198.51.100.10:9705/settings",
	} {
		if got, err := SanitizeNavigateURL(bad, "198.51.100.10:9705"); err == nil {
			t.Fatalf("expected %q to be blocked, got %q", bad, got)
		}
	}
}

func TestExtractZipSafeRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bad.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("evil"))
	_ = zw.Close()
	_ = f.Close()

	if err := extractZipSafe(zipPath, filepath.Join(dir, "out")); err == nil {
		t.Fatal("expected zip traversal to be rejected")
	}
}

func TestCleanStaleProfileLocks(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "Preferences")
	if err := os.WriteFile(keep, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		if err := os.Symlink("oldcontainer-1234", filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	cleanStaleProfileLocks(dir)
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, err=%v", name, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("expected profile data %s to be preserved, err=%v", keep, err)
	}
}

func TestSanitizeNavigateURLPreservesHTTPForLocalAndIPs(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://192.168.1.50:7878", "http://192.168.1.50:7878"},
		{"192.168.1.50:7878", "http://192.168.1.50:7878"},
		{"192.168.1.50:7878/settings", "http://192.168.1.50:7878/settings"},
		{"192.168.1.50", "http://192.168.1.50"},
		{"localhost:8989", "http://localhost:8989"},
		{"nas.local:8080", "http://nas.local:8080"},
		{"nas.local", "http://nas.local"},
		{"mediahost:7878", "http://mediahost:7878"},
		{"example.com", "https://example.com"},
		{"example.com:443", "https://example.com:443"},
		{"http://example.com", "http://example.com"},
	}
	for _, tc := range cases {
		got, err := SanitizeNavigateURL(tc.in, "192.168.1.50:9705")
		if err != nil {
			t.Fatalf("SanitizeNavigateURL(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("SanitizeNavigateURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestScreencastAckDelayPacesHighFPSFrames(t *testing.T) {
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if d := screencastAckDelay(0, base); d != 0 {
		t.Fatalf("first frame should ack immediately, got %v", d)
	}
	if d := screencastAckDelay(base.UnixNano(), base.Add(16*time.Millisecond)); d != screencastMinInterval-16*time.Millisecond {
		t.Fatalf("expected %v pacing delay for 16ms frame, got %v", screencastMinInterval-16*time.Millisecond, d)
	}
	if d := screencastAckDelay(base.UnixNano(), base.Add(100*time.Millisecond)); d != 0 {
		t.Fatalf("slow frame should ack immediately, got %v", d)
	}
}
