package db_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestActivityDatabaseSchemaVersionAndDowngradeGuard(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()

	if got := userVersion(t, actPath); got != db.ActivitySchemaVersion {
		t.Fatalf("activity user_version = %d, want %d", got, db.ActivitySchemaVersion)
	}

	// Simulate an activity.db written by a future Vibarr build.
	setUserVersion(t, actPath, 99)
	before, err := os.ReadFile(actPath)
	if err != nil {
		t.Fatal(err)
	}

	// Direct Open still refuses a newer activity.db without modifying it.
	if m, err := db.Open(mainPath, actPath); err == nil {
		_ = m.Close()
		t.Fatal("db.Open opened an activity database stamped with a newer schema version")
	} else if !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("db.Open got %v, want ErrDatabaseNewer", err)
	}
	afterOpen, err := os.ReadFile(actPath)
	if err != nil || !bytes.Equal(before, afterOpen) {
		t.Fatal("db.Open modified a newer activity database")
	}

	// OpenWithRecovery treats a newer activity.db as non-fatal on downgrade: quarantines and recreates it.
	dbm, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery should quarantine and recreate a newer activity.db: %v", err)
	}
	_ = dbm.Close()
	if !rep.ActivityRecovered || rep.ActivityQuarant == "" {
		t.Fatalf("expected ActivityRecovered=true with quarantine path, got %+v", rep)
	}
	qBytes, err := os.ReadFile(rep.ActivityQuarant)
	if err != nil {
		t.Fatalf("quarantined activity.db missing at %s: %v", rep.ActivityQuarant, err)
	}
	if !bytes.Equal(before, qBytes) {
		t.Fatal("quarantined activity.db bytes differ from original")
	}
	if got := userVersion(t, actPath); got != db.ActivitySchemaVersion {
		t.Fatalf("recreated activity user_version = %d, want %d", got, db.ActivitySchemaVersion)
	}
}

func TestMaintainBoundsNetworkLedgerGrowth(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	oldTS := now.Add(-400 * 24 * time.Hour).Format(time.RFC3339Nano)
	freshTS := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)

	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 5; i++ {
			if _, e := tx.ExecContext(ctx,
				"INSERT INTO network_ledger (host, purpose, request_count, last_contacted_at) VALUES (?, 'iptv', 1, ?)",
				fmt.Sprintf("stale-%d.example.invalid", i), oldTS,
			); e != nil {
				return e
			}
		}
		for i := 0; i < 3; i++ {
			if _, e := tx.ExecContext(ctx,
				"INSERT INTO network_ledger (host, purpose, request_count, last_contacted_at) VALUES (?, 'metadata', 4, ?)",
				fmt.Sprintf("active-%d.example.invalid", i), freshTS,
			); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	rep := dbm.Maintain(ctx, now)
	if rep.OldNetworkLedgerPruned != 5 {
		t.Fatalf("OldNetworkLedgerPruned = %d, want 5", rep.OldNetworkLedgerPruned)
	}
	var remaining int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM network_ledger").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 3 {
		t.Fatalf("remaining network_ledger rows = %d, want 3", remaining)
	}
}

func TestLegacyEarlySchemaUpgradesPreservingAllDataAndSecrets(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	// Construct an early-release schema (user_version = 0) omitting every column added by later migrations.
	legacy, err := sql.Open("sqlite", db.SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := `
CREATE TABLE users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT UNIQUE NOT NULL,
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	totp_secret TEXT,
	totp_enabled INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE TABLE settings (
	namespace TEXT NOT NULL,
	key TEXT NOT NULL,
	value_json TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (namespace, key)
);
CREATE TABLE titles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	media_type TEXT NOT NULL DEFAULT 'movie',
	tmdb_id INTEGER,
	tvdb_id INTEGER,
	anidb_id INTEGER,
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	overview TEXT NOT NULL DEFAULT '',
	poster_url TEXT NOT NULL DEFAULT '',
	monitored INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE slots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL,
	label TEXT NOT NULL,
	profile TEXT NOT NULL DEFAULT '1080p-direct',
	edition TEXT NOT NULL DEFAULT 'Standard',
	status TEXT NOT NULL DEFAULT 'missing',
	file_path TEXT NOT NULL DEFAULT '',
	file_size_bytes INTEGER NOT NULL DEFAULT 0,
	measured_quality TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE episodes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL,
	season_number INTEGER NOT NULL DEFAULT 1,
	episode_number INTEGER NOT NULL DEFAULT 1,
	name TEXT NOT NULL DEFAULT '',
	air_date TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'missing',
	file_path TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE indexers (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	protocol TEXT NOT NULL DEFAULT 'newznab',
	base_url TEXT NOT NULL,
	api_key TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE downloads (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER,
	slot_id INTEGER,
	client_id INTEGER,
	release_title TEXT NOT NULL,
	protocol TEXT NOT NULL DEFAULT 'usenet',
	external_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'grabbed',
	progress_pct REAL NOT NULL DEFAULT 0,
	staging_path TEXT NOT NULL DEFAULT '',
	final_path TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE download_clients (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	base_url TEXT NOT NULL,
	username TEXT NOT NULL DEFAULT '',
	secret TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT 'vibarr',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE requests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	requested_by TEXT NOT NULL,
	media_type TEXT NOT NULL DEFAULT 'movie',
	tmdb_id INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	notes TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE webhooks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'generic',
	url TEXT NOT NULL,
	events_csv TEXT NOT NULL DEFAULT '*',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash-placeholder', 'owner', '2025-01-01T00:00:00Z');
INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'legacy_unknown_key', '"keep-me"', '2025-01-01T00:00:00Z');
INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 329865, 'Arrival', 2016, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO slots (title_id, label, profile, status, created_at, updated_at) VALUES (1, '1080p', '1080p-direct', 'available', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 87108, 'Chernobyl', 2019, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (2, 1, 1, '1:23:45', 'available', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('OldIdx', 'newznab', 'https://idx.example.invalid', 'legacy-plain-api-key', 1, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO downloads (title_id, slot_id, release_title, state, created_at, updated_at) VALUES (1, 1, 'Arrival.2016.1080p.WEB-DL', 'imported', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO requests (requested_by, media_type, tmdb_id, title, year, status, created_at, updated_at) VALUES ('owner', 'movie', 329865, 'Arrival', 2016, 'fulfilled', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
`
	if _, err := legacy.Exec(legacyDDL); err != nil {
		_ = legacy.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = legacy.Close()

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery on legacy DB failed: %v", err)
	}
	defer dbm.Close()

	// Pre-upgrade snapshot must exist.
	if snaps := snapshotsIn(t, backupsDir, "vibarr_preupgrade_"); len(snaps) != 1 {
		t.Fatalf("expected 1 pre-upgrade snapshot, got %v", snaps)
	}

	// Verify all rows survived AND plaintext secret was sealed in the vault.
	ctx := context.Background()
	var userCount, titleCount, slotCount, epCount int
	var legacySetting, rawAPIKey string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username = 'owner'").Scan(&userCount); err != nil || userCount != 1 {
		t.Fatalf("owner user lost after upgrade: count=%d err=%v", userCount, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles").Scan(&titleCount); err != nil || titleCount != 2 {
		t.Fatalf("titles lost after upgrade: count=%d err=%v", titleCount, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE status = 'available'").Scan(&slotCount); err != nil || slotCount != 1 {
		t.Fatalf("slots lost after upgrade: count=%d err=%v", slotCount, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE name = '1:23:45'").Scan(&epCount); err != nil || epCount != 1 {
		t.Fatalf("episodes lost after upgrade: count=%d err=%v", epCount, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'legacy_unknown_key'").Scan(&legacySetting); err != nil || legacySetting != `"keep-me"` {
		t.Fatalf("unknown setting lost after upgrade: val=%q err=%v", legacySetting, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE name = 'OldIdx'").Scan(&rawAPIKey); err != nil {
		t.Fatalf("read migrated indexer key: %v", err)
	}
	if !strings.HasPrefix(rawAPIKey, "v1:") {
		t.Fatalf("expected legacy plaintext api_key sealed in vault, got %q", rawAPIKey)
	}
	if plain := dbm.MustDecryptSecret("indexers.api_key", rawAPIKey); plain != "legacy-plain-api-key" {
		t.Fatalf("decrypted migrated api_key = %q, want legacy-plain-api-key", plain)
	}
}

func TestFrozenHistoricalCredentialInstallationUpgradesAndDecryptsAllSecrets(t *testing.T) {
	fixtureDir := filepath.Join("testdata", "legacy_v0219_creds")
	rawDB, err := os.ReadFile(filepath.Join(fixtureDir, "vibarr.db"))
	if err != nil {
		t.Fatalf("read frozen v0.0.219 db: %v", err)
	}
	const wantFixtureSHA256 = "6d6a8cd787729721a3b0fa1111f3fab102fd0c54d713d4654361d2d6a707da52"
	sum := sha256.Sum256(rawDB)
	if got := hex.EncodeToString(sum[:]); got != wantFixtureSHA256 {
		t.Fatalf("frozen v0.0.219 fixture SHA-256 = %s, want %s", got, wantFixtureSHA256)
	}
	rawKey, err := os.ReadFile(filepath.Join(fixtureDir, "vault.key.hex"))
	if err != nil {
		t.Fatalf("read frozen v0.0.219 key: %v", err)
	}
	rawExpected, err := os.ReadFile(filepath.Join(fixtureDir, "expected_secrets.json"))
	if err != nil {
		t.Fatalf("read expected_secrets.json: %v", err)
	}
	var expected map[string]string
	if err := json.Unmarshal(rawExpected, &expected); err != nil {
		t.Fatalf("parse expected_secrets.json: %v", err)
	}

	workDir := t.TempDir()
	mainPath := filepath.Join(workDir, "vibarr.db")
	actPath := filepath.Join(workDir, "activity.db")
	backupsDir := filepath.Join(workDir, "backups")
	if err := os.WriteFile(mainPath, rawDB, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".vibarr.key"), rawKey, 0o600); err != nil {
		t.Fatal(err)
	}

	// Confirm the frozen v0.0.219 fixture starts on its historical pre-ledger schema (user_version == 2).
	if v := userVersion(t, mainPath); v != 2 || v >= db.MainSchemaVersion {
		t.Fatalf("frozen v0.0.219 fixture user_version = %d, want 2 (< current %d)", v, db.MainSchemaVersion)
	}

	ctx := context.Background()
	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery on frozen v0.0.219 installation: %v", err)
	}
	checkAll := func(m *db.Manager, stage string) {
		t.Helper()
		var gotTitle, encIdx, encClient, encTOTP, encHook, tmdbRaw, wrappedDEK string
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT title FROM titles WHERE tmdb_id = 219001").Scan(&gotTitle); err != nil || gotTitle != "Frozen V0219 Movie" {
			t.Fatalf("%s: title = %q (err=%v)", stage, gotTitle, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = 'vault_wrapped_dek'").Scan(&wrappedDEK); err != nil || !strings.HasPrefix(wrappedDEK, "kw1:") {
			t.Fatalf("%s: expected kw1 wrapped DEK after upgrade, got %q (err=%v)", stage, wrappedDEK, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE name = 'Legacy Indexer'").Scan(&encIdx); err != nil {
			t.Fatalf("%s: read indexer: %v", stage, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT secret FROM download_clients WHERE name = 'Legacy Client'").Scan(&encClient); err != nil {
			t.Fatalf("%s: read download_client: %v", stage, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT totp_secret FROM users WHERE username = 'legacyowner'").Scan(&encTOTP); err != nil {
			t.Fatalf("%s: read user totp: %v", stage, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT url FROM webhooks WHERE name = 'Legacy Hook'").Scan(&encHook); err != nil {
			t.Fatalf("%s: read webhook: %v", stage, err)
		}
		if err := m.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'metadata' AND key = 'tmdb_api_key'").Scan(&tmdbRaw); err != nil {
			t.Fatalf("%s: read tmdb_api_key: %v", stage, err)
		}
		var encTMDB string
		if err := json.Unmarshal([]byte(tmdbRaw), &encTMDB); err != nil {
			t.Fatalf("%s: decode tmdb_api_key json: %v", stage, err)
		}
		checks := []struct {
			name, aad, enc, want string
		}{
			{"indexer_api_key", "indexers.api_key", encIdx, expected["indexer_api_key"]},
			{"download_client_secret", "download_clients.secret", encClient, expected["download_client_secret"]},
			{"owner_totp_secret", "users.totp_secret", encTOTP, expected["owner_totp_secret"]},
			{"webhook_url", "webhooks.url", encHook, expected["webhook_url"]},
			{"tmdb_api_key", "metadata.tmdb_api_key", encTMDB, expected["tmdb_api_key"]},
		}
		for _, c := range checks {
			if !strings.HasPrefix(c.enc, "v1:") {
				t.Fatalf("%s: %s is not sealed: %q", stage, c.name, c.enc)
			}
			plain, derr := m.DecryptSecret(c.aad, c.enc)
			if derr != nil || plain != c.want {
				t.Fatalf("%s: decrypt %s = %q (err=%v), want %q", stage, c.name, plain, derr, c.want)
			}
		}
	}

	checkAll(dbm, "post-upgrade")

	// Rotate the master key on the upgraded installation, close cold, reopen, and verify all 5 secrets.
	var newKEK [32]byte
	if _, err := rand.Read(newKEK[:]); err != nil {
		t.Fatal(err)
	}
	if err := dbm.RotateVaultKey(ctx, newKEK); err != nil {
		t.Fatalf("RotateVaultKey after legacy upgrade: %v", err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatalf("close after rotation: %v", err)
	}
	if v := userVersion(t, mainPath); v != db.MainSchemaVersion {
		t.Fatalf("upgraded user_version = %d, want %d", v, db.MainSchemaVersion)
	}
	reopened, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("cold reopen after legacy upgrade + rotation: %v", err)
	}
	defer reopened.Close()
	checkAll(reopened, "post-rotation-cold-reopen")
}
