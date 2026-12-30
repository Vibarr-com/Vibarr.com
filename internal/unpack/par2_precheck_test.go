package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

// Recovery packets that are present but spoiled pass the block count, so the
// repair must prove it can be solved before creating or resizing any file.
func TestPar2RepairThatCannotSucceedLeavesFilesAlone(t *testing.T) {
	dir := fixture(t, "par2")
	if err := os.Remove(filepath.Join(dir, "set.part2.rar")); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "set.part3.rar"), 1500); err != nil {
		t.Fatal(err)
	}
	for off := int64(200); off < 6300; off += 500 {
		flipBytes(t, filepath.Join(dir, "set.vol2+4.par2"), off, 4)
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	wantKind(t, err, KindCorrupt)
	if report.BlocksNeeded > report.BlocksAvailable {
		t.Fatalf("the spoiled packets should still be counted, so the early check lets the repair start: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(dir, "set.part2.rar")); !os.IsNotExist(err) {
		t.Fatalf("a missing file must not be created when the repair cannot succeed: %v", err)
	}
	st, err := os.Stat(filepath.Join(dir, "set.part3.rar"))
	if err != nil || st.Size() != 1500 {
		t.Fatalf("a damaged file must keep its size when the repair cannot succeed: %v %v", st, err)
	}
}
