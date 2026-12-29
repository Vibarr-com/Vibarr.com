package unpack

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var par2Volumes = []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"}

func volumePaths(dir string, names ...string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = filepath.Join(dir, n)
	}
	return out
}

func removeAll(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

func writeSFVFor(t *testing.T, dir string, names ...string) {
	t.Helper()
	var b strings.Builder
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %08x\n", n, crc32.ChecksumIEEE(data))
	}
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUnpackedVolumesAreSkippedByPar2(t *testing.T) {
	for _, opts := range []Par2Options{{}, {Quick: true}, {Repair: true}} {
		dir := fixture(t, "par2")
		vols := volumePaths(dir, par2Volumes...)
		if err := RecordUnpacked(vols[0], vols); err != nil {
			t.Fatal(err)
		}
		// Interrupted after the first two volumes were deleted.
		removeAll(t, vols[0], vols[1])
		report, err := checkPar2(t, dir, opts)
		if err != nil {
			t.Fatalf("check with %+v: %v", opts, err)
		}
		if report.Repaired || report.BlocksNeeded != 0 || len(report.Damaged()) != 0 {
			t.Fatalf("deleted volumes of an unpacked set counted as damage: %+v", report)
		}
		for _, v := range vols[:2] {
			if _, err := os.Stat(v); !os.IsNotExist(err) {
				t.Fatalf("%s was rebuilt although its set is already unpacked", filepath.Base(v))
			}
		}
	}
}

func TestUnpackedMarkerDoesNotHideDamage(t *testing.T) {
	dir := fixture(t, "par2")
	vols := volumePaths(dir, par2Volumes...)
	if err := RecordUnpacked(vols[0], vols); err != nil {
		t.Fatal(err)
	}
	// A volume still on disk is checked like any other file.
	flipBytes(t, vols[3], 500, 16)
	removeAll(t, vols[0])
	if _, err := checkPar2(t, dir, Par2Options{}); !IsKind(err, KindCorrupt) {
		t.Fatalf("damage in a volume still on disk must be reported, got %v", err)
	}
}

func TestUnpackedVolumesAreSkippedBySFVAndOrphanCheck(t *testing.T) {
	dir := fixture(t, "parts5")
	vols := volumePaths(dir, par2Volumes...)
	writeSFVFor(t, dir, par2Volumes...)
	removeAll(t, vols[0], vols[1])
	if _, err := CheckSFV(context.Background(), dir); !IsKind(err, KindCorrupt) {
		t.Fatalf("without a marker the deleted volumes are missing, got %v", err)
	}
	if err := OrphanedSet(dir); !IsKind(err, KindMissingVolume) {
		t.Fatalf("without a marker the set is orphaned, got %v", err)
	}
	if err := RecordUnpacked(vols[0], vols); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckSFV(context.Background(), dir); err != nil {
		t.Fatalf("SFV must skip volumes of an unpacked set: %v", err)
	}
	if err := OrphanedSet(dir); err != nil {
		t.Fatalf("orphan check must skip volumes of an unpacked set: %v", err)
	}
	got := UnpackedVolumes(vols[3])
	if len(got) != 4 || got[0] != vols[0] {
		t.Fatalf("UnpackedVolumes = %v", got)
	}
}

func TestUnpackedMarkerKeepsEverySetAndIgnoresJunk(t *testing.T) {
	dir := t.TempDir()
	a := volumePaths(dir, "a.part1.rar", "a.part2.rar")
	b := volumePaths(dir, "b.part1.rar", "b.part2.rar")
	outside := filepath.Join(t.TempDir(), "c.part1.rar")
	if err := RecordUnpacked(a[0], a); err != nil {
		t.Fatal(err)
	}
	if err := RecordUnpacked(b[0], append(b, outside)); err != nil {
		t.Fatal(err)
	}
	if len(UnpackedVolumes(a[1])) != 2 || len(UnpackedVolumes(b[1])) != 2 {
		t.Fatalf("both sets must stay recorded: a=%v b=%v", UnpackedVolumes(a[1]), UnpackedVolumes(b[1]))
	}
	if UnpackedVolumes(filepath.Join(dir, "c.part1.rar")) != nil {
		t.Fatal("a volume from another folder must not be recorded")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".vibarr-unpacked-*.tmp"))
	if len(matches) != 0 {
		t.Fatalf("temporary marker files left behind: %v", matches)
	}

	if err := os.WriteFile(filepath.Join(dir, UnpackedMarkerName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if UnpackedVolumes(a[0]) != nil {
		t.Fatal("a damaged marker must be ignored")
	}
	RemoveUnpackedMarkers(dir)
	if _, err := os.Stat(filepath.Join(dir, UnpackedMarkerName)); !os.IsNotExist(err) {
		t.Fatal("marker not removed")
	}
}
