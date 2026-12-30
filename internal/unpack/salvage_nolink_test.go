package unpack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Download folders on file systems without hard links (exFAT drives, some network shares) must
// still get the protected file taken out of the archive.
func TestSalvageUnpostedWorksWithoutHardLinks(t *testing.T) {
	prev := salvageLink
	salvageLink = func(string, string) error { return errors.New("operation not supported") }
	t.Cleanup(func() { salvageLink = prev })

	dir := fixture(t, "par2extra")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected the repair to be impossible first, got %v", err)
	}
	got := SalvageUnposted(context.Background(), dir, report)
	if len(got) != 1 || filepath.Base(got[0]) != "payload.bin" {
		t.Fatalf("salvaged %v, want payload.bin", got)
	}
	if st, err := os.Stat(got[0]); err != nil || st.Size() != 6000 {
		t.Fatalf("salvaged file: %v, %v", st, err)
	}
	for _, name := range tree(t, dir) {
		if strings.HasPrefix(filepath.Base(name), salvagePrefix) {
			t.Fatalf("temporary file left behind: %s", name)
		}
	}
	if _, err := checkPar2(t, dir, Par2Options{Repair: true}); err != nil {
		t.Fatalf("repair with the salvaged file: %v", err)
	}
	wantRestored(t, dir)

	// A name that is already taken is never replaced.
	if again := SalvageUnposted(context.Background(), dir, report); len(again) != 0 {
		t.Fatalf("an existing file was salvaged over: %v", again)
	}
}
