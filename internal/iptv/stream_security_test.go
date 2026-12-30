package iptv

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRewriteHLSDropsSessionDataWithProviderCredentials(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("https://tv.example/iptv/acct77/s3cretPass/index.m3u8")
	in := "#EXTM3U\n" +
		"#EXT-X-SESSION-DATA:DATA-ID=\"com.provider.auth\",VALUE=\"user=acct77&pass=s3cretPass\"\n" +
		"#EXT-X-SESSION-DATA:DATA-ID=\"com.provider.ok\",VALUE=\"hd-tier\"\n" +
		"#EXTINF:6.0,Live s3cretPass feed\n" +
		"seg1.ts\n" +
		"#EXT-X-ENDLIST\n"

	out := string(svc.rewriteHLS([]byte(in), base, 7))
	for _, secret := range []string{"acct77", "s3cretPass"} {
		if strings.Contains(out, secret) {
			t.Fatalf("rewritten playlist leaked provider credential %q:\n%s", secret, out)
		}
	}
	if strings.Contains(out, "com.provider.auth") {
		t.Fatalf("credential-bearing session-data tag must be dropped:\n%s", out)
	}
	if !strings.Contains(out, `DATA-ID="com.provider.ok"`) {
		t.Fatalf("benign session-data tag should be preserved:\n%s", out)
	}
	if !strings.Contains(out, "#EXTINF:6.0,\n7?seg=") {
		t.Fatalf("EXTINF duration must be kept with title stripped:\n%s", out)
	}
}

func TestPublicHLSRemuxFallsBackToGuardedProxyAndBlocksLoopbackSegments(t *testing.T) {
	// Local secret service that a public provider's playlist must never reach.
	var localHits atomic.Int32
	localSecret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits.Add(1)
		_, _ = w.Write([]byte("LOCAL-INTERNAL-SECRET"))
	}))
	defer localSecret.Close()

	// Simulated public provider serving an HLS playlist whose segment points at 127.0.0.1.
	playlistBody := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\n" +
		localSecret.URL + "/secret.ts\n#EXT-X-ENDLIST\n"
	pubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte(playlistBody))
	}))
	defer pubSrv.Close()

	// Fake ffmpeg binary that would fail the test if invoked for a public HLS channel.
	var ffCalledFile = filepath.Join(t.TempDir(), "ffmpeg-ran")
	ff := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ntouch " + ffCalledFile + "\nexit 1\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }

	// Wire streamClient so public host "public-iptv.example" dials pubSrv while stream_guard still
	// classifies "public-iptv.example" as a public host (and blocks any dial to 127.0.0.1 for segments).
	pubAddr := pubSrv.Listener.Addr().String()
	baseTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if strings.EqualFold(host, "public-iptv.example") {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, pubAddr)
			}
			if err := guardDial(ctx, addr); err != nil {
				return nil, err
			}
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
		},
	}
	svc.streamClient = &http.Client{Transport: baseTransport, Timeout: 10 * time.Second}

	// Test both explicit .m3u8 URL (?remux=1) and extensionless URL (auto remux).
	for _, tc := range []struct {
		name  string
		url   string
		query string
	}{
		{"m3u8_remux1", "http://public-iptv.example/live/index.m3u8", "?remux=1"},
		{"extensionless_auto", "http://public-iptv.example/live/stream42", ""},
		{"extensionless_remux1", "http://public-iptv.example/live/stream42", "?remux=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(ffCalledFile)
			rec := httptest.NewRecorder()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			svc.ServeStream(rec, httptest.NewRequest(http.MethodGet, "/s/1"+tc.query, nil).WithContext(ctx),
				StreamTarget{ID: 1, URL: tc.url})

			if _, err := os.Stat(ffCalledFile); err == nil {
				t.Fatalf("ffmpeg must NOT be invoked for public HLS channel %s", tc.url)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("expected guarded HLS proxy 200 fallback, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Header().Get("Content-Type"), "mpegurl") {
				t.Fatalf("expected rewritten mpegurl response, got %q", rec.Header().Get("Content-Type"))
			}
			// Extract the proxied segment token and verify fetching it is blocked by streamGuard.
			var segPath string
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				if strings.HasPrefix(line, "1?seg=") {
					segPath = line
					break
				}
			}
			if segPath == "" {
				t.Fatalf("expected proxied segment token in playlist:\n%s", rec.Body.String())
			}
			segRec := httptest.NewRecorder()
			svc.ServeStream(segRec, httptest.NewRequest(http.MethodGet, "/s/"+segPath, nil).WithContext(ctx),
				StreamTarget{ID: 1, URL: tc.url})
			if segRec.Code != http.StatusBadGateway {
				t.Fatalf("loopback segment from public playlist must be blocked with 502, got %d: %s", segRec.Code, segRec.Body.String())
			}
			if localHits.Load() != 0 {
				t.Fatalf("local loopback service was reached %d time(s)!", localHits.Load())
			}
		})
	}
}
