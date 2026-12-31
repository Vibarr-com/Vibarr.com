package ondemand

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func openOnDemandTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func seedOnDemandConfigJSON(t *testing.T, dbm *db.Manager, raw string) {
	t.Helper()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, '2026-01-01T00:00:00Z')
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json
		`, SettingsNamespace, SettingsConfigKey, raw)
		return err
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
}

func TestLoadConfigPreservesDefaultsForMissingBooleans(t *testing.T) {
	ctx := context.Background()
	dbm := openOnDemandTestDB(t)

	seedOnDemandConfigJSON(t, dbm, `{"delivery_mode":"ondemand","cache_cap_mb":4096}`)
	got := LoadConfig(ctx, dbm)
	if got.DeliveryMode != DeliveryModeOnDemand || got.CacheCapMB != 4096 {
		t.Fatalf("valid fields not loaded: %+v", got)
	}
	if !got.PrewarmNextEpisode || !got.AutoFailover || !got.AutoPlayBestEnabled() {
		t.Fatalf("missing booleans should default to true, got %+v", got)
	}

	seedOnDemandConfigJSON(t, dbm, `{"delivery_mode":"ondemand","prewarm_next_episode":false,"auto_failover":false}`)
	got = LoadConfig(ctx, dbm)
	if got.PrewarmNextEpisode || got.AutoFailover {
		t.Fatalf("explicit false booleans should be preserved, got %+v", got)
	}
}

func TestLoadConfigNormalizesOnlyInvalidFields(t *testing.T) {
	ctx := context.Background()
	dbm := openOnDemandTestDB(t)

	seedOnDemandConfigJSON(t, dbm, `{
		"delivery_mode": "future_mode",
		"cache_cap_mb": 8192,
		"max_concurrent_streams": 99,
		"prewarm_next_episode": false,
		"auto_failover": false,
		"prefer_protocol": "future_proto",
		"stream_quality": "8k_future"
	}`)

	got := LoadConfig(ctx, dbm)
	def := DefaultConfig()
	if got.DeliveryMode != def.DeliveryMode {
		t.Errorf("delivery_mode = %q, want default %q", got.DeliveryMode, def.DeliveryMode)
	}
	if got.MaxConcurrentStreams != def.MaxConcurrentStreams {
		t.Errorf("max_concurrent_streams = %d, want default %d", got.MaxConcurrentStreams, def.MaxConcurrentStreams)
	}
	if got.PreferProtocol != def.PreferProtocol {
		t.Errorf("prefer_protocol = %q, want default %q", got.PreferProtocol, def.PreferProtocol)
	}
	if got.StreamQuality != def.StreamQuality {
		t.Errorf("stream_quality = %q, want default %q", got.StreamQuality, def.StreamQuality)
	}
	// Valid fields must be preserved rather than discarding the entire row.
	if got.CacheCapMB != 8192 {
		t.Errorf("cache_cap_mb = %d, want 8192", got.CacheCapMB)
	}
	if got.PrewarmNextEpisode || got.AutoFailover {
		t.Errorf("valid false booleans should be preserved, got prewarm=%v failover=%v", got.PrewarmNextEpisode, got.AutoFailover)
	}

	// SaveConfig must remain strict for incoming API updates.
	bad := DefaultConfig()
	bad.DeliveryMode = "future_mode"
	if _, err := SaveConfig(ctx, dbm, bad); err == nil {
		t.Fatal("SaveConfig should still reject invalid delivery_mode")
	}
}
