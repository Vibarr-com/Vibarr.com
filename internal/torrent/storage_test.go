package torrent

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestStorageWritesMultiFileTorrentWhoseNameStartsWithDots(t *testing.T) {
	for _, name := range []string{"...And Justice for All (1979)", "..hidden"} {
		mi := &MetaInfo{
			Name:        name,
			MultiFile:   true,
			PieceLength: 4,
			TotalLength: 8,
			Files: []FileEntry{
				{Path: []string{"..extras", "a.bin"}, Length: 4, Offset: 0},
				{Path: []string{"b.bin"}, Length: 4, Offset: 4},
			},
		}
		base := t.TempDir()
		s, err := newStorage(base, mi)
		if err != nil {
			t.Fatalf("%q: newStorage: %v", name, err)
		}
		if err := s.WritePiece(0, []byte("abcd")); err != nil {
			t.Fatalf("%q: write piece 0: %v", name, err)
		}
		if err := s.WritePiece(1, []byte("efgh")); err != nil {
			t.Fatalf("%q: write piece 1: %v", name, err)
		}
		s.Close()
		got, err := os.ReadFile(filepath.Join(base, DiskName(name), "..extras", "a.bin"))
		if err != nil || !bytes.Equal(got, []byte("abcd")) {
			t.Fatalf("%q: first file = %q, %v", name, got, err)
		}
		entries, _ := os.ReadDir(filepath.Dir(base))
		for _, e := range entries {
			if e.Name() != filepath.Base(base) && e.Name() == "a.bin" {
				t.Fatalf("%q: data escaped the torrent folder", name)
			}
		}
	}
}
