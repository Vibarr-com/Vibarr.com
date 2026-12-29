package apps_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/db"
)

func TestAppsCreateNormalizesBareHostPortAndAPIPaths(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := apps.NewService(dbm)
	ctx := context.Background()

	a, err := svc.Create(ctx, apps.CreateInput{
		AppType: "radarr",
		Name:    "LAN Radarr",
		BaseURL: "192.168.1.10:7878/api/v3/",
		APIKey:  "k1",
	})
	if err != nil {
		t.Fatalf("Create bare host:port: %v", err)
	}
	if a.BaseURL != "http://192.168.1.10:7878" {
		t.Fatalf("BaseURL = %q, want http://192.168.1.10:7878", a.BaseURL)
	}

	if _, err := svc.Create(ctx, apps.CreateInput{
		AppType: "radarr",
		Name:    "Bad Scheme",
		BaseURL: "ftp://192.168.1.10:7878",
	}); err == nil {
		t.Fatal("expected ftp:// scheme to be rejected")
	}
}
