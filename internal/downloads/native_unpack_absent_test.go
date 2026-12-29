package downloads

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The recovery set also protects a file that was never posted (here the file inside the
// volumes). An intact download still unpacks; a damaged or incomplete one still fails.
func TestFinalizeIgnoresRecoveryEntriesForFilesThatWereNeverPosted(t *testing.T) {
	t.Run("intact volumes", func(t *testing.T) {
		dir := stagedSet(t, "par2extra")
		if err := finalize(dir, 0, ""); err != nil {
			t.Fatalf("intact download failed: %v", err)
		}
		wantPayload(t, dir)
	})
	t.Run("intact volumes after missing recovery articles", func(t *testing.T) {
		dir := stagedSet(t, "par2extra")
		if err := finalize(dir, 2, ""); err != nil {
			t.Fatalf("intact download failed: %v", err)
		}
		wantPayload(t, dir)
	})
	t.Run("damaged volume", func(t *testing.T) {
		// The unposted file is taken out of the damaged volumes, so repair only has to rebuild
		// the damage instead of the whole file.
		dir := stagedSet(t, "par2extra")
		flipJobBytes(t, filepath.Join(dir, "set.part2.rar"), 1000)
		if err := finalize(dir, 1, ""); err != nil {
			t.Fatalf("repairable download failed: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
	t.Run("damage beyond repair", func(t *testing.T) {
		dir := stagedSet(t, "par2extra")
		for _, name := range []string{"set.part1.rar", "set.part2.rar", "set.part3.rar"} {
			flipJobBytes(t, filepath.Join(dir, name), 700)
			flipJobBytes(t, filepath.Join(dir, name), 1500)
		}
		before := jobFiles(t, dir)
		err := finalize(dir, 6, "")
		if err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Fatalf("damage that cannot be repaired must fail the download, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
	t.Run("volume never arrived", func(t *testing.T) {
		dir := stagedSet(t, "par2extra")
		if err := os.Remove(filepath.Join(dir, "set.part4.rar")); err != nil {
			t.Fatal(err)
		}
		if err := finalize(dir, 0, ""); err == nil {
			t.Fatal("a release missing a volume must fail")
		}
		if _, err := os.Stat(filepath.Join(dir, "payload.bin")); err == nil {
			t.Fatal("a partial payload was left for the importer")
		}
	})
}
