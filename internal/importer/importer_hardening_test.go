package importer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// craftedZIPReaderAt simulates a multi-hundred-MB crafted ZIP without allocating hundreds of MB in RAM.
type craftedZIPReaderAt struct {
	size   int64
	chunks map[int64][]byte
}

func (s *craftedZIPReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= s.size {
		return 0, io.EOF
	}
	n := len(p)
	if off+int64(n) > s.size {
		n = int(s.size - off)
	}
	for i := 0; i < n; i++ {
		p[i] = 0
	}
	for start, data := range s.chunks {
		end := start + int64(len(data))
		if end <= off || start >= off+int64(n) {
			continue
		}
		lo := off
		if start > lo {
			lo = start
		}
		hi := off + int64(n)
		if end < hi {
			hi = end
		}
		copy(p[lo-off:hi-off], data[lo-start:hi-start])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func buildCraftedOversizedZIP(encrypted bool) (*craftedZIPReaderAt, int64) {
	const (
		cdOffset = int64(64)
		cdSize   = int64(256 << 20) // 256 MiB central directory would OOM zip.NewReader
		eocdOff  = cdOffset + cdSize
		totalSz  = eocdOff + 22
	)
	// Local file header (unencrypted so we verify the central-directory walk).
	lfh := make([]byte, 30)
	binary.LittleEndian.PutUint32(lfh[0:4], 0x04034b50)

	// One central-directory file header at cdOffset.
	cdh := make([]byte, 46+5)
	binary.LittleEndian.PutUint32(cdh[0:4], 0x02014b50)
	if encrypted {
		binary.LittleEndian.PutUint16(cdh[8:10], 0x0001)
	}
	binary.LittleEndian.PutUint16(cdh[28:30], 5)
	copy(cdh[46:], "a.mkv")

	// EOCD pointing to the 256 MiB central directory with 60,000 entries.
	eocd := make([]byte, 22)
	binary.LittleEndian.PutUint32(eocd[0:4], 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[8:10], 60000)
	binary.LittleEndian.PutUint16(eocd[10:12], 60000)
	binary.LittleEndian.PutUint32(eocd[12:16], uint32(cdSize))
	binary.LittleEndian.PutUint32(eocd[16:20], uint32(cdOffset))

	return &craftedZIPReaderAt{
		size: totalSz,
		chunks: map[int64][]byte{
			0:        lfh,
			cdOffset: cdh,
			eocdOff:  eocd,
		},
	}, totalSz
}

func TestInspectZIPBoundsOversizedCentralDirectory(t *testing.T) {
	raEnc, szEnc := buildCraftedOversizedZIP(true)
	resEnc := inspectZIP(raEnc, szEnc, false)
	if !resEnc.Encrypted || resEnc.Corrupt {
		t.Fatalf("expected oversized ZIP with encrypted CD header to be detected safely: %+v", resEnc)
	}

	raPlain, szPlain := buildCraftedOversizedZIP(false)
	resPlain := inspectZIP(raPlain, szPlain, false)
	if resPlain.Encrypted || resPlain.Corrupt {
		t.Fatalf("expected oversized unencrypted ZIP to skip zip.NewReader without corrupt flag: %+v", resPlain)
	}
}

func TestStagingHealthMatchesUnpackPrefixAndMarksTruncatedUncleanable(t *testing.T) {
	tokens := map[string]bool{
		"movie.2026.2160p": true,
	}
	if !matchesActiveTokens("_UNPACK_Movie.2026.2160p", tokens) {
		t.Fatal("expected _UNPACK_ prefix to match active job token")
	}
	if !matchesActiveTokens("_FAILED_Movie.2026.2160p", tokens) {
		t.Fatal("expected _FAILED_ prefix to match active job token")
	}

	dir := t.TempDir()
	unpackDir := filepath.Join(dir, "_UNPACK_BigJob")
	if err := os.MkdirAll(unpackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if err := os.WriteFile(filepath.Join(unpackDir, fmt.Sprintf("f%d.bin", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_, _, _, truncated := inspectDirTree(root, "_UNPACK_BigJob", time.Now(), 3)
	if !truncated {
		t.Fatal("expected inspectDirTree to report truncated=true when entry count exceeds maxItems")
	}
}

func TestReplaceFileDetailedReturnsErrBusyOnConcurrentUpgrade(t *testing.T) {
	media := t.TempDir()
	src := filepath.Join(t.TempDir(), "new.mkv")
	dst := filepath.Join(media, "movie.mkv")
	tmpDst := dst + upgradeTmpSuffix

	if err := os.WriteFile(src, []byte("new-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpDst, []byte("in-flight-upgrade"), 0o644); err != nil {
		t.Fatal(err)
	}

	activeImportTemps.Store(tmpDst, struct{}{})
	defer activeImportTemps.Delete(tmpDst)

	_, _, err := replaceFileDetailed(context.Background(), media, src, dst, false)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("replaceFileDetailed during active upgrade = %v, want ErrBusy", err)
	}
	got, rerr := os.ReadFile(tmpDst)
	if rerr != nil || string(got) != "in-flight-upgrade" {
		t.Fatalf("concurrent upgrade must not delete or alter active temp file: err=%v got=%q", rerr, string(got))
	}
}
