package iptv

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ffmpeg names segment and variant links in its errors; those carry the provider login too.
func TestRemuxErrorLogHidesEveryProviderLink(t *testing.T) {
	dir := t.TempDir()
	ff := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\n" +
		"echo \"[hls @ 0x1] Error when loading first segment 'http://cdn.example/hls/acct77/secret88/9/seg1.ts'\" >&2\n" +
		"echo \"[http @ 0x2] Redirect to https://edge.example/play?username=acct77&password=secret88\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1?remux=1", nil).WithContext(ctx),
		StreamTarget{ID: 1, URL: "http://127.0.0.1:1/live/acct77/secret88/9.ts"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rec.Code)
	}
	out := logs.String() + rec.Body.String()
	if !strings.Contains(logs.String(), "remux") {
		t.Fatalf("expected a remux log line, got %q", logs.String())
	}
	for _, secret := range []string{"acct77", "secret88"} {
		if strings.Contains(out, secret) {
			t.Fatalf("provider login %q leaked: %s", secret, out)
		}
	}
}

func TestSegmentFetchErrorLogHidesProviderLogin(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	svc, _ := newTestService(t)
	tok := svc.sealSegment(1, "http://127.0.0.1:1/hls/acct77/secret88/9/seg1.ts")
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1?seg="+tok, nil),
		StreamTarget{ID: 1, URL: "http://127.0.0.1:1/live/acct77/secret88/9.m3u8"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "upstream error") {
		t.Fatalf("expected an upstream error log line, got %q", logs.String())
	}
	for _, secret := range []string{"acct77", "secret88"} {
		if strings.Contains(logs.String()+rec.Body.String(), secret) {
			t.Fatalf("provider login %q leaked: %s", secret, logs.String())
		}
	}
}
