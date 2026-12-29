package apps_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/db"
)

func TestAppsNotFoundAndUserinfoRejected(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := apps.NewService(dbm)
	ctx := context.Background()

	if _, _, _, err := svc.GetWithKey(ctx, 9999); !errors.Is(err, apps.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := svc.TestConnection(ctx, 9999); !errors.Is(err, apps.ErrNotFound) {
		t.Fatalf("expected ErrNotFound from TestConnection, got %v", err)
	}
	if _, err := svc.Create(ctx, apps.CreateInput{AppType: "radarr", Name: "r", BaseURL: "http://user:pw@radarr:7878"}); err == nil {
		t.Fatalf("expected userinfo in base_url to be rejected")
	}
}
