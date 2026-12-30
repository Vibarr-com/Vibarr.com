package importer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func buildEncryptedRAR4Header() []byte {
	// 7-byte RAR4 marker + main header (0x73) with flag 0x0080 (encrypted headers)
	buf := []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00}
	hdr := make([]byte, 13)
	hdr[2] = 0x73
	binary.LittleEndian.PutUint16(hdr[3:5], 0x0080)
	binary.LittleEndian.PutUint16(hdr[5:7], uint16(len(hdr)))
	return append(buf, hdr...)
}

func buildEncrypted7zHeader() []byte {
	// 32-byte 7z start header pointing to an 8-byte NextHeader containing AES-256-SHA256 coder ID (06 F1 07 01)
	hdr := make([]byte, 32)
	copy(hdr[0:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C})
	nextHdr := []byte{0x17, 0x06, 0xF1, 0x07, 0x01, 0x00, 0x00, 0x00}
	binary.LittleEndian.PutUint64(hdr[12:20], 0)
	binary.LittleEndian.PutUint64(hdr[20:28], uint64(len(nextHdr)))
	return append(hdr, nextHdr...)
}

func TestPickVideosPrioritizesPrimaryVolumeInLargeMultiVolumeRARSet(t *testing.T) {
	dir := t.TempDir()
	// Create 15 continuation volumes (.r00..r14) that sort alphabetically BEFORE .rar!
	for i := 0; i < 15; i++ {
		p := filepath.Join(dir, fmt.Sprintf("movie.r%02d", i))
		if err := os.WriteFile(p, bytes.Repeat([]byte("X"), 1024), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Primary header-bearing volume is password-protected RAR4.
	if err := os.WriteFile(filepath.Join(dir, "movie.rar"), buildEncryptedRAR4Header(), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	_, err := PickVideos(dir, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrEncryptedArchive) {
		t.Fatalf("PickVideos multi-volume encrypted RAR = %v, want ErrEncryptedArchive", err)
	}
}

func TestPickVideosDetectsSplitNumeric7zEncryptedArchive(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "release.001"), buildEncrypted7zHeader(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release.002"), bytes.Repeat([]byte("Y"), 1024), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	_, err := PickVideos(dir, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrEncryptedArchive) {
		t.Fatalf("PickVideos split .001 encrypted 7z = %v, want ErrEncryptedArchive", err)
	}
}

func TestCheckISOBMFFBoxesAllowsManyBoxesBeforeMoovAndStyp(t *testing.T) {
	makeBox := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}

	var buf bytes.Buffer
	buf.Write(makeBox("styp", []byte("msdh\x00\x00\x00\x00")))
	// 80 small padding/fragment boxes (> old 64-box limit) before moov
	for i := 0; i < 80; i++ {
		buf.Write(makeBox("free", []byte("pad!")))
	}
	buf.Write(makeBox("moov", []byte("mvhd-stub")))

	raw := buf.Bytes()
	if reason := checkISOBMFFBoxes(bytes.NewReader(raw), int64(len(raw))); reason != "" {
		t.Fatalf("valid fragmented MP4 with 80 boxes before moov failed: %s", reason)
	}

	// Without moov must still fail as truncated/unfinalized.
	var noMoov bytes.Buffer
	noMoov.Write(makeBox("ftyp", []byte("isom\x00\x00\x00\x00")))
	noMoov.Write(makeBox("mdat", []byte("payload")))
	if reason := checkISOBMFFBoxes(bytes.NewReader(noMoov.Bytes()), int64(noMoov.Len())); reason == "" {
		t.Fatalf("MP4 without moov should fail validation")
	}
}
