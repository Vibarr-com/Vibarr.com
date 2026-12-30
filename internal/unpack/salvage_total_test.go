package unpack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// shortEntries lists entries that each claim size bytes but give only one.
type shortEntries struct {
	names []string
	size  int64
	left  int
}

func (s *shortEntries) next() (*entry, error) {
	if len(s.names) == 0 {
		return nil, io.EOF
	}
	e := &entry{name: s.names[0], size: s.size}
	s.names, s.left = s.names[1:], 1
	return e, nil
}

func (s *shortEntries) Read(p []byte) (int, error) {
	if s.left == 0 || len(p) == 0 {
		return 0, io.EOF
	}
	s.left = 0
	p[0] = 'x'
	return 1, nil
}

func (s *shortEntries) Close() error { return nil }

func salvageTwo(t *testing.T, packed, size int64) []string {
	t.Helper()
	dir := t.TempDir()
	a := &archive{format: "rar", name: "release.rar", packed: packed,
		open: func(string) (source, error) {
			return &shortEntries{names: []string{"a.bin", "b.bin"}, size: size}, nil
		}}
	want := salvageWant{size: size, maxGap: size}
	written, _, err := salvageFrom(context.Background(), dir, a, map[string]salvageWant{"a.bin": want, "b.bin": want})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range written {
		names = append(names, filepath.Base(p))
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// Unpacking counts everything an archive holds against the size limit, so files that are each
// small enough cannot fill the disk together when they are taken out for a repair either.
func TestSalvageCountsAllFilesOfAnArchiveAgainstTheSizeLimit(t *testing.T) {
	const size = int64(200 << 20)
	if got := salvageTwo(t, 1024, size); len(got) != 1 {
		t.Fatalf("took out %v (%d MiB each) of a 1 KiB archive, want only the first", got, size>>20)
	}
	if got := salvageTwo(t, 1<<20, size); len(got) != 2 {
		t.Fatalf("took out %v of an archive large enough for both", got)
	}
}
