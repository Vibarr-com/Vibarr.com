package unpack

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A repair sets every damaged file to its recorded size before it rebuilds the blocks. When it is
// stopped part-way the names and sizes all match, so the quick check must not vouch for them.
func TestInterruptedRepairIsNotTrustedByTheQuickCheck(t *testing.T) {
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 8000, 1)
	writeRandomFile(t, filepath.Join(dir, "b.bin"), 8000, 2)
	writePar2Set(t, dir, 1000, 8, "a.bin", "b.bin")
	target := filepath.Join(dir, "b.bin")
	want := fileSum(t, target)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := Par2Options{Repair: true, Quick: true, Progress: func(phase string, _ float64) {
		if phase == "repair" {
			cancel()
		}
	}}
	if _, err := CheckPar2(ctx, dir, stop); err == nil {
		t.Fatal("expected the cancelled repair to fail")
	}
	if st, err := os.Stat(target); err != nil || st.Size() != 8000 {
		t.Fatalf("the test needs the half-repaired file left at full size: %v, %v", st, err)
	}

	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true, Quick: true})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got := fileSum(t, target); got != want {
		t.Fatal("a half-repaired file was accepted as intact")
	}
	if !report.Repaired {
		t.Fatal("the second run did not repair the file")
	}
	if _, err := os.Lstat(filepath.Join(dir, repairMarkerName)); err == nil {
		t.Fatal("the repair marker was left after a finished repair")
	}

	// A third run finds nothing to do and may take the quick path again.
	if report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true, Quick: true}); err != nil || report.Repaired {
		t.Fatalf("third run: repaired=%v err=%v", report.Repaired, err)
	}
}

// A repair that was killed outright leaves the same state behind; the marker alone must force the
// full check, and it must not be mistaken for a protected file.
func TestRepairMarkerForcesFullCheckAndIsRemovedOnceVerified(t *testing.T) {
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 8000, 3)
	writeRandomFile(t, filepath.Join(dir, "b.bin"), 8000, 4)
	writePar2Set(t, dir, 1000, 8, "a.bin", "b.bin")
	want := fileSum(t, filepath.Join(dir, "b.bin"))
	if err := os.WriteFile(filepath.Join(dir, "b.bin"), make([]byte, 8000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, repairMarkerName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true, Quick: true})
	if err != nil || !report.Repaired {
		t.Fatalf("repaired=%v err=%v", report.Repaired, err)
	}
	if got := fileSum(t, filepath.Join(dir, "b.bin")); got != want {
		t.Fatal("the zeroed file was not rebuilt")
	}
	if _, err := os.Lstat(filepath.Join(dir, repairMarkerName)); err == nil {
		t.Fatal("the repair marker was left after the files verified")
	}
	if _, ok := par2Path(dir, repairMarkerName); ok {
		t.Fatal("a recovery set must not be able to name the repair marker")
	}
}

// A protected name that is a link must never be followed: the repair would write wherever it points.
func TestPar2RefusesAProtectedNameThatIsALink(t *testing.T) {
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 8000, 5)
	writeRandomFile(t, filepath.Join(dir, "b.bin"), 8000, 6)
	writePar2Set(t, dir, 1000, 8, "a.bin", "b.bin")
	outside := filepath.Join(t.TempDir(), "elsewhere.bin")
	if err := os.WriteFile(outside, make([]byte, 8000), 0o644); err != nil {
		t.Fatal(err)
	}
	before := fileSum(t, outside)
	if err := os.Remove(filepath.Join(dir, "b.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "b.bin")); err != nil {
		t.Skipf("links are not available here: %v", err)
	}
	_, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	wantKind(t, err, KindUnsafe)
	if fileSum(t, outside) != before {
		t.Fatal("the repair wrote through the link to a file outside the folder")
	}
}

func TestPar2RefusesAProtectedNameUnderALinkedFolder(t *testing.T) {
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 8000, 7)
	writeRandomFile(t, filepath.Join(dir, "sub", "b.bin"), 8000, 8)
	writePar2Set(t, dir, 1000, 8, "a.bin", "sub/b.bin")
	elsewhere := t.TempDir()
	outside := filepath.Join(elsewhere, "b.bin")
	if err := os.WriteFile(outside, make([]byte, 8000), 0o644); err != nil {
		t.Fatal(err)
	}
	before := fileSum(t, outside)
	if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "sub")); err != nil {
		t.Skipf("links are not available here: %v", err)
	}
	_, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	wantKind(t, err, KindUnsafe)
	if fileSum(t, outside) != before {
		t.Fatal("the repair wrote through the linked folder to a file outside the download")
	}
}
