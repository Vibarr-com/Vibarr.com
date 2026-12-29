package ondemand

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
)

type mockNNTPFetcher struct {
	articles map[string][]byte
}

func (m *mockNNTPFetcher) Stat(_ context.Context, messageID string) (bool, error) {
	if _, ok := m.articles[messageID]; ok {
		return true, nil
	}
	return false, nntp.ErrArticleNotFound
}

func (m *mockNNTPFetcher) FetchBody(_ context.Context, messageID string) ([]byte, error) {
	b, ok := m.articles[messageID]
	if !ok {
		return nil, nntp.ErrArticleNotFound
	}
	return b, nil
}

func encodeYEncPart(name string, totalSize int64, partNum, totalParts int, begin1, end1 int64, data []byte) []byte {
	var out bytes.Buffer
	fmt.Fprintf(&out, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", partNum, totalParts, totalSize, name)
	fmt.Fprintf(&out, "=ypart begin=%d end=%d\r\n", begin1, end1)
	col := 0
	for _, b := range data {
		enc := byte((int(b) + 42) & 0xff)
		switch enc {
		case 0x00, 0x0a, 0x0d, '=':
			out.WriteByte('=')
			out.WriteByte(byte((int(enc) + 64) & 0xff))
			col += 2
		default:
			out.WriteByte(enc)
			col++
		}
		if col >= 128 {
			out.WriteString("\r\n")
			col = 0
		}
	}
	if col > 0 {
		out.WriteString("\r\n")
	}
	fmt.Fprintf(&out, "=yend size=%d part=%d pcrc32=%08x\r\n", len(data), partNum, crc32.ChecksumIEEE(data))
	return out.Bytes()
}

func buildRAR4Volume(entryName string, payload []byte, unpackedTotal int64, method byte, splitBefore, splitAfter bool) []byte {
	var out bytes.Buffer
	// RAR4 signature
	out.Write([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00})
	// Main archive header (0x73), 13 bytes
	mainHdr := make([]byte, 13)
	mainHdr[2] = 0x73
	binary.LittleEndian.PutUint16(mainHdr[3:5], 0x0001) // multi-volume
	binary.LittleEndian.PutUint16(mainHdr[5:7], 13)
	out.Write(mainHdr)

	// File header (0x74)
	nameBytes := []byte(entryName)
	hsize := 32 + len(nameBytes)
	fh := make([]byte, hsize)
	fh[2] = 0x74
	var flags uint16
	if splitBefore {
		flags |= 0x0001
	}
	if splitAfter {
		flags |= 0x0002
	}
	binary.LittleEndian.PutUint16(fh[3:5], flags)
	binary.LittleEndian.PutUint16(fh[5:7], uint16(hsize))
	binary.LittleEndian.PutUint32(fh[7:11], uint32(len(payload)))
	binary.LittleEndian.PutUint32(fh[11:15], uint32(unpackedTotal))
	fh[25] = method // 0x30 = Store (-m0), 0x33 = Normal compression
	binary.LittleEndian.PutUint16(fh[26:28], uint16(len(nameBytes)))
	copy(fh[32:], nameBytes)
	out.Write(fh)
	out.Write(payload)
	return out.Bytes()
}

func buildTestNZB(files []struct {
	name string
	data []byte
}, segSize int, articles map[string][]byte) []byte {
	var xml bytes.Buffer
	xml.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb>`)
	for fi, f := range files {
		fmt.Fprintf(&xml, `<file subject="%s"><groups><group>alt.binaries.test</group></groups><segments>`, f.name)
		totalParts := (len(f.data) + segSize - 1) / segSize
		for pi := 0; pi < totalParts; pi++ {
			lo := pi * segSize
			hi := min(lo+segSize, len(f.data))
			mid := fmt.Sprintf("f%d-p%d@test.local", fi, pi+1)
			yenc := encodeYEncPart(f.name, int64(len(f.data)), pi+1, totalParts, int64(lo+1), int64(hi), f.data[lo:hi])
			articles[mid] = yenc
			// Intentionally list yEnc-encoded byte length in XML (larger than decoded!) to prove =ypart prevents drift.
			fmt.Fprintf(&xml, `<segment bytes="%d" number="%d">%s</segment>`, len(yenc), pi+1, mid)
		}
		xml.WriteString(`</segments></file>`)
	}
	xml.WriteString(`</nzb>`)
	return xml.Bytes()
}

func TestUsenetMultiVolumeStoreRAR4StreamAndHealthRadar(t *testing.T) {
	// Synthetic MKV video (starts with Matroska EBML header) split across 2 Store-mode RAR4 volumes.
	video := make([]byte, 128<<10)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	for i := 4; i < len(video); i++ {
		video[i] = byte((i*31 + 7) & 0xff)
	}
	vol1 := buildRAR4Volume("Big.Buck.Bunny.mkv", video[:70000], int64(len(video)), 0x30, false, true)
	vol2 := buildRAR4Volume("Big.Buck.Bunny.mkv", video[70000:], int64(len(video)), 0x30, true, false)

	articles := map[string][]byte{}
	// Obfuscated Usenet filenames to prove magic-byte sniffing works even when subjects are random!
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{
		{name: "9a8b7c.part01.rar", data: vol1},
		{name: "9a8b7c.part02.rar", data: vol2},
	}, 16<<10, articles)

	fetcher := &mockNNTPFetcher{articles: articles}
	ctx := context.Background()

	// 1. Pre-Play Health Radar must confirm healthy Store-mode RAR4.
	rep := ProbeNZBHealth(ctx, nzbXML, fetcher)
	if !rep.Streamable || rep.Status != "healthy" || rep.Container != "rar4-store" {
		t.Fatalf("expected healthy rar4-store HealthReport, got %+v", rep)
	}

	// 2. Open UsenetSession and verify byte-exact streaming + cross-volume seek!
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: filepath.Join(t.TempDir(), "u1")})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := OpenUsenetSession(ctx, nzbXML, fetcher, cache)
	if err != nil {
		t.Fatalf("OpenUsenetSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if !sess.IsRAR() || sess.FileName() != "Big.Buck.Bunny.mkv" || sess.FileSize() != int64(len(video)) {
		t.Fatalf("unexpected UsenetSession metadata: isRAR=%v name=%q size=%d", sess.IsRAR(), sess.FileName(), sess.FileSize())
	}

	r, err := sess.OpenReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Seek right across the volume 1 -> volume 2 boundary (69500..70500).
	if _, err := r.Seek(69500, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	cross := make([]byte, 1000)
	if _, err := io.ReadFull(r, cross); err != nil {
		t.Fatalf("cross-volume read failed: %v", err)
	}
	if !bytes.Equal(cross, video[69500:70500]) {
		t.Fatal("cross-volume RAR4 data mismatch (offset drift detected!)")
	}

	// Seek backward to 0 and read entire video stream.
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(all, video) {
		t.Fatalf("full Usenet RAR4 stream mismatch (got %d bytes, want %d)", len(all), len(video))
	}

	// 3. Dead-tail 430 injection: delete last segment of vol2 -> Health Radar must flag dead immediately!
	delete(articles, "f1-p4@test.local")
	deadRep := ProbeNZBHealth(ctx, nzbXML, fetcher)
	if deadRep.Streamable || deadRep.Status != "dead" || deadRep.MissingSegments == 0 {
		t.Fatalf("expected dead-tail HealthReport, got %+v", deadRep)
	}
}

func TestHealthRadarRejectsCompressedRAR(t *testing.T) {
	vol := buildRAR4Volume("Compressed.Movie.mkv", bytes.Repeat([]byte{0x42}, 32<<10), 64<<10, 0x33, false, false)
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "movie.rar", data: vol}}, 16<<10, articles)

	rep := ProbeNZBHealth(context.Background(), nzbXML, &mockNNTPFetcher{articles: articles})
	if rep.Streamable || rep.Status != "unstreamable" || rep.Container != "rar-compressed" {
		t.Fatalf("expected unstreamable rar-compressed HealthReport, got %+v", rep)
	}
}

type closableMockFetcher struct {
	*mockNNTPFetcher
	closed bool
}

func (c *closableMockFetcher) Close() error {
	c.closed = true
	return nil
}

func TestUsenetSessionClosesFetcherAndSurvivesSingleMissingMidArticle(t *testing.T) {
	video := make([]byte, 80<<10)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) // EBML MKV header
	for i := 4; i < len(video); i++ {
		video[i] = byte((i*17 + 5) & 0xff)
	}
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "episode.mkv", data: video}}, 16<<10, articles)

	// Remove one middle article (segment 2 of 5); head (0) and tail (4) stay intact.
	delete(articles, "f0-p2@test.local")

	fetcher := &closableMockFetcher{mockNNTPFetcher: &mockNNTPFetcher{articles: articles}}
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: filepath.Join(t.TempDir(), "u-mid")})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := OpenUsenetSession(context.Background(), nzbXML, fetcher, cache)
	if err != nil {
		t.Fatalf("OpenUsenetSession failed: %v", err)
	}
	r, err := sess.OpenReader(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("expected mid-file missing article to zero-fill instead of failing read: %v", err)
	}
	if len(got) != len(video) {
		t.Fatalf("length mismatch got=%d want=%d", len(got), len(video))
	}
	// Head and tail bytes must remain exact.
	if !bytes.Equal(got[:16<<10], video[:16<<10]) || !bytes.Equal(got[len(video)-16<<10:], video[len(video)-16<<10:]) {
		t.Fatal("head or tail bytes corrupted around missing mid-file segment")
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !fetcher.closed {
		t.Fatal("expected UsenetSession.Close() to close underlying fetcher/pools")
	}
}
