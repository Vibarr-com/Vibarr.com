package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Providers often hand out HLS playlists on links with no .m3u8 extension and a text/plain content
// type. The remuxer must still play them.
func TestServeStreamRemuxesExtensionlessHLS(t *testing.T) {
	ff := defaultFFmpegPath()
	if ff == "" || testing.Short() {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	gen := execCommand(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "3", "-c:v", "mpeg2video", "-c:a", "mp2", "-f", "hls", "-hls_time", "1", "-hls_list_size", "0", filepath.Join(tmp, "index.m3u8"))
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot generate a test stream: %v %s", err, out)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live/user/pass/42" {
			body, _ := os.ReadFile(filepath.Join(tmp, "index.m3u8"))
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(body)
			return
		}
		http.ServeFile(w, r, filepath.Join(tmp, filepath.Base(r.URL.Path)))
	}))
	defer up.Close()

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }
	for _, query := range []string{"", "?remux=1"} {
		rec := httptest.NewRecorder()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1"+query, nil).WithContext(ctx), StreamTarget{ID: 1, URL: up.URL + "/live/user/pass/42"})
		cancel()
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" {
			t.Fatalf("query %q: %d %s", query, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		if b := rec.Body.Bytes(); len(b) < 12 || string(b[4:8]) != "ftyp" {
			t.Fatalf("query %q: expected fragmented MP4 output, got %d bytes", query, len(b))
		}
	}
}
