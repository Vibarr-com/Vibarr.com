package ondemand

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/torrent"
)

// TestLiveLegalBlenderStream verifies end-to-end streaming, Health Radar, ffprobe inspection,
// and mid-file seeking against a 100% legal Creative Commons Blender Open Movie torrent from archive.org.
// Opt-in only (skipped during offline CI unless VIBARR_LIVE_STREAM_TEST=1).
func TestLiveLegalBlenderStream(t *testing.T) {
	if os.Getenv("VIBARR_LIVE_STREAM_TEST") != "1" {
		t.Skip("set VIBARR_LIVE_STREAM_TEST=1 to run live public-domain streaming test")
	}

	const torrentURL = "https://archive.org/download/BigBuckBunny_124/BigBuckBunny_124_archive.torrent"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, torrentURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("download legal torrent: %v", err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch torrent HTTP %d err=%v", resp.StatusCode, err)
	}

	mi, err := torrent.ParseMetaInfo(raw)
	if err != nil {
		t.Fatalf("ParseMetaInfo: %v", err)
	}
	rep := ProbeTorrentHealth(mi, 0)
	t.Logf("Health Radar: status=%s streamable=%v file=%s size=%d webseeds=%d summary=%q",
		rep.Status, rep.Streamable, rep.FileName, rep.FileSize, rep.WebSeedCount, rep.Summary)
	if !rep.Streamable {
		t.Fatalf("expected legal Blender torrent to be streamable, got %+v", rep)
	}

	cache, err := NewChunkCache(ChunkCacheOptions{
		Dir:      filepath.Join(t.TempDir(), "bbb"),
		CapBytes: 64 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	eng := torrent.New(torrent.Options{TickInterval: 200 * time.Millisecond})
	cfg := torrent.DefaultConfig()
	cfg.Enabled = true
	cfg.RequireVPN = false
	cfg.ListenPort = 0
	if err := eng.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	sess, err := eng.OpenStream(ctx, torrent.StreamOptions{
		TorrentData:     raw,
		Cache:           cache,
		FileIndex:       -1,
		HeadTailBytes:   2 << 20,
		ReadaheadPieces: 4,
	})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() { _ = sess.Close() }()

	ls, err := NewLoopbackServer()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ls.Close() }()

	_, lbURL, err := ls.Register(sess.OpenReader, sess.FileName(), sess.FileSize())
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	ir, err := media.InspectLoopbackHTTP(ctx, lbURL, sess.FileName(), sess.FileSize())
	if err != nil {
		t.Fatalf("InspectLoopbackHTTP: %v", err)
	}
	t.Logf("FFprobe succeeded in %s: container=%s duration=%.1fs video=%dx%d (%s) audio=%d cacheUsed=%d KiB",
		time.Since(t0).Round(time.Millisecond), ir.Container, ir.DurationSeconds,
		ir.Video[0].Width, ir.Video[0].Height, ir.Video[0].Codec, len(ir.Audio), cache.UsedBytes()>>10)
	if ir.DurationSeconds < 60 || len(ir.Video) == 0 {
		t.Fatalf("unexpected probe result: %+v", ir)
	}

	// Mid-file seek test.
	r, err := sess.OpenReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	mid := sess.FileSize() / 2
	if _, err := r.Seek(mid, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	t1 := time.Now()
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("mid-file seek read failed: %v", err)
	}
	t.Logf("Mid-file seek read 64 KiB at offset %d in %s (cacheUsed=%d KiB)",
		mid, time.Since(t1).Round(time.Millisecond), cache.UsedBytes()>>10)
}
