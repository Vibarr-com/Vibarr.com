package importer

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInspect7zSplitVolumeNotFalselyMarkedCorrupt(t *testing.T) {
	dir := t.TempDir()
	// Build a valid 7z StartHeader whose NextHeaderOffset (1 MiB) points into later volumes (.7z.002/.7z.003).
	hdr := make([]byte, 64)
	copy(hdr[0:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C})
	hdr[6] = 0x00
	hdr[7] = 0x04
	binary.LittleEndian.PutUint64(hdr[12:20], 1<<20) // NextHeaderOffset > 64 bytes
	binary.LittleEndian.PutUint64(hdr[20:28], 128)   // NextHeaderSize

	// 1. Multi-volume .7z.001 MUST NOT be marked corrupt!
	splitPath := filepath.Join(dir, "Movie.2024.7z.001")
	if err := os.WriteFile(splitPath, hdr, 0o644); err != nil {
		t.Fatal(err)
	}
	sf, err := os.Open(splitPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	if info := InspectArchiveFile(sf, int64(len(hdr))); info.Format != "7z" || info.Corrupt {
		t.Fatalf("valid split .7z.001 should not be flagged corrupt, got %+v", info)
	}

	// 2. Single truncated .7z with NextHeaderOffset past EOF MUST still be flagged corrupt!
	singlePath := filepath.Join(dir, "Movie.2024.7z")
	if err := os.WriteFile(singlePath, hdr, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(singlePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if info := InspectArchiveFile(f, int64(len(hdr))); !info.Corrupt {
		t.Fatalf("truncated single .7z should be flagged corrupt, got %+v", info)
	}
}

func TestDetectMissingArchiveVolumesGroupedByPrefixAndNumericSplit(t *testing.T) {
	// 1. Season pack with two .partNN.rar sets: S01E01 complete (01..03), S01E02 missing part02.rar.
	msg := detectMissingArchiveVolumes([]string{
		"pack/Show.S01E01.part01.rar",
		"pack/Show.S01E01.part02.rar",
		"pack/Show.S01E01.part03.rar",
		"pack/Show.S01E02.part01.rar",
		"pack/Show.S01E02.part03.rar",
	})
	if !strings.Contains(msg, "part02.rar") {
		t.Fatalf("expected S01E02 missing part02.rar to NOT be masked by S01E01, got %q", msg)
	}

	// 2. Generic split numeric set missing .002
	msg2 := detectMissingArchiveVolumes([]string{
		"rel/movie.mkv.001",
		"rel/movie.mkv.003",
	})
	if !strings.Contains(msg2, ".002") {
		t.Fatalf("expected missing .002 in split numeric set, got %q", msg2)
	}

	// 3. Raw .264/.265 streams must NOT be misclassified as archive files
	if isArchiveFilename("movie.264") || isArchiveFilename("movie.265") {
		t.Fatal(".264 and .265 must not be classified as split archive volumes")
	}
	if !isArchiveFilename("movie.mkv.001") || !isArchiveFilename("movie.mkv.002") {
		t.Fatal(".001 and .002 must be classified as split archive volumes")
	}
}

func TestSniffMKVAllowsVoidPaddingPast96BytesBeforeDocType(t *testing.T) {
	buf := make([]byte, 4096)
	copy(buf[0:4], []byte{0x1A, 0x45, 0xDF, 0xA3}) // EBML magic
	for i := 4; i < 160; i++ {
		buf[i] = 0xEC // EBML Void padding before DocType
	}
	copy(buf[160:], []byte("matroska"))
	buf[len(buf)-1] = 0x01 // non-zero tail

	dir := t.TempDir()
	p := filepath.Join(dir, "remux.mkv")
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if res := SniffVideoFile(f, ".mkv", int64(len(buf)), 1024); res.Status != VideoIntegrityOK {
		t.Fatalf("valid MKV with DocType at byte 160 should pass sniff, got %+v", res)
	}
}

func TestScanStagingHealthInspectsSecondPrimaryArchiveForEncryption(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "staging")
	pack := filepath.Join(stage, "SeasonPack")
	if err := os.MkdirAll(pack, 0o755); err != nil {
		t.Fatal(err)
	}
	// First primary archive: clean unencrypted RAR4 header
	cleanRAR4 := []byte{
		0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00, // RAR4 marker
		0x00, 0x00, 0x73, 0x00, 0x00, 0x0D, 0x00, // Main header, flags=0
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	}
	// Second primary archive: encrypted RAR5 (archive encryption header type 4)
	encRAR5 := []byte{
		0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00, // RAR5 marker
		0x00, 0x00, 0x00, 0x00, // CRC
		0x02,       // hdrSize = 2
		0x04, 0x00, // hdrType = 4 (Archive Encryption), flags = 0
		0x00, 0x00,
	}
	if err := os.WriteFile(filepath.Join(pack, "Show.S01E01.rar"), cleanRAR4, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pack, "Show.S01E02.rar"), encRAR5, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, fn := range []string{"Show.S01E01.rar", "Show.S01E02.rar"} {
		_ = os.Chtimes(filepath.Join(pack, fn), old, old)
	}

	imp := New(nil, nil, nil, Config{
		StagingDir: func(context.Context) string { return stage },
	}, Options{StableFor: 15 * time.Minute})
	rep, err := imp.ScanStagingHealth(context.Background(), "")
	if err != nil {
		t.Fatalf("ScanStagingHealth: %v", err)
	}
	foundEnc := false
	for _, f := range rep.Findings {
		if f.Kind == "encrypted_archive" {
			foundEnc = true
		}
	}
	if !foundEnc {
		t.Fatalf("expected encrypted_archive finding from second primary RAR in pack, got %+v", rep.Findings)
	}
}
