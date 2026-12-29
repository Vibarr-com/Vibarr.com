package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayerStreamSetsExplicitVideoContentType(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()
	mediaDir := t.TempDir()

	// Write synthetic non-sniffable binary payloads so Content-Type must come from explicit mapping,
	// not /etc/mime.types or content sniffing.
	cases := []struct {
		rel  string
		want string
	}{
		{"Movies/Clip.mov", "video/quicktime"},
		{"Movies/Clip.mkv", "video/x-matroska"},
		{"Movies/Clip.m4v", "video/mp4"},
		{"Movies/Clip.mp4", "video/mp4"},
		{"Movies/Clip.webm", "video/webm"},
	}
	payload := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}
	for _, tc := range cases {
		full := filepath.Join(mediaDir, filepath.FromSlash(tc.rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	setup, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || setup.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	ownerCookie := setup.Cookies()[0]
	setup.Body.Close()

	dirJSON, _ := json.Marshal(mediaDir)
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/settings", strings.NewReader(`{"media_dir":`+string(dirJSON)+`}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.AddCookie(ownerCookie)
	patchResp, err := client.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	patchResp.Body.Close()

	for _, tc := range cases {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/stream?path="+url.QueryEscape(tc.rel), nil)
		req.AddCookie(ownerCookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("stream %s: %v", tc.rel, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %s: status=%d, want 200", tc.rel, resp.StatusCode)
		}
		got := resp.Header.Get("Content-Type")
		if got != tc.want {
			t.Errorf("stream %s Content-Type = %q, want %q", tc.rel, got, tc.want)
		}
	}
}
