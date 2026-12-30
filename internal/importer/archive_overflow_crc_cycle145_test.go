package importer

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCycle145ArchiveOverflowCRCsAndEmptyZIP(t *testing.T) {
	dir := t.TempDir()

	// 1. 7z with signed-int64-overflowing NextHeaderSize (0xFFFFFFFFFFFFFFFF) MUST be caught as corrupt.
	overflow7z := make([]byte, 64)
	copy(overflow7z[0:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C})
	binary.LittleEndian.PutUint64(overflow7z[12:20], 0)
	binary.LittleEndian.PutUint64(overflow7z[20:28], ^uint64(0)) // would wrap to -1 in signed int64!
	binary.LittleEndian.PutUint32(overflow7z[8:12], crc32.ChecksumIEEE(overflow7z[12:32]))
	p7z := filepath.Join(dir, "overflow.7z")
	_ = os.WriteFile(p7z, overflow7z, 0o644)
	f7z, _ := os.Open(p7z)
	got7z := InspectArchiveFile(f7z, int64(len(overflow7z)))
	_ = f7z.Close()
	if !got7z.Corrupt {
		t.Fatalf("expected 7z with overflowing NextHeaderSize to be marked corrupt, got %+v", got7z)
	}

	// 2. 7z with bad non-zero StartHeaderCRC MUST be marked corrupt (even for split volumes).
	badCRC7z := make([]byte, 64)
	copy(badCRC7z[0:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C})
	binary.LittleEndian.PutUint32(badCRC7z[8:12], 0xDEADBEEF)
	binary.LittleEndian.PutUint64(badCRC7z[12:20], 1<<20)
	binary.LittleEndian.PutUint64(badCRC7z[20:28], 128)
	p7zSplit := filepath.Join(dir, "corrupt.7z.001")
	_ = os.WriteFile(p7zSplit, badCRC7z, 0o644)
	f7zS, _ := os.Open(p7zSplit)
	got7zS := InspectArchiveFile(f7zS, int64(len(badCRC7z)))
	_ = f7zS.Close()
	if !got7zS.Corrupt || !strings.Contains(got7zS.Detail, "CRC32") {
		t.Fatalf("expected 7z bad CRC32 to be caught even on split volume, got %+v", got7zS)
	}

	// 3. RAR5 with truncated leading header MUST be marked corrupt.
	truncRAR5 := make([]byte, 20)
	copy(truncRAR5[0:8], []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00})
	truncRAR5[12] = 64 // declares 64-byte leading header, but only 7 bytes remain
	pRARTrunc := filepath.Join(dir, "trunc.rar")
	_ = os.WriteFile(pRARTrunc, truncRAR5, 0o644)
	fRT, _ := os.Open(pRARTrunc)
	gotRT := InspectArchiveFile(fRT, int64(len(truncRAR5)))
	_ = fRT.Close()
	if !gotRT.Corrupt {
		t.Fatalf("expected truncated RAR5 leading header to be marked corrupt, got %+v", gotRT)
	}

	// 4. RAR5 with non-zero wrong CRC32 MUST be marked corrupt; valid CRC32 passes.
	var rarBody bytes.Buffer
	rarBody.Write(encodeRAR5Vint(1)) // Main header
	rarBody.Write(encodeRAR5Vint(0)) // flags
	sizeVint := encodeRAR5Vint(uint64(rarBody.Len()))
	validCRC := crc32.ChecksumIEEE(append(append([]byte{}, sizeVint...), rarBody.Bytes()...))

	goodRAR5 := append([]byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00}, make([]byte, 4)...)
	binary.LittleEndian.PutUint32(goodRAR5[8:12], validCRC)
	goodRAR5 = append(goodRAR5, sizeVint...)
	goodRAR5 = append(goodRAR5, rarBody.Bytes()...)
	goodRAR5 = append(goodRAR5, make([]byte, 16)...)

	pRARGood := filepath.Join(dir, "good.rar")
	_ = os.WriteFile(pRARGood, goodRAR5, 0o644)
	fRG, _ := os.Open(pRARGood)
	gotRG := InspectArchiveFile(fRG, int64(len(goodRAR5)))
	_ = fRG.Close()
	if gotRG.Corrupt || gotRG.Encrypted || gotRG.Format != "rar5" {
		t.Fatalf("expected valid RAR5 with matching CRC32 to pass, got %+v", gotRG)
	}

	badRAR5 := append([]byte{}, goodRAR5...)
	binary.LittleEndian.PutUint32(badRAR5[8:12], validCRC^0x01)
	pRARBad := filepath.Join(dir, "badcrc.rar")
	_ = os.WriteFile(pRARBad, badRAR5, 0o644)
	fRB, _ := os.Open(pRARBad)
	gotRB := InspectArchiveFile(fRB, int64(len(badRAR5)))
	_ = fRB.Close()
	if !gotRB.Corrupt || !strings.Contains(gotRB.Detail, "CRC32") {
		t.Fatalf("expected RAR5 with bad CRC32 to be marked corrupt, got %+v", gotRB)
	}

	// 5. Empty ZIP (EOCD-only PK\x05\x06) MUST be flagged corrupt rather than unknown.
	emptyZIP := make([]byte, 22)
	copy(emptyZIP[0:4], "PK\x05\x06")
	pEmptyZIP := filepath.Join(dir, "empty.zip")
	_ = os.WriteFile(pEmptyZIP, emptyZIP, 0o644)
	fEZ, _ := os.Open(pEmptyZIP)
	gotEZ := InspectArchiveFile(fEZ, int64(len(emptyZIP)))
	_ = fEZ.Close()
	if gotEZ.Format != "zip" || !gotEZ.Corrupt {
		t.Fatalf("expected empty ZIP to be flagged corrupt zip, got %+v", gotEZ)
	}

	// 6. 10-byte overflowing RAR5 vint (> uint64 max) MUST be rejected.
	overVint := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02}
	if _, n := readRAR5Vint(overVint); n != 0 {
		t.Fatalf("expected overflowing 10-byte RAR5 vint to fail, got n=%d", n)
	}
}
