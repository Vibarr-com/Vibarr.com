package unpack

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ent := range entries {
		names = append(names, ent.Name())
	}
	sort.Strings(names)
	return names
}

// Recovery files posted under random names are found by their content.
func TestNameRecoveryFilesFindsRecoveryFilesByContent(t *testing.T) {
	dir := fixture(t, "par2")
	for from, to := range map[string]string{"set.par2": "4e1d9a07", "set.vol0+2.par2": "b77c01aa.bin", "set.part1.rar": "c0ffee11"} {
		if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "4e1d9a07.par2"), []byte("someone else's file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := NameRecoveryFiles(dir); got != 1 {
		t.Fatalf("renamed %d files, want 1 (b77c01aa.bin); folder: %v", got, dirNames(t, dir))
	}
	for _, name := range []string{"b77c01aa.bin.par2", "4e1d9a07", "4e1d9a07.par2", "c0ffee11", "set.vol2+4.par2"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s should be there: %v; folder: %v", name, err, dirNames(t, dir))
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "4e1d9a07.par2")); err != nil || string(got) != "someone else's file" {
		t.Fatalf("an existing file was replaced: %q, %v", got, err)
	}
}

// A damaged volume under a random name no longer matches by its first bytes; its other slices
// still identify it, so it gets its name back and only its damage is rebuilt.
func TestPar2RepairsADamagedVolumeUnderARandomName(t *testing.T) {
	dir := fixture(t, "par2")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 600, 16)
	if err := os.Rename(filepath.Join(dir, "set.part2.rar"), filepath.Join(dir, "7f3a2c9e41")); err != nil {
		t.Fatal(err)
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if report.Renamed["7f3a2c9e41"] != "set.part2.rar" {
		t.Fatalf("the damaged volume was not given its name back: %+v", report.Renamed)
	}
	wantRestored(t, dir)
	if _, err := os.Lstat(filepath.Join(dir, "7f3a2c9e41")); err == nil {
		t.Fatalf("the damaged copy is still in the folder: %v", dirNames(t, dir))
	}
}
