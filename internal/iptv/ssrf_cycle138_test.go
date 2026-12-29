package iptv

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckDialAddressBlocksMetadataAndAllowsLAN_Cycle138(t *testing.T) {
	blocked := []string{
		"169.254.169.254:80",
		"[::ffff:169.254.169.254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[fd00:ec2::254]:80",
		"[fe80::1]:80",
		"224.0.0.1:5000",
		"0.0.0.0:80",
		"[::]:80",
	}
	for _, addr := range blocked {
		if err := CheckDialAddress(addr); err == nil {
			t.Fatalf("expected CheckDialAddress(%q) to fail, got nil", addr)
		}
	}

	allowed := []string{
		"127.0.0.1:9191",
		"[::1]:8080",
		"192.168.1.50:5004",
		"10.255.0.1:34400",
		"172.17.0.2:8080",
		"93.184.216.34:443",
	}
	for _, addr := range allowed {
		if err := CheckDialAddress(addr); err != nil {
			t.Fatalf("expected CheckDialAddress(%q) to succeed, got %v", addr, err)
		}
	}
}

func TestRemuxBlocksMetadataBeforeSpawningFFmpeg_Cycle138(t *testing.T) {
	svc := &Service{
		streamClient: newHTTPClient(0, 5*time.Second),
		segAEAD:      newSegmentAEAD(),
		Now:          time.Now,
		FFmpegPath:   func() string { return "/nonexistent/should-not-exec" },
		remuxSem:     make(chan struct{}, 1),
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/iptv/stream/7?remux=1", nil)
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, req, StreamTarget{ID: 7, URL: "http://169.254.169.254/live.ts"})

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected HTTP 502 for metadata remux target, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "security policy") {
		t.Fatalf("expected security policy detail, got %q", rec.Body.String())
	}
}

func TestHTTPClientBlocksRedirectToMetadata_Cycle138(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	c := newHTTPClient(5*time.Second, 3*time.Second)
	resp, err := c.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected redirect to cloud metadata to be blocked by dialer control")
	}
	if !strings.Contains(err.Error(), "iptv dial blocked") {
		t.Fatalf("expected iptv dial blocked error, got: %v", err)
	}
}
