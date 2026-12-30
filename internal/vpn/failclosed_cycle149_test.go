package vpn

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestCycle149VPNCheckTorrentFailsClosedOnDBReadError(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	g := NewGuard(dbm, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = g.CheckTorrent(ctx, "test", "Dune.2024.1080p")
	if err == nil {
		t.Fatalf("expected CheckTorrent to fail closed when DB config cannot be read")
	}
	var ge *downloads.GateError
	if !errors.As(err, &ge) {
		t.Fatalf("expected *downloads.GateError, got %T (%v)", err, err)
	}
}
