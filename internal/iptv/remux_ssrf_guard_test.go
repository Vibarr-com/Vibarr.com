package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRemuxBlocksRedirectToMetadataBeforeSpawningFFmpeg(t *testing.T) {
	// A local/LAN stream server redirecting to cloud metadata must be stopped by Go's
	// guarded HTTP client before ffmpeg is ever started.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer up.Close()

	argsFile := filepath.Join(t.TempDir(), "ffmpeg-args.txt")
	ff := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsFile + "\"\nexit 1\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }

	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc.ServeStream(rec, httptest.NewRequest(http.MethodGet, "/s/1?remux=1", nil).WithContext(ctx),
		StreamTarget{ID: 1, URL: up.URL + "/live/acct77/secret88/1.ts"})

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for metadata redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	if raw, err := os.ReadFile(argsFile); err == nil {
		t.Fatalf("ffmpeg must NOT be spawned when upstream redirects to metadata; got args:\n%s", string(raw))
	}
}

func TestRemuxNeverPassesUpstreamURLOrCredentialsToFFmpegArgv(t *testing.T) {
	// Serve valid MPEG-TS sync bytes so remux enters ffmpeg, and verify ffmpeg receives
	// pipe:0 (never the upstream URL or provider credentials in process argv).
	tsChunk := make([]byte, 188*8)
	for i := 0; i < len(tsChunk); i += 188 {
		tsChunk[i] = 0x47
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(tsChunk)
	}))
	defer up.Close()

	argsFile := filepath.Join(t.TempDir(), "ffmpeg-args.txt")
	ff := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsFile + "\"\nprintf '\\000\\000\\000\\020ftypisom'\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }

	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc.ServeStream(rec, httptest.NewRequest(http.MethodGet, "/s/1?remux=1", nil).WithContext(ctx),
		StreamTarget{ID: 1, URL: up.URL + "/live/acct77/secret88/stream.ts"})

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("expected fake ffmpeg to run and record args: %v (HTTP %d %s)", err, rec.Code, rec.Body.String())
	}
	argsStr := string(raw)
	for _, forbidden := range []string{"acct77", "secret88", up.URL, "http,https"} {
		if strings.Contains(argsStr, forbidden) {
			t.Fatalf("ffmpeg argv must not contain %q; got:\n%s", forbidden, argsStr)
		}
	}
	if !strings.Contains(argsStr, "pipe:0") {
		t.Fatalf("expected binary remux to feed ffmpeg via pipe:0; got:\n%s", argsStr)
	}
}

func TestHomeNetworkTunerCannotPivotToLoopback(t *testing.T) {
	ctx := withStreamGuard(context.Background(), "http://192.168.1.50:5004/auto/v5.1")
	if err := checkStreamTarget(ctx, mustURL(t, "http://192.168.1.50:5004/seg.ts")); err != nil {
		t.Fatalf("same-LAN segment should remain allowed: %v", err)
	}
	for _, target := range []string{
		"http://127.0.0.1:9705/api/v1/settings",
		"http://[::1]:9705/api/v1/settings",
	} {
		if err := checkStreamTarget(ctx, mustURL(t, target)); err == nil {
			t.Errorf("non-loopback LAN tuner must not pivot to loopback target %s", target)
		}
	}
	for _, addr := range []string{"127.0.0.1:9705", "[::1]:9705"} {
		if err := guardDial(ctx, addr); err == nil {
			t.Errorf("non-loopback LAN tuner must not dial loopback address %s", addr)
		}
	}
}

func TestDualRecordDNSCannotClaimPrivateStreamPrivileges(t *testing.T) {
	prev := streamLookupNetIP
	t.Cleanup(func() {
		streamLookupNetIP = prev
		hostPrivacy.Lock()
		delete(hostPrivacy.m, "dual-record.example")
		hostPrivacy.Unlock()
	})
	hostPrivacy.Lock()
	delete(hostPrivacy.m, "dual-record.example")
	hostPrivacy.Unlock()
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		if host == "dual-record.example" {
			return []netip.Addr{
				netip.MustParseAddr("10.0.0.1"),
				netip.MustParseAddr("203.0.113.5"),
			}, nil
		}
		return prev(ctx, network, host)
	}

	// A channel hosted on dual-record.example must NOT be treated as a home-network tuner.
	ctx := withStreamGuard(context.Background(), "http://dual-record.example/live/stream.m3u8")
	if !isPublicStreamURL(context.Background(), "http://dual-record.example/live/stream.m3u8") {
		t.Fatalf("dual-record DNS host must be classified as public")
	}
	for _, target := range []string{"http://127.0.0.1:9705/api/v1/settings", "http://192.168.1.1/admin"} {
		if err := checkStreamTarget(ctx, mustURL(t, target)); err == nil {
			t.Errorf("dual-record DNS channel must not reach %s", target)
		}
	}
	if err := guardDial(ctx, "127.0.0.1:9705"); err == nil {
		t.Errorf("dual-record DNS channel must not dial 127.0.0.1")
	}

	// Conversely, a genuine public channel must STILL be blocked from fetching dual-record.example
	// because one of its DNS records is private.
	pubCtx := withStreamGuard(context.Background(), "http://203.0.113.5/live.m3u8")
	if err := checkStreamTarget(pubCtx, mustURL(t, "http://dual-record.example/seg.ts")); err == nil {
		t.Errorf("public channel must not fetch target with any private DNS record")
	}
}

func TestLocalHLSRemuxRelayHidesCredentialsAndBlocksMetadataSegment(t *testing.T) {
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,secret88\nhttp://169.254.169.254/latest/meta-data/iam/\n#EXT-X-ENDLIST\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(playlist))
	}))
	defer up.Close()

	argsFile := filepath.Join(t.TempDir(), "ffmpeg-args.txt")
	plFile := filepath.Join(t.TempDir(), "relay-playlist.txt")
	segStatusFile := filepath.Join(t.TempDir(), "seg-status.txt")
	ff := filepath.Join(t.TempDir(), "ffmpeg")
	// Fake ffmpeg records its argv, fetches the ephemeral relay playlist, and tries to fetch the
	// rewritten metadata segment URL through the relay (which must fail with HTTP 502).
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"" + argsFile + "\"\n" +
		"relay_url=\"\"\n" +
		"prev=\"\"\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$prev\" = \"-i\" ]; then relay_url=\"$a\"; fi\n" +
		"  prev=\"$a\"\n" +
		"done\n" +
		"curl -sS \"$relay_url\" > \"" + plFile + "\"\n" +
		"seg_path=$(grep '^/' \"" + plFile + "\" | head -n 1)\n" +
		"base=$(printf '%s' \"$relay_url\" | sed -E 's#(http://[^/]+).*#\\1#')\n" +
		"curl -s -o /dev/null -w '%{http_code}' \"${base}${seg_path}\" > \"" + segStatusFile + "\"\n" +
		"exit 1\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }

	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc.ServeStream(rec, httptest.NewRequest(http.MethodGet, "/s/1?remux=1", nil).WithContext(ctx),
		StreamTarget{ID: 1, URL: up.URL + "/live/acct77/secret88/42"})

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("expected relay ffmpeg to run: %v (HTTP %d %s)", err, rec.Code, rec.Body.String())
	}
	argsStr := string(rawArgs)
	for _, forbidden := range []string{"acct77", "secret88", up.URL, "169.254.169.254", "https"} {
		if strings.Contains(argsStr, forbidden) {
			t.Fatalf("ffmpeg HLS relay argv must not contain %q; got:\n%s", forbidden, argsStr)
		}
	}
	rawPL, err := os.ReadFile(plFile)
	if err != nil {
		t.Fatalf("read relay playlist: %v", err)
	}
	if strings.Contains(string(rawPL), "169.254.169.254") || strings.Contains(string(rawPL), "secret88") {
		t.Fatalf("relay playlist leaked upstream address or secret:\n%s", string(rawPL))
	}
	segStatus, err := os.ReadFile(segStatusFile)
	if err != nil {
		t.Fatalf("read relay segment status: %v", err)
	}
	if strings.TrimSpace(string(segStatus)) != "502" {
		t.Fatalf("relay segment pointing at cloud metadata returned HTTP %q, want 502", strings.TrimSpace(string(segStatus)))
	}
}
