package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeValidMKV(size int) []byte {
	b := make([]byte, size)
	// EBML header magic + minimal DocType "matroska" + unknown-size Segment (18 53 80 67 FF)
	copy(b[0:], []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88})
	copy(b[8:], []byte("matroska"))
	copy(b[24:], []byte{0x18, 0x53, 0x80, 0x67, 0xFF})
	// Non-zero tail so pre-allocation detector sees populated data
	b[size-1] = 0x42
	return b
}

func makeValidMP4(includeMoov bool, bodySize int) []byte {
	var buf bytes.Buffer
	// ftyp box (16 bytes)
	var ftyp [16]byte
	binary.BigEndian.PutUint32(ftyp[0:4], 16)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf.Write(ftyp[:])

	// mdat box
	mdatSize := uint32(8 + bodySize)
	var mdatHdr [8]byte
	binary.BigEndian.PutUint32(mdatHdr[0:4], mdatSize)
	copy(mdatHdr[4:8], "mdat")
	buf.Write(mdatHdr[:])
	payload := bytes.Repeat([]byte{0x7A}, bodySize)
	buf.Write(payload)

	if includeMoov {
		var moov [16]byte
		binary.BigEndian.PutUint32(moov[0:4], 16)
		copy(moov[4:8], "moov")
		copy(moov[8:16], "mvhd0001")
		buf.Write(moov[:])
	}
	return buf.Bytes()
}

func TestSniffVideoIntegrityCases(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()

	// 1. Valid MKV (>= 1 MiB)
	goodMKV := filepath.Join(dir, "good.mkv")
	if err := os.WriteFile(goodMKV, makeValidMKV(int(MinPlayableVideoBytes)+4096), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(goodMKV)
	st, _ := f.Stat()
	res := SniffVideoFile(f, ".mkv", st.Size(), MinPlayableVideoBytes)
	_ = f.Close()
	if res.Status != VideoIntegrityOK {
		t.Fatalf("expected good MKV ok, got %+v", res)
	}

	// 2. Valid MP4 with moov
	goodMP4 := filepath.Join(dir, "good.mp4")
	if err := os.WriteFile(goodMP4, makeValidMP4(true, int(MinPlayableVideoBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ = os.Open(goodMP4)
	st, _ = f.Stat()
	res = SniffVideoFile(f, ".mp4", st.Size(), MinPlayableVideoBytes)
	_ = f.Close()
	if res.Status != VideoIntegrityOK {
		t.Fatalf("expected good MP4 ok, got %+v", res)
	}

	// 3. Truncated MP4 missing moov atom
	badMP4 := filepath.Join(dir, "nomoov.mp4")
	if err := os.WriteFile(badMP4, makeValidMP4(false, int(MinPlayableVideoBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ = os.Open(badMP4)
	st, _ = f.Stat()
	res = SniffVideoFile(f, ".mp4", st.Size(), MinPlayableVideoBytes)
	_ = f.Close()
	if res.Status != VideoIntegrityCorrupt {
		t.Fatalf("expected missing-moov MP4 corrupt, got %+v", res)
	}

	// 4. HTML page masquerading as .mkv
	htmlMKV := filepath.Join(dir, "fake.mkv")
	htmlData := append([]byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>"), bytes.Repeat([]byte(" "), int(MinPlayableVideoBytes))...)
	_ = os.WriteFile(htmlMKV, htmlData, 0o644)
	f, _ = os.Open(htmlMKV)
	st, _ = f.Stat()
	res = SniffVideoFile(f, ".mkv", st.Size(), MinPlayableVideoBytes)
	_ = f.Close()
	if res.Status != VideoIntegrityCorrupt {
		t.Fatalf("expected HTML-as-MKV corrupt, got %+v", res)
	}

	// 5. 0-byte .mkv
	zeroByte := filepath.Join(dir, "empty.mkv")
	_ = os.WriteFile(zeroByte, nil, 0o644)
	f, _ = os.Open(zeroByte)
	st, _ = f.Stat()
	res = SniffVideoFile(f, ".mkv", st.Size(), MinPlayableVideoBytes)
	_ = f.Close()
	if res.Status != VideoIntegrityCorrupt {
		t.Fatalf("expected 0-byte MKV corrupt, got %+v", res)
	}

	// 6. All-zero pre-allocated .mkv -> VideoIntegrityIncomplete -> PickVideos returns StillSettlingError
	preallocDir := filepath.Join(dir, "prealloc")
	_ = os.MkdirAll(preallocDir, 0o755)
	prealloc := filepath.Join(preallocDir, "Movie.2026.2160p.mkv")
	_ = os.WriteFile(prealloc, make([]byte, MinPlayableVideoBytes+4096), 0o644)
	_, err := PickVideos(preallocDir, Options{
		StableFor:          0,
		Now:                func() time.Time { return now },
		VerifyMediaHeaders: true,
	})
	var settling *StillSettlingError
	if !errors.As(err, &settling) {
		t.Fatalf("expected StillSettlingError for pre-allocated all-zero MKV, got %v", err)
	}
}

func TestPickVideosUnpackFailedAndPackedRelease(t *testing.T) {
	base := t.TempDir()
	now := time.Now().UTC()

	// 1. Fresh _UNPACK_ (< 6h) -> StillSettlingError
	freshUnpack := filepath.Join(base, "_UNPACK_Movie.2026")
	_ = os.MkdirAll(freshUnpack, 0o755)
	_ = os.WriteFile(filepath.Join(freshUnpack, "Movie.2026.mkv"), makeValidMKV(4096), 0o644)
	_, err := PickVideos(freshUnpack, Options{StableFor: 0, Now: func() time.Time { return now }})
	var settling *StillSettlingError
	if !errors.As(err, &settling) {
		t.Fatalf("expected StillSettlingError for fresh _UNPACK_, got %v", err)
	}

	// 2. Stale _UNPACK_ (>= 6h) -> ErrStuckUnpack (NEVER fall through and import!)
	oldTime := now.Add(-8 * time.Hour)
	_ = os.Chtimes(freshUnpack, oldTime, oldTime)
	_, err = PickVideos(freshUnpack, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrStuckUnpack) {
		t.Fatalf("expected ErrStuckUnpack for 8h-old _UNPACK_, got %v", err)
	}

	// 3. _FAILED_ folder -> ErrFailedUnpack
	failedDir := filepath.Join(base, "_FAILED_Show.S01E01")
	_ = os.MkdirAll(failedDir, 0o755)
	_ = os.WriteFile(filepath.Join(failedDir, "Show.S01E01.mkv"), makeValidMKV(4096), 0o644)
	_, err = PickVideos(failedDir, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrFailedUnpack) {
		t.Fatalf("expected ErrFailedUnpack for _FAILED_ folder, got %v", err)
	}

	// 4. Packed RAR-only folder -> ErrNeedsExtraction
	rarDir := filepath.Join(base, "Scene.Release.1080p")
	_ = os.MkdirAll(rarDir, 0o755)
	_ = os.WriteFile(filepath.Join(rarDir, "scene.rar"), []byte("Rar!\x1a\x07\x01\x00dummy"), 0o644)
	_, err = PickVideos(rarDir, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrNeedsExtraction) {
		t.Fatalf("expected ErrNeedsExtraction for RAR-only folder, got %v", err)
	}
}

func TestInspectArchivesEncryptionAndMissingVolumes(t *testing.T) {
	dir := t.TempDir()

	// 1. RAR5 encrypted archive (header type 4)
	rar5Path := filepath.Join(dir, "enc5.rar")
	rar5 := []byte{
		0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00, // RAR5 signature
		0x00, 0x00, 0x00, 0x00, // CRC32
		0x04, // header size = 4
		0x04, // header type = 4 (Archive Encryption)
		0x00, 0x00, 0x00,
	}
	_ = os.WriteFile(rar5Path, rar5, 0o644)
	f, _ := os.Open(rar5Path)
	info := InspectArchiveFile(f, int64(len(rar5)))
	_ = f.Close()
	if !info.Encrypted || info.Format != "rar5" {
		t.Fatalf("expected encrypted rar5, got %+v", info)
	}

	// 2. RAR4 encrypted archive (0x73 main header with flag 0x0080)
	rar4Path := filepath.Join(dir, "enc4.rar")
	rar4 := []byte{
		0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00, // RAR4 marker
		0x00, 0x00, // CRC
		0x73,       // MAIN_HEAD
		0x80, 0x00, // flag 0x0080 (MHD_PASSWORD)
		0x0D, 0x00, // size = 13
		0, 0, 0, 0, 0, 0,
	}
	_ = os.WriteFile(rar4Path, rar4, 0o644)
	f, _ = os.Open(rar4Path)
	info = InspectArchiveFile(f, int64(len(rar4)))
	_ = f.Close()
	if !info.Encrypted || info.Format != "rar4" {
		t.Fatalf("expected encrypted rar4, got %+v", info)
	}

	// 3. ZIP with encrypted general-purpose flag bit 0
	zipPath := filepath.Join(dir, "enc.zip")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	fh := &zip.FileHeader{Name: "secret.mkv", Method: zip.Store, Flags: 0x01}
	w, err := zw.CreateRaw(fh)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("ciphertext"))
	_ = zw.Close()
	_ = os.WriteFile(zipPath, zbuf.Bytes(), 0o644)
	f, _ = os.Open(zipPath)
	info = InspectArchiveFile(f, int64(zbuf.Len()))
	_ = f.Close()
	if !info.Encrypted || info.Format != "zip" {
		t.Fatalf("expected encrypted zip, got %+v", info)
	}

	// 4. 7z with AES coder ID (06 F1 07 01) in NextHeader
	szPath := filepath.Join(dir, "enc.7z")
	var sz [48]byte
	copy(sz[0:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C})
	binary.LittleEndian.PutUint64(sz[12:20], 0)  // NextHeaderOffset = 0 (starts right at byte 32)
	binary.LittleEndian.PutUint64(sz[20:28], 16) // NextHeaderSize = 16
	copy(sz[36:40], []byte{0x06, 0xF1, 0x07, 0x01})
	_ = os.WriteFile(szPath, sz[:], 0o644)
	f, _ = os.Open(szPath)
	info = InspectArchiveFile(f, int64(len(sz)))
	_ = f.Close()
	if !info.Encrypted || info.Format != "7z" {
		t.Fatalf("expected encrypted 7z, got %+v", info)
	}

	// 5. Missing RAR part detection
	msg := detectMissingArchiveVolumes([]string{"rel/movie.part01.rar", "rel/movie.part03.rar"})
	if msg == "" {
		t.Fatal("expected missing part02.rar warning")
	}
}

func TestStagingHealthAndSafeCleanupGuards(t *testing.T) {
	base := t.TempDir()
	staging := filepath.Join(base, "staging")
	media := filepath.Join(base, "media")
	outside := filepath.Join(base, "outside")
	_ = os.MkdirAll(staging, 0o755)
	_ = os.MkdirAll(media, 0o755)
	_ = os.MkdirAll(outside, 0o755)

	now := time.Now().UTC()
	old := now.Add(-10 * time.Hour)

	// 1. Stuck _UNPACK_ dir (10h old -> cleanable)
	stuck := filepath.Join(staging, "_UNPACK_Broken.Movie.2026")
	_ = os.MkdirAll(stuck, 0o755)
	stuckFile := filepath.Join(stuck, "partial.mkv")
	_ = os.WriteFile(stuckFile, []byte("junk"), 0o644)
	_ = os.Chtimes(stuckFile, old, old)
	_ = os.Chtimes(stuck, old, old)

	// 2. Recently modified corrupt file (2m old -> flagged but NOT cleanable yet)
	recentCorrupt := filepath.Join(staging, "recent_bad.mkv")
	_ = os.WriteFile(recentCorrupt, []byte("<html>404</html>"), 0o644)
	recentTime := now.Add(-2 * time.Minute)
	_ = os.Chtimes(recentCorrupt, recentTime, recentTime)

	// 3. Symlink pointing outside staging (must NEVER be touched or exposed as cleanable)
	secret := filepath.Join(outside, "keep_me.txt")
	_ = os.WriteFile(secret, []byte("do not delete"), 0o644)
	_ = os.Symlink(outside, filepath.Join(staging, "_FAILED_symlink_escape"))

	svc := New(nil, nil, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return media },
	}, Options{
		StableFor: 60 * time.Second,
		Now:       func() time.Time { return now },
	})

	rep, err := svc.ScanStagingHealth(context.Background(), "")
	if err != nil {
		t.Fatalf("ScanStagingHealth error: %v", err)
	}
	if !rep.Configured || rep.CleanupBlocked {
		t.Fatalf("unexpected report status: %+v", rep)
	}

	var stuckID, recentID string
	for _, f := range rep.Findings {
		if f.RelPath == "_FAILED_symlink_escape" {
			t.Fatal("symlink escape should never appear as a finding")
		}
		if f.Kind == "stuck_unpack" {
			stuckID = f.ID
			if !f.Cleanable {
				t.Fatalf("expected 10h stuck_unpack to be cleanable: %+v", f)
			}
		}
		if f.RelPath == "recent_bad.mkv" {
			recentID = f.ID
			if f.Cleanable {
				t.Fatalf("expected 2m-old corrupt file NOT to be cleanable: %+v", f)
			}
		}
	}
	if stuckID == "" || recentID == "" {
		t.Fatalf("missing expected findings: %+v", rep.Findings)
	}

	// 4. Dry-run + tampered ID containing ".." + non-cleanable recent ID
	dryTrue := true
	dryRes, err := svc.StagingCleanup(context.Background(), "", StagingCleanupInput{
		IDs:    []string{stuckID, recentID, "../outside/keep_me.txt"},
		DryRun: &dryTrue,
		Mode:   "trash",
	})
	if err != nil {
		t.Fatalf("dry-run cleanup failed: %v", err)
	}
	if dryRes.ActedCount != 1 || dryRes.Skipped != 2 {
		t.Fatalf("expected 1 acted + 2 skipped in dry-run, got %+v", dryRes)
	}
	if _, err := os.Stat(stuck); err != nil {
		t.Fatal("dry-run should not have moved stuck dir")
	}

	// 5. Real trash move -> moved to .vibarr-trash, outside secret untouched
	dryFalse := false
	trashRes, err := svc.StagingCleanup(context.Background(), "", StagingCleanupInput{
		IDs:    []string{stuckID},
		DryRun: &dryFalse,
		Mode:   "trash",
	})
	if err != nil {
		t.Fatalf("real trash cleanup failed: %v", err)
	}
	if trashRes.ActedCount != 1 || trashRes.Results[0].Status != "trashed" {
		t.Fatalf("expected trashed result, got %+v", trashRes)
	}
	if _, err := os.Stat(stuck); !os.IsNotExist(err) {
		t.Fatal("expected stuck dir to be moved out of staging root")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("outside secret file must remain untouched")
	}

	// 6. Overlapping staging == media dir must refuse cleanup
	overlapSvc := New(nil, nil, nil, Config{
		StagingDir: func(context.Context) string { return media },
		MediaDir:   func(context.Context) string { return media },
	}, Options{Now: func() time.Time { return now }})
	if _, err := overlapSvc.StagingCleanup(context.Background(), "", StagingCleanupInput{
		IDs:    []string{"abc"},
		DryRun: &dryTrue,
		Mode:   "trash",
	}); !errors.Is(err, ErrOverlapConfig) {
		t.Fatalf("expected ErrOverlapConfig when staging == media, got %v", err)
	}
}
