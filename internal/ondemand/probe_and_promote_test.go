package ondemand

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type rar4TestEntry struct {
	name          string
	payload       []byte
	unpackedTotal int64
	method        byte // 0x30 = Store, 0x33 = Normal compression
}

func buildRAR4MultiEntryVolume(entries []rar4TestEntry) []byte {
	var out bytes.Buffer
	out.Write([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00})
	mainHdr := make([]byte, 13)
	mainHdr[2] = 0x73
	binary.LittleEndian.PutUint16(mainHdr[5:7], 13)
	out.Write(mainHdr)

	for _, e := range entries {
		nameBytes := []byte(e.name)
		hsize := 32 + len(nameBytes)
		fh := make([]byte, hsize)
		fh[2] = 0x74
		binary.LittleEndian.PutUint16(fh[5:7], uint16(hsize))
		binary.LittleEndian.PutUint32(fh[7:11], uint32(len(e.payload)))
		binary.LittleEndian.PutUint32(fh[11:15], uint32(e.unpackedTotal))
		fh[25] = e.method
		binary.LittleEndian.PutUint16(fh[26:28], uint16(len(nameBytes)))
		copy(fh[32:], nameBytes)
		out.Write(fh)
		out.Write(e.payload)
	}
	return out.Bytes()
}

func TestProbeNZBHealthRAREntrySelection(t *testing.T) {
	nfo := []byte("release info")
	video := make([]byte, 4096)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})

	t.Run("compressed nfo before store mkv is healthy", func(t *testing.T) {
		vol := buildRAR4MultiEntryVolume([]rar4TestEntry{
			{name: "release.nfo", payload: nfo, unpackedTotal: int64(len(nfo)), method: 0x33},
			{name: "Movie.2026.mkv", payload: video, unpackedTotal: int64(len(video)), method: 0x30},
		})
		articles := map[string][]byte{}
		nzbXML := buildTestNZB([]struct {
			name string
			data []byte
		}{{name: "release.part01.rar", data: vol}}, 64<<10, articles)

		rep := ProbeNZBHealth(context.Background(), nzbXML, &mockNNTPFetcher{articles: articles})
		if !rep.Streamable || rep.Status != "healthy" || rep.Container != "rar4-store" {
			t.Fatalf("expected healthy rar4-store, got %+v", rep)
		}
		if rep.FileName != "Movie.2026.mkv" || rep.FileSize != int64(len(video)) {
			t.Fatalf("expected primary video Movie.2026.mkv (%d bytes), got %q (%d bytes)", len(video), rep.FileName, rep.FileSize)
		}
	})

	t.Run("store nfo before compressed mkv is unstreamable", func(t *testing.T) {
		vol := buildRAR4MultiEntryVolume([]rar4TestEntry{
			{name: "release.nfo", payload: nfo, unpackedTotal: int64(len(nfo)), method: 0x30},
			{name: "Movie.2026.mkv", payload: video, unpackedTotal: int64(len(video)), method: 0x33},
		})
		articles := map[string][]byte{}
		nzbXML := buildTestNZB([]struct {
			name string
			data []byte
		}{{name: "release.part01.rar", data: vol}}, 64<<10, articles)

		rep := ProbeNZBHealth(context.Background(), nzbXML, &mockNNTPFetcher{articles: articles})
		if rep.Streamable || rep.Status != "unstreamable" || rep.Container != "rar-compressed" {
			t.Fatalf("expected unstreamable rar-compressed, got %+v", rep)
		}
	})

	t.Run("obfuscated entry falls back to largest non-auxiliary entry", func(t *testing.T) {
		vol := buildRAR4MultiEntryVolume([]rar4TestEntry{
			{name: "subs.srt", payload: nfo, unpackedTotal: int64(len(nfo)), method: 0x33},
			{name: "a9f8e7d6c5", payload: video, unpackedTotal: int64(len(video)), method: 0x30},
		})
		articles := map[string][]byte{}
		nzbXML := buildTestNZB([]struct {
			name string
			data []byte
		}{{name: "pack.part01.rar", data: vol}}, 64<<10, articles)

		rep := ProbeNZBHealth(context.Background(), nzbXML, &mockNNTPFetcher{articles: articles})
		if !rep.Streamable || rep.Status != "healthy" || rep.Container != "rar4-store" {
			t.Fatalf("expected healthy rar4-store for obfuscated video, got %+v", rep)
		}
		if rep.FileName != "a9f8e7d6c5" {
			t.Fatalf("expected obfuscated entry a9f8e7d6c5, got %q", rep.FileName)
		}
	})
}

func TestPromoteToLibraryConcurrentIdempotentAndRollback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var failFirst atomic.Bool
	failFirst.Store(true)

	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		PromoteUsenet: func(_ context.Context, _ StreamSource, _ []byte) (int64, error) {
			n := calls.Add(1)
			if failFirst.CompareAndSwap(true, false) {
				return 0, errors.New("temporary queue error")
			}
			if n == 2 {
				close(started)
				<-release
			}
			return 4200 + int64(n), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	sess := &ActiveSession{
		ID:        "s-promote",
		UserID:    1,
		Username:  "owner",
		Source:    StreamSource{Protocol: "usenet", ReleaseTitle: "Sample.2026"},
		rawNZB:    []byte("<nzb/>"),
		CreatedAt: time.Now(),
	}
	mgr.mu.Lock()
	mgr.sessions[sess.ID] = sess
	mgr.mu.Unlock()

	// Failed first attempt must roll back cleanly so a retry can succeed.
	if _, err := mgr.PromoteToLibrary(ctx, sess.ID); err == nil {
		t.Fatal("expected initial promotion error, got nil")
	}
	if sess.promoted.Load() {
		t.Fatal("session should not be marked promoted after failed attempt")
	}

	// Concurrent calls must serialize and invoke PromoteUsenet only once.
	const workers = 6
	results := make([]int64, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)

	go func() {
		defer wg.Done()
		results[0], errs[0] = mgr.PromoteToLibrary(ctx, sess.ID)
	}()
	<-started
	for i := 1; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = mgr.PromoteToLibrary(ctx, sess.ID)
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 2 {
		t.Fatalf("PromoteUsenet called %d times, want 2 (1 failed + 1 succeeded)", got)
	}
	wantID := results[0]
	if wantID == 0 || errs[0] != nil {
		t.Fatalf("first concurrent promotion failed: id=%d err=%v", wantID, errs[0])
	}
	for i := 1; i < workers; i++ {
		if errs[i] != nil || results[i] != wantID {
			t.Fatalf("worker %d got (id=%d, err=%v), want (%d, nil)", i, results[i], errs[i], wantID)
		}
	}

	// Subsequent call after completion returns cached download ID without re-invoking PromoteUsenet.
	id, err := mgr.PromoteToLibrary(ctx, sess.ID)
	if err != nil || id != wantID {
		t.Fatalf("repeat PromoteToLibrary = (%d, %v), want (%d, nil)", id, err, wantID)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("PromoteUsenet called %d times after repeat, want 2", got)
	}
}
