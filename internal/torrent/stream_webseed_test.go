package torrent

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func openWebSeedStream(t *testing.T, payload []byte, pieceLen int64, seeds []string) *StreamSession {
	t.Helper()
	torrentBytes := buildTestSingleFileTorrent(t, "sample_movie.mkv", payload, pieceLen, seeds)
	eng := New(Options{AllowLocal: true, TickInterval: 100 * time.Millisecond})
	cfg := DefaultConfig()
	cfg.Enabled, cfg.RequireVPN, cfg.ListenPort = true, false, 0
	if err := eng.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	sess, err := eng.OpenStream(ctx, StreamOptions{TorrentData: torrentBytes, Cache: newMemPieceCache(), FileIndex: -1, HeadTailBytes: pieceLen, ReadaheadPieces: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestWebSeedServingWrongBytesIsGivenUp(t *testing.T) {
	prev := webSeedRetryMin
	webSeedRetryMin = 5 * time.Millisecond
	t.Cleanup(func() { webSeedRetryMin = prev })

	const pieceLen = 64 << 10
	payload := make([]byte, 24*pieceLen)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	wrong := make([]byte, len(payload))
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.ServeContent(w, r, "sample_movie.mkv", time.Now(), bytes.NewReader(wrong))
	}))
	defer srv.Close()

	openWebSeedStream(t, payload, pieceLen, []string{srv.URL + "/"})
	deadline := time.Now().Add(10 * time.Second)
	for hits.Load() < webSeedMaxMismatches && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond)
	if n := hits.Load(); n != webSeedMaxMismatches {
		t.Fatalf("a web seed that only serves wrong bytes was fetched %d times, want it left alone after %d", n, webSeedMaxMismatches)
	}
}

func TestWebSeedAnsweringWithErrorsIsRetriedSlowerThenGivenUp(t *testing.T) {
	prev := webSeedRetryMin
	webSeedRetryMin = 5 * time.Millisecond
	t.Cleanup(func() { webSeedRetryMin = prev })

	const pieceLen = 64 << 10
	payload := make([]byte, 24*pieceLen)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	openWebSeedStream(t, payload, pieceLen, []string{srv.URL + "/"})
	deadline := time.Now().Add(10 * time.Second)
	for hits.Load() < webSeedMaxErrors && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond)
	if n := hits.Load(); n != webSeedMaxErrors {
		t.Fatalf("a web seed that always answers 503 was asked %d times, want it left alone after %d", n, webSeedMaxErrors)
	}
}

func TestWebSeedBadSeedDoesNotStopGoodSeed(t *testing.T) {
	const pieceLen = 64 << 10
	payload := make([]byte, 24*pieceLen)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	wrong := make([]byte, len(payload))
	var badHits atomic.Int64
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		http.ServeContent(w, r, "sample_movie.mkv", time.Now(), bytes.NewReader(wrong))
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "sample_movie.mkv", time.Now(), bytes.NewReader(payload))
	}))
	defer good.Close()

	sess := openWebSeedStream(t, payload, pieceLen, []string{bad.URL + "/", good.URL + "/"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rd, err := sess.OpenReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	got, err := io.ReadAll(rd)
	if err != nil {
		t.Fatalf("read through the good seed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("stream content differs from the file")
	}
	if n := badHits.Load(); n != webSeedMaxMismatches {
		t.Fatalf("the seed serving wrong bytes was fetched %d times, want it left alone after %d", n, webSeedMaxMismatches)
	}
}
