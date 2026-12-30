package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzRARHeaderProbe(f *testing.F) {
	f.Add([]byte{0x33, 0x92, 0xb5, 0xe5, 0x0a, 0x01, 0x05, 0x06, 0x00, 0x05, 0x01, 0x01, 0x80, 0x80, 0x00})
	f.Add([]byte{0, 0, 0, 0, 0x0b, 0x01, 0x05, 0x01, 0x05, 0x03, 0x02})
	f.Add([]byte{0xcf, 0x90, 0x73, 0x01, 0x01, 0x0d, 0x00})
	f.Add([]byte{0, 0, 0, 0, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		var info rarInfo
		info.VolumeNumber = -1
		probeRAR5Head(b, &info)
		probeRAR4Head(b, &info)
		probeRAR5Tail(b, &info)
		probeRAR4Tail(b, &info)
		if _, n := readVint(b); n < 0 || n > len(b) {
			t.Fatalf("readVint used %d of %d bytes", n, len(b))
		}
	})
}

func FuzzRARVolumeEdges(f *testing.F) {
	f.Add(append(append([]byte{}, rar5Signature...), 0, 0, 0, 0, 0x0b, 0x02, 0x1a, 0xff, 0xff, 0xff, 0x7f), byte(5))
	f.Add(append(append([]byte{}, rar4Signature...), 0, 0, 0x74, 0x03, 0x81, 0x20, 0x00, 0xff, 0xff, 0xff, 0xff), byte(4))
	f.Fuzz(func(t *testing.T, b []byte, version byte) {
		path := filepath.Join(t.TempDir(), "v")
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		v := 4
		if version%2 == 1 {
			v = 5
		}
		_ = probeRAREdges(path, v)
	})
}
