package vpn

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUpdateConfigClearsGluetunAPIKeyOnTLSDowngradeAndPortChange(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	g := NewGuard(dbm, nil, nil)
	httpsURL := "https://gluetun.example.invalid:8000"
	authMode := "apikey"
	apiKey := "gluetun-tls-secret"
	if _, err := g.UpdateConfig(ctx, ConfigPatch{
		GluetunControlURL: &httpsURL,
		GluetunAuth:       &authMode,
		GluetunAPIKey:     &apiKey,
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	// Downgrading https -> http on the same host and port must clear the saved Gluetun API key.
	httpDowngrade := "http://gluetun.example.invalid:8000"
	cfg, err := g.UpdateConfig(ctx, ConfigPatch{GluetunControlURL: &httpDowngrade})
	if err != nil {
		t.Fatalf("UpdateConfig downgrade: %v", err)
	}
	if cfg.HasGluetunAPIKey {
		t.Fatal("expected Gluetun API key cleared on https -> http downgrade")
	}
	if _, sec, err := g.readConfigAndSecret(ctx); err != nil || sec != "" {
		t.Fatalf("expected stored Gluetun API key cleared, got %q (err=%v)", sec, err)
	}

	// Upgrading default-port http -> https on the same host preserves the saved API key.
	httpDefault := "http://gluetun.example.invalid"
	upgradeKey := "gluetun-upgrade-secret"
	if _, err := g.UpdateConfig(ctx, ConfigPatch{
		GluetunControlURL: &httpDefault,
		GluetunAPIKey:     &upgradeKey,
	}); err != nil {
		t.Fatalf("seed http default: %v", err)
	}
	httpsUpgrade := "https://gluetun.example.invalid"
	cfg, err = g.UpdateConfig(ctx, ConfigPatch{GluetunControlURL: &httpsUpgrade})
	if err != nil {
		t.Fatalf("UpdateConfig upgrade: %v", err)
	}
	if !cfg.HasGluetunAPIKey {
		t.Fatal("expected Gluetun API key preserved on http -> https upgrade")
	}
}
