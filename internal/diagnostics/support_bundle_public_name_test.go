package diagnostics_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

func TestSupportBundleMasksPublicNameAndSignInNamesFromSettings(t *testing.T) {
	configDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	settings := map[string]any{
		"hosting.remote_access":   map[string]any{"public_host": "films.quietharbor.example", "tunnel_name": "quietharbor-tunnel"},
		"exchange.public_url":     "https://swap.quietharbor.example:8443",
		"vpn.gluetun_username":    "harborkeeper",
		"vpn.gluetun_control_url": "http://gatebox.quietharbor.example:8000",
	}
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for nsKey, val := range settings {
			ns, key, _ := strings.Cut(nsKey, ".")
			jb, _ := json.Marshal(val)
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)", ns, key, string(jb), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("plant settings: %v", err)
	}

	ring := logring.New(16)
	ring.Append("info", "hosting", "tunnel quietharbor-tunnel now serves films.quietharbor.example", nil)
	ring.Append("warn", "exchange", "peer could not reach swap.quietharbor.example", nil)
	ring.Append("warn", "vpn", "control at gatebox.quietharbor.example refused harborkeeper", nil)

	zipBytes, _, err := diagnostics.BuildSupportBundle(ctx, dbm, diagnostics.SupportBundleOptions{
		AppVersion: "test",
		Doctor:     diagnostics.DoctorOptions{ConfigDir: configDir},
		LogRing:    ring,
		LogDir:     filepath.Join(configDir, "logs"),
	})
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}
	for _, leak := range []string{"quietharbor", "harborkeeper"} {
		if err := diagnostics.VerifySupportBundleZip(zipBytes, []string{leak}); err != nil {
			t.Errorf("%v", err)
		}
	}
}
