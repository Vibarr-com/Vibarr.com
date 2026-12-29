package diagnostics_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

func TestSupportBundleMasksEncodedFormsOfLoginInsideStoredAddress(t *testing.T) {
	configDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	stored := "http://tv.example.org/get.php?username=viewer%2Bhome&password=Zq%40rk%21Lumen%2FNine"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return insertFilled(ctx, tx, "iptv_playlists", map[string]any{"name": "Provider", "url": dbm.EncryptSecret("iptv.source_url", stored)})
	})
	if err != nil {
		t.Fatalf("plant playlist: %v", err)
	}

	ring := logring.New(16)
	ring.Append("warn", "livetv", "provider refused Zq@rk!Lumen/Nine for viewer+home", nil)
	ring.Append("warn", "livetv", "provider echoed Zq%40rk%21Lumen%2FNine and viewer%2Bhome", nil)
	ring.Append("warn", "livetv", `provider body {"p":"Zq@rk!Lumen\/Nine"} and WnFAcmshTHVtZW4vTmluZQ==`, nil)

	zipBytes, _, err := diagnostics.BuildSupportBundle(ctx, dbm, diagnostics.SupportBundleOptions{
		AppVersion: "test",
		Doctor:     diagnostics.DoctorOptions{ConfigDir: configDir},
		LogRing:    ring,
		LogDir:     filepath.Join(configDir, "logs"),
	})
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}
	for _, leak := range []string{"Lumen", "viewer+home", "viewer%2Bhome", "WnFAcmshTHVtZW4vTmluZQ=="} {
		if err := diagnostics.VerifySupportBundleZip(zipBytes, []string{leak}); err != nil {
			t.Errorf("%v", err)
		}
	}
}
