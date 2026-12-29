package sports

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSportsCreateAndUpdateRejectUnknownProfile(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	ixSvc := indexers.NewService(dbm, movSvc)
	dlSvc := downloads.NewService(dbm)
	svc := NewService(dbm, ixSvc, dlSvc)
	ctx := context.Background()

	if _, err := svc.Create(ctx, CreateInput{
		Sport:     "basketball",
		League:    "NBA",
		EventDate: "2026-06-15",
		ProfileID: "no-such-profile",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unknown profile") {
		t.Fatalf("expected unknown profile error on Create, got %v", err)
	}

	ev, err := svc.Create(ctx, CreateInput{
		Sport:     "basketball",
		League:    "NBA",
		EventDate: "2026-06-15",
		ProfileID: "1080p-direct",
	})
	if err != nil {
		t.Fatalf("Create valid event: %v", err)
	}

	bad := "ghost-profile"
	if _, err := svc.Update(ctx, ev.ID, UpdateInput{ProfileID: &bad}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unknown profile") {
		t.Fatalf("expected unknown profile error on Update, got %v", err)
	}
}
