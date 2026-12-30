package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRARSetIgnoresFilesThatOnlyLookLikeOldVolumes(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "Tool.rar")
	if err := os.WriteFile(archive, buildRAR5(rarEntry{name: "a.txt", data: []byte("hello")}), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Tool.x64", "Tool.x86", "Tool.s19"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("not an archive"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set, err := resolveRARSet(archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.paths) != 1 || set.firstGap() != -1 {
		t.Fatalf("expected the single volume with no gap, got %d slot(s), first gap %d", len(set.paths), set.firstGap())
	}
	if got := VolumeFiles(archive); len(got) != 1 || got[0] != archive {
		t.Fatalf("expected only Tool.rar, got %v", got)
	}
	if _, err := extract(t, archive, Options{}); err != nil {
		t.Fatalf("unpack failed: %v", err)
	}
}

func TestRARSetKeepsRealHighLetterVolumes(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "set.rar")
	volume := filepath.Join(dir, "set.s00")
	for _, p := range []string{archive, volume} {
		if err := os.WriteFile(p, buildRAR5(rarEntry{name: "a.txt", data: []byte("hello")}), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := VolumeFiles(archive)
	if len(got) != 2 {
		t.Fatalf("expected set.rar and set.s00, got %v", got)
	}
}
