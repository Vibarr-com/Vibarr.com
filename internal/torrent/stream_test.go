package torrent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type memPieceCache struct {
	mu     sync.Mutex
	data   map[int64][]byte
	pinned map[int64]bool
}

func newMemPieceCache() *memPieceCache {
	return &memPieceCache{data: map[int64][]byte{}, pinned: map[int64]bool{}}
}

func (m *memPieceCache) Put(key int64, data []byte) error {
	m.mu.Lock()
	m.data[key] = append([]byte(nil), data...)
	m.mu.Unlock()
	return nil
}

func (m *memPieceCache) ReadAt(key int64, p []byte, off int64) (int, error) {
	m.mu.Lock()
	b, ok := m.data[key]
	m.mu.Unlock()
	if !ok {
		return 0, io.ErrUnexpectedEOF
	}
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	return copy(p, b[off:]), nil
}

func (m *memPieceCache) Get(key int64) ([]byte, error) {
	m.mu.Lock()
	b, ok := m.data[key]
	m.mu.Unlock()
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}
	return append([]byte(nil), b...), nil
}

func (m *memPieceCache) Has(key int64) bool {
	m.mu.Lock()
	_, ok := m.data[key]
	m.mu.Unlock()
	return ok
}

func (m *memPieceCache) Pin(key int64) {
	m.mu.Lock()
	m.pinned[key] = true
	m.mu.Unlock()
}

func (m *memPieceCache) Evict(key int64) {
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
}

func buildTestSingleFileTorrent(t *testing.T, name string, payload []byte, pieceLen int64, webSeeds []string) []byte {
	t.Helper()
	var pieces []byte
	for off := int64(0); off < int64(len(payload)); off += pieceLen {
		end := min(off+pieceLen, int64(len(payload)))
		h := sha1.Sum(payload[off:end])
		pieces = append(pieces, h[:]...)
	}
	info := map[string]any{
		"name":         name,
		"piece length": pieceLen,
		"length":       int64(len(payload)),
		"pieces":       string(pieces),
	}
	top := map[string]any{
		"info": info,
	}
	if len(webSeeds) == 1 {
		top["url-list"] = webSeeds[0]
	} else if len(webSeeds) > 1 {
		ws := make([]any, len(webSeeds))
		for i, u := range webSeeds {
			ws[i] = u
		}
		top["url-list"] = ws
	}
	raw, err := Encode(top)
	if err != nil {
		t.Fatalf("encode test torrent: %v", err)
	}
	return raw
}

func TestStreamSessionWebSeedSeekEvictAndPromote(t *testing.T) {
	// 1.5 MiB deterministic payload across 24 pieces of 64 KiB.
	const pieceLen = 64 << 10
	payload := make([]byte, 24*pieceLen)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "sample_movie.mkv", time.Now(), bytes.NewReader(payload))
	}))
	defer wsSrv.Close()

	torrentBytes := buildTestSingleFileTorrent(t, "sample_movie.mkv", payload, pieceLen, []string{wsSrv.URL + "/"})

	eng := New(Options{AllowLocal: true, TickInterval: 100 * time.Millisecond})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.RequireVPN = false
	cfg.ListenPort = 0
	if err := eng.ApplyConfig(cfg); err != nil {
		t.Fatalf("configure engine: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	cache := newMemPieceCache()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sess, err := eng.OpenStream(ctx, StreamOptions{
		TorrentData:     torrentBytes,
		Cache:           cache,
		FileIndex:       -1,
		HeadTailBytes:   pieceLen, // pin piece 0 and piece 23
		ReadaheadPieces: 4,
	})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if sess.FileName() != "sample_movie.mkv" || sess.FileSize() != int64(len(payload)) {
		t.Fatalf("unexpected file metadata: name=%q size=%d", sess.FileName(), sess.FileSize())
	}
	if !cache.pinned[0] || !cache.pinned[23] {
		t.Fatalf("expected head (0) and tail (23) pieces to be pinned, got %+v", cache.pinned)
	}

	// Read tail (simulating FFmpeg probing MKV Cues / MP4 moov at EOF).
	r1, err := sess.OpenReader(ctx)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer r1.Close()
	if _, err := r1.Seek(int64(len(payload))-4096, io.SeekStart); err != nil {
		t.Fatalf("seek tail: %v", err)
	}
	tailBuf := make([]byte, 4096)
	if _, err := io.ReadFull(r1, tailBuf); err != nil {
		t.Fatalf("read tail: %v", err)
	}
	if !bytes.Equal(tailBuf, payload[len(payload)-4096:]) {
		t.Fatal("tail data mismatch")
	}

	// Read middle piece 10, then simulate cache eviction of piece 10, then seek back and re-read.
	midOff := int64(10 * pieceLen)
	if _, err := r1.Seek(midOff, io.SeekStart); err != nil {
		t.Fatalf("seek mid: %v", err)
	}
	midBuf := make([]byte, 8192)
	if _, err := io.ReadFull(r1, midBuf); err != nil {
		t.Fatalf("read mid: %v", err)
	}
	if !bytes.Equal(midBuf, payload[midOff:midOff+8192]) {
		t.Fatal("mid data mismatch")
	}

	// Evict piece 10 from cache + notify session, then re-read piece 10 — must transparently re-fetch, never EOF!
	cache.Evict(10)
	sess.OnEvict(10)
	if _, err := r1.Seek(midOff, io.SeekStart); err != nil {
		t.Fatalf("seek back to evicted piece: %v", err)
	}
	midBuf2 := make([]byte, 8192)
	if _, err := io.ReadFull(r1, midBuf2); err != nil {
		t.Fatalf("re-read evicted piece failed: %v", err)
	}
	if !bytes.Equal(midBuf2, payload[midOff:midOff+8192]) {
		t.Fatal("re-fetched evicted piece mismatch")
	}

	// Promote cached pieces to a permanent download engine (1-click "Download & Keep").
	saveDir := t.TempDir()
	mainEng := New(Options{
		AllowLocal:     true,
		DefaultSaveDir: func() string { return saveDir },
		TickInterval:   200 * time.Millisecond,
	})
	mcfg := DefaultConfig()
	mcfg.Enabled = false // verify pre-populated progress before any network fetch
	mcfg.RequireVPN = false
	mcfg.SaveDir = saveDir
	if err := mainEng.ApplyConfig(mcfg); err != nil {
		t.Fatalf("configure main engine: %v", err)
	}
	defer func() { _ = mainEng.Shutdown(context.Background()) }()

	st, err := mainEng.ImportSeededPieces(sess.MetaInfo(), AddOptions{Title: "Sample Movie", Paused: true}, func(idx int) ([]byte, bool) {
		b, err := cache.Get(int64(idx))
		return b, err == nil
	})
	if err != nil {
		t.Fatalf("ImportSeededPieces: %v", err)
	}
	if st.DoneBytes < 3*pieceLen {
		t.Fatalf("expected >= 3 pre-seeded pieces on promotion, got DoneBytes=%d", st.DoneBytes)
	}
}

func TestStreamSessionVPNKillSwitchWakesReader(t *testing.T) {
	const pieceLen = 64 << 10
	payload := make([]byte, 4*pieceLen)
	torrentBytes := buildTestSingleFileTorrent(t, "blocked.mkv", payload, pieceLen, nil)

	vpnUp := true
	var vpnMu sync.Mutex
	eng := New(Options{
		AllowLocal:   true,
		TickInterval: 50 * time.Millisecond,
		VPNCheck: func(context.Context) (bool, string) {
			vpnMu.Lock()
			defer vpnMu.Unlock()
			if vpnUp {
				return true, ""
			}
			return false, "tunnel dropped"
		},
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.RequireVPN = true
	cfg.ListenPort = 0
	if err := eng.ApplyConfig(cfg); err != nil {
		t.Fatalf("configure: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess, err := eng.OpenStream(context.Background(), StreamOptions{
		TorrentData: torrentBytes,
		Cache:       newMemPieceCache(),
		FileIndex:   -1,
	})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() { _ = sess.Close() }()

	r, err := sess.OpenReader(context.Background())
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer r.Close()

	errCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 1024)
		_, rerr := r.Read(buf)
		errCh <- rerr
	}()

	time.Sleep(80 * time.Millisecond)
	eng.blockTorrent(sess.t, "tunnel dropped")

	select {
	case rerr := <-errCh:
		if rerr != ErrVPNBlocked {
			t.Fatalf("expected ErrVPNBlocked, got %v", rerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not wake promptly on VPN kill-switch drop")
	}
}
