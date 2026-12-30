package importer

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestParseRAR5HeaderBodyHandlesMaxUint64VintsWithoutPanic(t *testing.T) {
	// 1. File header (type=2) with flags=0x01 (extra area present) and extraSize=math.MaxUint64 (10-byte vint).
	maxVint := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}
	h1 := append([]byte{0x02, 0x01}, maxVint...)
	h1 = append(h1, 0x00, 0x00, 0x00, 0x00)
	enc, _, _ := parseRAR5HeaderBody(h1, 64)
	if enc {
		t.Fatalf("unexpected encrypted verdict for oversized extraSize")
	}

	// 2. File header (type=2) with valid extraSize pointing to an extra record whose recSize=math.MaxUint64.
	extra := append([]byte(nil), maxVint...)
	h2 := []byte{0x02, 0x01, byte(len(extra))}
	h2 = append(h2, extra...)
	enc2, _, _ := parseRAR5HeaderBody(h2, 64)
	if enc2 {
		t.Fatalf("unexpected encrypted verdict for oversized recSize")
	}

	// 3. Full InspectArchiveFile on a crafted RAR5 blob with storedCRC=0 and oversized extraSize.
	sig := []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}
	var blob bytes.Buffer
	blob.Write(sig)
	blob.Write([]byte{0x00, 0x00, 0x00, 0x00}) // storedCRC = 0
	blob.WriteByte(byte(len(h1)))              // header size vint
	blob.Write(h1)
	raw := blob.Bytes()
	p := filepath.Join(t.TempDir(), "crafted.rar")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatalf("write crafted rar: %v", err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatalf("open crafted rar: %v", err)
	}
	defer f.Close()
	res := InspectArchiveFile(f, int64(len(raw)))
	if res.Format != "rar5" {
		t.Fatalf("expected rar5 format, got %+v", res)
	}
}
