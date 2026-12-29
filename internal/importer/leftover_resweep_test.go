package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLeftoverTempsAreSweptAgainOnALongRunningServer(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	e.imp.opt.Now = func() time.Time { return now }

	// A copy that was cut short by a crash shortly before the restart.
	dir := filepath.Join(e.media, "Movies", "Sintel (2010)")
	_ = os.MkdirAll(dir, 0o755)
	keep := filepath.Join(dir, "Sintel (2010).mkv")
	_ = os.WriteFile(keep, []byte("video"), 0o644)
	leftover := filepath.Join(dir, "Sintel (2010) - [1080p].mkv.vibarr.import.tmp")
	writeAged(t, leftover, "half a copy", 2*time.Hour)

	if _, err := e.imp.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	e.imp.asyncWG.Wait()
	if _, err := os.Stat(leftover); err != nil {
		t.Fatalf("a recent temp file must survive the first sweep: %v", err)
	}

	now = now.Add(23 * time.Hour)
	if _, err := e.imp.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	e.imp.asyncWG.Wait()
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("the leftover temp file is still there a day later (err=%v)", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the library video must stay: %v", err)
	}
}
