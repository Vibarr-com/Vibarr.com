package backup

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// Copies named by a clock that once ran ahead must not hold the retention slots for ever.
func TestPruneMirroredArchivesDropsCopiesDatedAfterTheNewest(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"vibarr_mirror_20990101_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20990102_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20990103_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20261201_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20261202_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20261203_000000_aaaaaaaa.vbrbak",
		"vibarr_mirror_20261204_000000_aaaaaaaa.vbrbak",
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newest := names[6]
	pruned, kept := pruneMirroredArchives(dir, 3, newest, time.Now())
	if pruned != 4 || kept != 3 {
		t.Fatalf("pruned=%d kept=%d, want 4 and 3", pruned, kept)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, de := range entries {
		left = append(left, de.Name())
	}
	sort.Strings(left)
	want := []string{names[4], names[5], names[6]}
	if len(left) != len(want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	for i := range want {
		if left[i] != want[i] {
			t.Fatalf("left %v, want %v", left, want)
		}
	}
}
