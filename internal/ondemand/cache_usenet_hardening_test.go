package ondemand

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
)

func encodeTestYEnc(name string, partNum, totalParts int, totalSize, begin, end int64, payload []byte) []byte {
	var out bytes.Buffer
	fmt.Fprintf(&out, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", partNum, totalParts, totalSize, name)
	fmt.Fprintf(&out, "=ypart begin=%d end=%d\r\n", begin, end)
	for _, b := range payload {
		e := byte((int(b) + 42) % 256)
		if e == 0x00 || e == '\r' || e == '\n' || e == '=' {
			out.WriteByte('=')
			out.WriteByte(byte((int(e) + 64) % 256))
		} else {
			out.WriteByte(e)
		}
	}
	fmt.Fprintf(&out, "\r\n=yend size=%d part=%d pcrc32=%08x\r\n", len(payload), partNum, crc32.ChecksumIEEE(payload))
	return out.Bytes()
}

type stubFetcher struct {
	bodies map[string][]byte
	statFn func(ctx context.Context, msgID string) (bool, error)
}

func (f *stubFetcher) FetchBody(_ context.Context, msgID string) ([]byte, error) {
	b, ok := f.bodies[msgID]
	if !ok {
		return nil, nntp.ErrArticleNotFound
	}
	return b, nil
}

func (f *stubFetcher) Stat(ctx context.Context, msgID string) (bool, error) {
	if f.statFn != nil {
		return f.statFn(ctx, msgID)
	}
	_, ok := f.bodies[msgID]
	if !ok {
		return false, nntp.ErrArticleNotFound
	}
	return true, nil
}

func TestChunkCachePutDoesNotSelfEvictWhenPinnedExceedsCap(t *testing.T) {
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: t.TempDir(), CapBytes: 16})
	if err != nil {
		t.Fatalf("NewChunkCache: %v", err)
	}
	defer cache.Close()

	// Pin two 12-byte chunks (24 bytes > 16-byte cap).
	cache.Pin(1)
	cache.Pin(2)
	if err := cache.Put(1, bytes.Repeat([]byte("a"), 12)); err != nil {
		t.Fatalf("Put 1: %v", err)
	}
	if err := cache.Put(2, bytes.Repeat([]byte("b"), 12)); err != nil {
		t.Fatalf("Put 2: %v", err)
	}
	// Inserting unpinned chunk 3 must NOT evict chunk 3 itself before the caller can ReadAt it.
	if err := cache.Put(3, []byte("hello")); err != nil {
		t.Fatalf("Put 3: %v", err)
	}
	got := make([]byte, 5)
	if n, err := cache.ReadAt(3, got, 0); err != nil || n != 5 || string(got) != "hello" {
		t.Fatalf("expected just-inserted chunk 3 to remain readable, got n=%d err=%v data=%q", n, err, string(got))
	}
}

func TestNZBVirtualFileRejectsMismatchedYEncArticle(t *testing.T) {
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: t.TempDir(), CapBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewChunkCache: %v", err)
	}
	defer cache.Close()

	seg1 := encodeTestYEnc("movie.mkv", 1, 2, 16, 1, 8, []byte("12345678"))
	// Provider returns a completely different article (wrong part & filename) for segment 2.
	wrongSeg2 := encodeTestYEnc("other.bin", 9, 20, 999999, 1, 8, []byte("WRONG!!!"))

	nf := nntp.NZBFile{
		Filename: "movie.mkv",
		Segments: []nntp.NZBSegment{
			{Number: 1, Bytes: int64(len(seg1)), MessageID: "m1@example"},
			{Number: 2, Bytes: int64(len(wrongSeg2)), MessageID: "m2@example"},
		},
	}
	fetcher := &stubFetcher{bodies: map[string][]byte{
		"m1@example": seg1,
		"m2@example": wrongSeg2,
	}}
	vf, err := newNZBVirtualFile(context.Background(), 0, nf, fetcher, cache)
	if err != nil {
		t.Fatalf("newNZBVirtualFile: %v", err)
	}
	// Fetching segment 1 succeeds; fetching mismatched segment 2 must fail validation without corrupting totalSize.
	if _, err := vf.fetchAndDecodeSegment(context.Background(), 0, false); err != nil {
		t.Fatalf("segment 0 should decode cleanly: %v", err)
	}
	if _, err := vf.fetchAndDecodeSegment(context.Background(), 1, false); err == nil {
		t.Fatalf("expected mismatched yEnc article for segment 1 to be rejected")
	}
	if got := vf.getTotalSize(); got > 1000 {
		t.Fatalf("mismatched article must not corrupt totalSize, got %d", got)
	}
}

func TestProbeUsenetHealthDistinguishesTransientErrorFromDead(t *testing.T) {
	nzb := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="a" date="1" subject="movie.mkv (1/1)">
    <segments>
      <segment bytes="100" number="1">seg1@example</segment>
    </segments>
  </file>
</nzb>`)

	transient := &stubFetcher{
		statFn: func(context.Context, string) (bool, error) {
			return false, errors.New("connection reset by peer")
		},
	}
	rep := ProbeNZBHealth(context.Background(), nzb, transient)
	if rep.Status != "degraded" || rep.MissingSegments != 0 {
		t.Fatalf("expected degraded (not dead) on transient Stat error, got %+v", rep)
	}

	missing := &stubFetcher{
		statFn: func(context.Context, string) (bool, error) {
			return false, nntp.ErrArticleNotFound
		},
	}
	repDead := ProbeNZBHealth(context.Background(), nzb, missing)
	if repDead.Status != "dead" || repDead.MissingSegments != 1 {
		t.Fatalf("expected dead on ErrArticleNotFound, got %+v", repDead)
	}
}

func TestNZBVirtualFileZeroFillDoesNotSpinOnTailRead(t *testing.T) {
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: t.TempDir(), CapBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewChunkCache: %v", err)
	}
	defer cache.Close()

	// Segment 0 is 8 bytes (sets vf.segSize = 8), segment 1 was previously larger (16 bytes: 8..24)
	// and is now missing (430), segment 2 is 8 bytes (24..32).
	seg1 := encodeTestYEnc("movie.mkv", 1, 3, 32, 1, 8, []byte("AAAAAAAA"))
	seg3 := encodeTestYEnc("movie.mkv", 3, 3, 32, 25, 32, []byte("CCCCCCCC"))
	nf := nntp.NZBFile{
		Filename: "movie.mkv",
		Segments: []nntp.NZBSegment{
			{Number: 1, Bytes: int64(len(seg1)), MessageID: "m1@example"},
			{Number: 2, Bytes: 32, MessageID: "m2@example"},
			{Number: 3, Bytes: int64(len(seg3)), MessageID: "m3@example"},
		},
	}
	fetcher := &stubFetcher{bodies: map[string][]byte{
		"m1@example": seg1,
		"m3@example": seg3,
	}}
	vf, err := newNZBVirtualFile(context.Background(), 0, nf, fetcher, cache)
	if err != nil {
		t.Fatalf("newNZBVirtualFile: %v", err)
	}
	// Simulate segment 1 having an oversized recorded span (8..24) before eviction + 430 refetch.
	vf.mu.Lock()
	vf.spans[1].begin = 8
	vf.spans[1].end = 24
	vf.spans[2].begin = 24
	vf.spans[2].end = 32
	vf.totalSize = 32
	vf.mu.Unlock()

	// Reading offset 20 (inside the uncovered tail of the zero-filled 8-byte segment 1) must
	// NEVER return (0, nil) which would spin http.ServeContent forever.
	buf := make([]byte, 4)
	n, rerr := vf.ReadAtContext(context.Background(), buf, 20)
	if n == 0 && rerr == nil {
		t.Fatalf("ReadAtContext returned (0, nil) mid-file, which causes an infinite ServeContent spin")
	}
	if n == 0 && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		t.Fatalf("expected io.ErrUnexpectedEOF on 0-byte mid-file read, got %v", rerr)
	}
}
