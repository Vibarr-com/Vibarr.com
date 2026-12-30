package unpack

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestPar2RejectsOversizedSliceSizeAndSizeOverflow(t *testing.T) {
	// 1. Huge slice size (> par2MaxSliceSize) must be marked unusable rather than hanging verify.
	var id1 par2ID
	id1[0] = 1
	hugeSlice := &par2Set{
		sliceSize: 1 << 60,
		order:     []par2ID{id1},
		files: map[par2ID]*par2File{
			id1: {id: id1, size: 1024, name: "clip.mkv", described: true},
		},
	}
	if hugeSlice.usable() {
		t.Fatalf("expected par2 set with sliceSize=2^60 to be unusable")
	}

	// 2. MaxInt64 file size must never overflow slices() negative and cancel another huge file count.
	var id2 par2ID
	id2[0] = 2
	fMax := &par2File{id: id1, size: math.MaxInt64, name: "a.mkv", described: true}
	if got := fMax.slices(4); got <= 0 || got <= par2MaxSlices {
		t.Fatalf("expected capped positive slice count above par2MaxSlices, got %d", got)
	}
	overflowSet := &par2Set{
		sliceSize: 4,
		order:     []par2ID{id1, id2},
		files: map[par2ID]*par2File{
			id1: fMax,
			id2: {id: id2, size: 1 << 40, name: "b.mkv", described: true},
		},
	}
	if overflowSet.usable() {
		t.Fatalf("expected par2 set with overflowing file sizes to be unusable")
	}
}

func TestZipRejectsNegativeOverflowUncompressedSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bomb.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("video.mkv")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write([]byte("hello")); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	defer zr.Close()
	zr.File[0].UncompressedSize64 = uint64(math.MaxInt64) + 16
	src := &zipSource{name: "bomb.zip", zr: &zr.Reader, file: zr}
	_, err = src.next()
	if !IsKind(err, KindTooLarge) {
		t.Fatalf("expected KindTooLarge for >MaxInt64 uncompressed size, got %v", err)
	}
}

func TestExternalPlanBlocksTrailingDotExecutable(t *testing.T) {
	stage := t.TempDir()
	// Create a staged file whose raw name has a trailing dot ("evil.exe."), which safeRelPath cleans to "evil.exe".
	if err := os.WriteFile(filepath.Join(stage, "evil.exe."), []byte("MZ"), 0o600); err != nil {
		t.Fatalf("write staged file: %v", err)
	}
	a := &archive{name: "release.rar"}
	_, _, err := a.planStaged(Options{}, stage, 10<<20)
	if !IsKind(err, KindFake) {
		t.Fatalf("expected KindFake for trailing-dot executable, got %v", err)
	}
}

func TestPar2SliceSizePacketBounds(t *testing.T) {
	dir := t.TempDir()
	var setID, fileID par2ID
	copy(setID[:], "overflow-set-id")
	fileID[0] = 1
	main := binary.LittleEndian.AppendUint64(nil, uint64(1<<50))
	main = binary.LittleEndian.AppendUint32(main, 1)
	main = append(main, fileID[:]...)
	desc := make([]byte, 56)
	copy(desc[:16], fileID[:])
	binary.LittleEndian.PutUint64(desc[48:56], 100)
	desc = append(desc, []byte("test.bin")...)
	raw := append(par2Packet(setID, par2TypeMain, main), par2Packet(setID, par2TypeFileDesc, desc)...)
	if err := os.WriteFile(filepath.Join(dir, "bad.par2"), raw, 0o600); err != nil {
		t.Fatalf("write bad.par2: %v", err)
	}
	usable, unreadable, _, err := loadPar2Sets(context.Background(), dir)
	if err != nil {
		t.Fatalf("loadPar2Sets: %v", err)
	}
	if len(usable) != 0 || len(unreadable) != 1 {
		t.Fatalf("expected 0 usable and 1 unreadable set, got usable=%d unreadable=%d", len(usable), len(unreadable))
	}
}
