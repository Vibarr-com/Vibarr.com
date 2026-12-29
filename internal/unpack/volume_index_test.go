package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func rar5VolumeHeader(volume uint64) []byte {
	b := append([]byte{}, rar5Signature...)
	b = append(b, 0, 0, 0, 0)       // header CRC, not checked by the probe
	b = append(b, 0x10, 0x01, 0x00) // size, type main archive, no extra area
	b = append(b, 0x03)             // volume, volume number present
	for {
		c := byte(volume & 0x7f)
		volume >>= 7
		if volume == 0 {
			b = append(b, c)
			break
		}
		b = append(b, c|0x80)
	}
	return append(b, make([]byte, 64)...)
}

func TestHugeVolumeNumberFromNameIsIgnored(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"show.part1.rar", "show.part2.rar", "show.part2000000.rar"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vs, err := resolveRARSet(filepath.Join(dir, "show.part1.rar"))
	if err != nil {
		t.Fatal(err)
	}
	if len(vs.paths) != 2 {
		t.Fatalf("got %d volume slots, want 2", len(vs.paths))
	}
}

func TestHugeVolumeNumberFromHeaderIsIgnored(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"a1b2c3": rar5VolumeHeader(0),
		"d4e5f6": rar5VolumeHeader(1),
		"g7h8i9": rar5VolumeHeader(2000000),
		"j0k1l2": rar5VolumeHeader(1 << 63),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vs, err := resolveRARSet(filepath.Join(dir, "a1b2c3"))
	if err != nil {
		t.Fatal(err)
	}
	if len(vs.paths) != 2 {
		t.Fatalf("got %d volume slots, want 2", len(vs.paths))
	}
}
