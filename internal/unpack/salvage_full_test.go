package unpack

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The files taken out for a repair stay until the whole set was checked again, so a drive that is
// full must be given its space back at once.
func TestSalvageGivesTheSpaceBackWhenTheDriveIsFull(t *testing.T) {
	dir := t.TempDir()
	archive := append(append([]byte{}, rar5Signature...), rar5MainHeader...)
	report := &Par2Report{}
	for _, name := range []string{"sub/a.bin", "b.bin", "c.bin"} {
		archive = append(archive, rarFileHeader(rarEntry{name: name}, 4, 0)...)
		archive = append(archive, "data"...)
		report.Files = append(report.Files, Par2File{Name: name, Size: 4, Missing: true, BadBlocks: 1, Blocks: 1,
			SliceSize: 4, SetRecoveryBlocks: 1})
	}
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), append(archive, rar5EndHeader...), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { salvageWrite = (*os.File).Write }()
	writes := 0
	salvageWrite = func(f *os.File, b []byte) (int, error) {
		if writes++; writes == 2 {
			return 0, syscall.ENOSPC
		}
		return f.Write(b)
	}
	if got := SalvageUnposted(context.Background(), dir, report); len(got) != 0 {
		t.Fatalf("kept %v on a full drive", got)
	}
	if writes != 2 {
		t.Fatalf("wrote %d times, want to stop at the failed write", writes)
	}
	if left := tree(t, dir); len(left) != 1 {
		t.Fatalf("files left in the folder: %v", left)
	}
}
