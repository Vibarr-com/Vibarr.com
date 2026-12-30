package importer

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"testing"
)

type countingReaderAt struct {
	io.ReaderAt
	served int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.served += int64(n)
	return n, err
}

// zipWithFalseTable holds the given number of file records behind a footer that declares one.
func zipWithFalseTable(records int) []byte {
	local := make([]byte, 30)
	copy(local, "PK\x03\x04")
	record := make([]byte, 46)
	copy(record, "PK\x01\x02")
	data := append(local, bytes.Repeat(record, records)...)
	end := make([]byte, 22)
	copy(end, "PK\x05\x06")
	binary.LittleEndian.PutUint16(end[8:], 1)
	binary.LittleEndian.PutUint16(end[10:], 1)
	binary.LittleEndian.PutUint32(end[12:], uint32(len(record)))
	binary.LittleEndian.PutUint32(end[16:], uint32(len(local)))
	return append(data, end...)
}

// zipWithSecondFooter ends in a footer with one entry whose comment holds a second footer.
// archive/zip goes by the second one, which declares the given number of entries.
func zipWithSecondFooter(entries uint64, size int64) io.ReaderAt {
	const commentLen = 56 + 20 + 22 + 1
	tail := make([]byte, 22+commentLen)
	first, rec, loc, second := tail[:22], tail[22:78], tail[78:98], tail[98:120]
	at := size - int64(len(tail))
	copy(first, "PK\x05\x06")
	binary.LittleEndian.PutUint16(first[10:], 1)
	binary.LittleEndian.PutUint32(first[12:], 46)
	binary.LittleEndian.PutUint16(first[20:], commentLen)
	copy(rec, "PK\x06\x06")
	binary.LittleEndian.PutUint64(rec[32:], entries)
	copy(loc, "PK\x06\x07")
	binary.LittleEndian.PutUint64(loc[8:], uint64(at)+22)
	binary.LittleEndian.PutUint32(loc[16:], 1)
	copy(second, "PK\x05\x06")
	binary.LittleEndian.PutUint16(second[10:], 0xffff)
	return &sparseTail{tail: tail, at: at}
}

// sparseTail is a large file of zeros that starts with a local header and ends in tail.
type sparseTail struct {
	tail []byte
	at   int64
}

func (s *sparseTail) ReadAt(p []byte, off int64) (int, error) {
	size := s.at + int64(len(s.tail))
	n := 0
	for ; n < len(p) && off+int64(n) < size; n++ {
		pos := off + int64(n)
		switch {
		case pos < 4:
			p[n] = "PK\x03\x04"[pos]
		case pos >= s.at:
			p[n] = s.tail[pos-s.at]
		default:
			p[n] = 0
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func inspectMeasured(ra io.ReaderAt, size int64, split bool) (ArchiveInspection, uint64) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res := inspectZIP(ra, size, split)
	runtime.ReadMemStats(&after)
	return res, after.TotalAlloc - before.TotalAlloc
}

func TestInspectZIPStopsWhenTheTableIsLargerThanDeclared(t *testing.T) {
	data := zipWithFalseTable(400000)
	for name, split := range map[string]bool{"whole file": false, "split volume": true} {
		t.Run(name, func(t *testing.T) {
			ra := &countingReaderAt{ReaderAt: bytes.NewReader(data)}
			res, allocated := inspectMeasured(ra, int64(len(data)), split)
			if ra.served > 6<<20 {
				t.Errorf("read %d MiB of a table declared as 46 bytes", ra.served>>20)
			}
			if allocated > 64<<20 {
				t.Errorf("inspecting it allocated %d MiB", allocated>>20)
			}
			if res.Corrupt == split {
				t.Errorf("unexpected result %+v", res)
			}
		})
	}
}

func TestInspectZIPIgnoresAHugeEntryCount(t *testing.T) {
	const size = 6 << 30
	res, allocated := inspectMeasured(zipWithSecondFooter(100_000_000, size), size, false)
	if allocated > 64<<20 {
		t.Errorf("inspecting it allocated %d MiB", allocated>>20)
	}
	if !res.Corrupt {
		t.Errorf("unexpected result %+v", res)
	}
}
