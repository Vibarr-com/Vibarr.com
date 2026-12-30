package ondemand

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestChunkCacheConcurrentPutSameKeyAndMissingCleanup(t *testing.T) {
	dir := t.TempDir()
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: dir, CapBytes: MinCacheCapBytes})
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	payload := bytes.Repeat([]byte("V"), 4096)
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cache.Put(42, payload); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent Put on same key failed: %v", e)
	}
	if cache.UsedBytes() != 4096 {
		t.Fatalf("expected UsedBytes=4096, got %d", cache.UsedBytes())
	}

	// Externally unlink chunk file and verify ReadAt/Get cleans stale accounting.
	if err := os.Remove(filepath.Join(dir, "c_42.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Get(42); !errors.Is(err, ErrChunkNotFound) {
		t.Fatalf("expected ErrChunkNotFound for vanished chunk, got %v", err)
	}
	if cache.Has(42) || cache.UsedBytes() != 0 {
		t.Fatalf("expected stale entry dropped and UsedBytes=0, got has=%v used=%d", cache.Has(42), cache.UsedBytes())
	}
}

func TestProbeSourcePassesExplicitProtocolAndHandlesMagnetRedirect(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	var seenProto string
	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		AllowLocal:       true,
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) {
			return &nopArticleFetcher{}, nil
		},
		FetchRemoteBlob: func(_ context.Context, protocol, rawURL string) ([]byte, string, error) {
			seenProto = protocol
			if protocol == "torrent" {
				return nil, "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Sample.Movie", nil
			}
			return nil, "", errors.New("upstream unavailable")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown()

	ctx := context.Background()
	// 1. Usenet URL with NO "nzb" substring must still pass protocol="usenet".
	_, _, _ = mgr.ProbeSourceWithPayload(ctx, StreamSource{
		Protocol:  "usenet",
		SourceURI: "https://indexer.example/api?t=get&id=99999",
	})
	if seenProto != "usenet" {
		t.Fatalf("expected explicit protocol 'usenet' for URL without 'nzb', got %q", seenProto)
	}

	// 2. Torrent HTTP URL redirecting to magnet:? must probe cleanly as healthy streamable magnet.
	rep, _, err := mgr.ProbeSourceWithPayload(ctx, StreamSource{
		Protocol:  "torrent",
		SourceURI: "https://tracker.example/download/12345",
	})
	if err != nil {
		t.Fatalf("ProbeSourceWithPayload torrent magnet redirect: %v", err)
	}
	if seenProto != "torrent" || !rep.Streamable || rep.Status != "healthy" {
		t.Fatalf("expected healthy streamable magnet redirect, got proto=%q rep=%+v", seenProto, rep)
	}
}

type nopArticleFetcher struct{}

func (*nopArticleFetcher) Stat(context.Context, string) (bool, error) { return false, nil }
func (*nopArticleFetcher) FetchBody(context.Context, string) ([]byte, error) {
	return nil, errors.New("unused")
}
