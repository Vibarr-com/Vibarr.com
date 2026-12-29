package ondemand

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestChunkCachePinProtectEvictAndClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "session1")
	var mu sync.Mutex
	var evicted []int64
	protectedKey := int64(5)

	cache, err := NewChunkCache(ChunkCacheOptions{
		Dir:      dir,
		CapBytes: MinCacheCapBytes, // 16 MiB
		IsProtected: func(k int64) bool {
			return k == protectedKey
		},
		OnEvict: func(k int64) {
			mu.Lock()
			evicted = append(evicted, k)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewChunkCache: %v", err)
	}
	cache.Pin(0)
	cache.Pin(99)

	chunk := bytes.Repeat([]byte("A"), 4<<20) // 4 MiB per chunk
	// Put pinned head (0), pinned tail (99), protected (5), and 3 regular chunks (1, 2, 3) -> 24 MiB > 16 MiB cap.
	for _, k := range []int64{0, 99, 1, 2, 5, 3} {
		if err := cache.Put(k, chunk); err != nil {
			t.Fatalf("Put(%d): %v", k, err)
		}
	}
	if !cache.Has(0) || !cache.Has(99) || !cache.Has(5) {
		t.Fatalf("pinned or protected chunks were evicted: head=%v tail=%v prot=%v", cache.Has(0), cache.Has(99), cache.Has(5))
	}
	if cache.UsedBytes() > MinCacheCapBytes {
		t.Fatalf("cache exceeded cap: used=%d cap=%d", cache.UsedBytes(), MinCacheCapBytes)
	}
	mu.Lock()
	evCount := len(evicted)
	mu.Unlock()
	if evCount < 2 {
		t.Fatalf("expected at least 2 evictions, got %d (%v)", evCount, evicted)
	}

	if err := cache.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected cache directory to be removed on Close, stat err=%v", err)
	}
}

type nopReadSeekCloser struct{ *bytes.Reader }

func (n nopReadSeekCloser) Close() error { return nil }

func TestLoopbackServerAuthAndRangeRequests(t *testing.T) {
	ls, err := NewLoopbackServer()
	if err != nil {
		t.Fatalf("NewLoopbackServer: %v", err)
	}
	defer func() { _ = ls.Close() }()

	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB
	id, rawURL, err := ls.Register(func(ctx context.Context) (io.ReadSeekCloser, error) {
		return nopReadSeekCloser{bytes.NewReader(payload)}, nil
	}, "Big Buck Bunny.mkv", int64(len(payload)))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !ls.IsOwnedLoopbackURL(rawURL) {
		t.Fatalf("IsOwnedLoopbackURL returned false for %q", rawURL)
	}

	// Range request mid-stream.
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.Header.Set("Range", "bytes=1024-2047")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET range: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", resp.StatusCode)
	}
	if !bytes.Equal(body, payload[1024:2048]) {
		t.Fatal("range response payload mismatch")
	}

	// Bad token must 404.
	badResp, err := http.Get("http://" + ls.Addr() + "/s/deadbeef/Big_Buck_Bunny.mkv")
	if err != nil {
		t.Fatalf("GET bad token: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusNotFound {
		t.Fatalf("bad token status = %d, want 404", badResp.StatusCode)
	}

	// Unregister must immediately 404 subsequent requests.
	ls.Unregister(id)
	goneResp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET after unregister: %v", err)
	}
	goneResp.Body.Close()
	if goneResp.StatusCode != http.StatusNotFound {
		t.Fatalf("post-unregister status = %d, want 404", goneResp.StatusCode)
	}
}

func TestStoreLibraryFirstInvariantAndConfig(t *testing.T) {
	tmp := t.TempDir()
	dbm, err := db.Open(filepath.Join(tmp, "main.db"), filepath.Join(tmp, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = dbm.Close() }()

	ctx := context.Background()
	st := NewStore(dbm)

	// Attempting to save a stream source for a title NOT in the Library must fail!
	_, err = st.UpsertSource(ctx, StreamSource{
		MediaType: "movie", TitleID: 9999, Protocol: "torrent",
		ReleaseTitle: "Not In Library", SourceURI: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if err == nil {
		t.Fatal("expected Library-first invariant error when title does not exist")
	}

	// Insert a real movie into Library titles table.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var titleID int64
	if err := dbm.Main.QueryRowContext(ctx, `
		INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
		VALUES ('movie', 10378, 'Big Buck Bunny', 2008, 1, ?, ?) RETURNING id
	`, now, now).Scan(&titleID); err != nil {
		t.Fatalf("insert title: %v", err)
	}

	saved, err := st.UpsertSource(ctx, StreamSource{
		MediaType:           "movie",
		TitleID:             titleID,
		Protocol:            "torrent",
		ReleaseTitle:        "Big.Buck.Bunny.2008.1080p.WEB",
		SourceURI:           "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		InfoHash:            "0123456789abcdef0123456789abcdef01234567",
		FileName:            "Big_Buck_Bunny.mp4",
		FileSize:            123456789,
		HealthStatus:        "healthy",
		HealthSummary:       "12 seeds · MP4 ready",
		StreamableContainer: true,
	})
	if err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	list, err := st.ListForLibrary(ctx, "movie", titleID, 0)
	if err != nil || len(list) != 1 || list[0].ID != saved.ID {
		t.Fatalf("ListForLibrary = %+v, err=%v", list, err)
	}

	// Config persistence check.
	cfg := DefaultConfig()
	cfg.DeliveryMode = DeliveryModeOnDemand
	cfg.CacheCapMB = 4096
	if _, err := SaveConfig(ctx, dbm, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded := LoadConfig(ctx, dbm)
	if loaded.DeliveryMode != DeliveryModeOnDemand || loaded.CacheCapMB != 4096 {
		t.Fatalf("loaded config mismatch: %+v", loaded)
	}

	// Delete check.
	if err := st.DeleteSource(ctx, saved.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}
	if _, err := st.GetSource(ctx, saved.ID); !errors.Is(err, db.ErrDatabaseNewer) && err == nil {
		t.Fatal("expected deleted source lookup to fail")
	}
}
