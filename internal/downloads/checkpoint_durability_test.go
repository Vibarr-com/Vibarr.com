package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNativeUsenetCheckpointIsVersionedAndFailsVisiblyOnWriteError(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	// Point staging_dir to a regular file so MkdirAll for .vibarr-usenet deterministically fails.
	blockerFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		raw, _ := json.Marshal(blockerFile)
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'staging_dir', ?, '2026-01-01T00:00:00Z')",
			string(raw),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	eng := newNativeUsenetEngine(svc)
	sampleNZB := []byte(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="test.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="10" number="1">seg1@example.invalid</segment></segments></file></nzb>`)
	cred := clientCreds{ID: 1, Name: "Built-In", Kind: ClientKindVibarrUsenet, Enabled: true}
	if _, err := eng.Submit(ctx, cred, "Sample.Release.1080p", sampleNZB); err == nil {
		t.Fatalf("expected Submit to fail visibly when checkpoint state cannot be written")
	}

	// Now point staging_dir to a writable folder and verify the persisted checkpoint stamps version=1.
	okStage := filepath.Join(dir, "staging")
	if err := os.MkdirAll(okStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		raw, _ := json.Marshal(okStage)
		_, err := tx.ExecContext(ctx,
			"UPDATE settings SET value_json = ? WHERE namespace = 'general' AND key = 'staging_dir'",
			string(raw),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.globalPaused = true
	eng.mu.Unlock()
	extID, err := eng.Submit(ctx, cred, "Sample.Release.1080p", sampleNZB)
	if err != nil {
		t.Fatalf("Submit to writable staging: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(okStage, ".vibarr-usenet", extID+".json"))
	if err != nil {
		t.Fatalf("read persisted checkpoint: %v", err)
	}
	var snap persistedNativeJob
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal checkpoint: %v", err)
	}
	if snap.Version != nativeJobStateVersion {
		t.Fatalf("checkpoint version = %d, want %d", snap.Version, nativeJobStateVersion)
	}
}
