package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAged(t *testing.T, p, body string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-age)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveUpgradeLeftovers(t *testing.T) {
	dir := t.TempDir()
	day := 48 * time.Hour
	writeAged(t, filepath.Join(dir, "A.mkv"), "new", day)
	writeAged(t, filepath.Join(dir, "A.mkv"+upgradeTmpSuffix), "tmp", day)
	writeAged(t, filepath.Join(dir, "A.mkv.vibarr.prev.0123456789ab.tmp"), "old", day)
	writeAged(t, filepath.Join(dir, "B.mkv.vibarr.prev.tmp"), "previous", day)
	writeAged(t, filepath.Join(dir, "C.mkv.vibarr.upgrade.0123456789ab.tmp"), "fresh", time.Minute)
	writeAged(t, filepath.Join(dir, "D.mkv.vibarr.upgrade.notes.tmp"), "user", day)

	RemoveUpgradeLeftovers(dir, time.Now().Add(-24*time.Hour))

	gone := []string{"A.mkv" + upgradeTmpSuffix, "A.mkv.vibarr.prev.0123456789ab.tmp", "B.mkv.vibarr.prev.tmp"}
	for _, n := range gone {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s should be gone", n)
		}
	}
	kept := map[string]string{"A.mkv": "new", "B.mkv": "previous", "C.mkv.vibarr.upgrade.0123456789ab.tmp": "fresh", "D.mkv.vibarr.upgrade.notes.tmp": "user"}
	for n, want := range kept {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || string(raw) != want {
			t.Errorf("%s = %q, %v; want %q", n, raw, err, want)
		}
	}
}

func TestReplaceFileUsesOneTempNamePerTarget(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "Movie.mkv")
	writeAged(t, dst, "old", time.Hour)
	writeAged(t, dst+upgradeTmpSuffix, "stale", time.Hour)
	src := filepath.Join(t.TempDir(), "src.mkv")
	writeAged(t, src, "new", time.Hour)
	if _, _, err := replaceFileDetailed(context.Background(), dir, src, dst, false); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(dst); string(raw) != "new" {
		t.Fatalf("target = %q, want new", raw)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("folder holds %d files, want only the target", len(entries))
	}
}
