package unpack

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeDirectoryOnlyZip writes a ZIP that is nothing but file table records.
// Its closing record declares declaredSize bytes of table, whatever the truth is.
func writeDirectoryOnlyZip(t *testing.T, records int, declaredSize uint32) string {
	t.Helper()
	const name, comment = "a.mkv", 65000
	rec := make([]byte, 46+len(name)+comment)
	copy(rec, "PK\x01\x02")
	binary.LittleEndian.PutUint16(rec[28:], uint16(len(name)))
	binary.LittleEndian.PutUint16(rec[32:], comment)
	copy(rec[46:], name)

	var buf bytes.Buffer
	for i := 0; i < records; i++ {
		buf.Write(rec)
	}
	end := make([]byte, 22)
	copy(end, "PK\x05\x06")
	binary.LittleEndian.PutUint16(end[8:], uint16(records))
	binary.LittleEndian.PutUint16(end[10:], uint16(records))
	binary.LittleEndian.PutUint32(end[12:], declaredSize)
	buf.Write(end)

	p := filepath.Join(t.TempDir(), "table.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestZipWithHugeFileTableIsRefusedAtOpen(t *testing.T) {
	const records = 600
	full := uint32(records * (46 + 5 + 65000))
	for name, declared := range map[string]uint32{"true size": full, "understated size": 46} {
		t.Run(name, func(t *testing.T) {
			a, err := locateZip(writeDirectoryOnlyZip(t, records, declared))
			if err != nil {
				t.Fatal(err)
			}
			src, err := a.open("")
			if err == nil {
				src.Close()
				t.Fatal("a ZIP with a 37 MiB file table was loaded into memory")
			}
			if KindOf(err) != KindTooLarge {
				t.Fatalf("got %v, want a too-large error", err)
			}
		})
	}
}

func TestZipFileTableLimitDoesNotCountFileData(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "movie.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "movie.mkv", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	const chunks = 40
	for i := 0; i < chunks; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := Extract(context.Background(), p, Options{Dest: filepath.Join(dir, "out")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Bytes != chunks<<20 {
		t.Fatalf("unpacked %d bytes, want %d", res.Bytes, chunks<<20)
	}
}

func TestZipWithFalseEntryCountDoesNotReserveMemory(t *testing.T) {
	const size, declared = 3 << 30, 50_000_000
	p := filepath.Join(t.TempDir(), "count.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tail := make([]byte, 56+20+22)
	end64, loc, end := tail[:56], tail[56:76], tail[76:]
	copy(end64, "PK\x06\x06")
	binary.LittleEndian.PutUint64(end64[4:], 44)
	binary.LittleEndian.PutUint64(end64[24:], declared)
	binary.LittleEndian.PutUint64(end64[32:], declared)
	copy(loc, "PK\x06\x07")
	binary.LittleEndian.PutUint64(loc[8:], uint64(size-len(tail)))
	binary.LittleEndian.PutUint32(loc[16:], 1)
	copy(end, "PK\x05\x06")
	binary.LittleEndian.PutUint16(end[8:], 0xffff)
	binary.LittleEndian.PutUint16(end[10:], 0xffff)
	// The rest of the file is a hole, so it takes no disk space.
	if _, err := f.WriteAt(tail, int64(size-len(tail))); err != nil {
		t.Fatal(err)
	}
	a, err := locateZip(p)
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	src, err := a.open("")
	runtime.ReadMemStats(&after)
	if err == nil {
		src.Close()
		t.Fatal("a ZIP that declares 50 million entries was opened")
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 16<<20 {
		t.Fatalf("opening it reserved %d MiB", got>>20)
	}
	if KindOf(err) != KindTooLarge {
		t.Fatalf("got %v, want a too-large error", err)
	}
}

func TestZipWith70000EntriesStillOpens(t *testing.T) {
	const entries = 70000
	p := filepath.Join(t.TempDir(), "many.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for i := 0; i < entries; i++ {
		if _, err := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%06d.txt", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(zw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	a, err := locateZip(p)
	if err != nil {
		t.Fatal(err)
	}
	src, err := a.open("")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if got := len(src.(*zipSource).zr.File); got != entries {
		t.Fatalf("opened %d entries, want %d", got, entries)
	}
}
