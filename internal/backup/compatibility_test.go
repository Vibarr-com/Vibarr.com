package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/db"
)

const futureVaultEnvelope = "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func encryptSnapshotBytes(t *testing.T, snapPath, vaultKey string) []byte {
	t.Helper()
	var buf bytes.Buffer
	manifest := backup.Manifest{AppVersion: "test", Source: "vibarr", VaultKey: vaultKey}
	if err := backup.EncryptSnapshot(&buf, snapPath, vaultTestPass, vaultTestKDF, manifest); err != nil {
		t.Fatalf("encrypt snapshot: %v", err)
	}
	return buf.Bytes()
}

func execSnapshotSQL(t *testing.T, snapPath, query string, args ...any) {
	t.Helper()
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(snapPath, false))
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("exec snapshot %q: %v", query, err)
	}
}

func TestVerifyAndRestoreRejectNewerSchemaWithoutTouchingLiveDB(t *testing.T) {
	ctx := context.Background()
	src, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, src, "future-owner", src.EncryptSecret("indexers.api_key", vaultTestSecret))

	snapDir := t.TempDir()
	snapName, _, err := src.CreateVerifiedBackup(ctx, snapDir, "export")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	snapPath := filepath.Join(snapDir, snapName)
	execSnapshotSQL(t, snapPath, fmt.Sprintf("PRAGMA user_version = %d", db.MainSchemaVersion+1))

	archive := encryptSnapshotBytes(t, snapPath, src.ExportVaultKeyForBackup())

	// Dry-run VerifyArchive must reject a newer schema version before the user tries to restore.
	_, err = backup.VerifyArchive(ctx, bytes.NewReader(archive), t.TempDir(), vaultTestPass)
	if !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("VerifyArchive(newer schema) error = %v, want db.ErrDatabaseNewer", err)
	}
	if got := backup.ErrorCode(err); got != "database_newer" {
		t.Fatalf("ErrorCode(ErrDatabaseNewer) = %q, want database_newer", got)
	}

	// RestoreArchive must reject before pausing workers, writing pre-restore backups, or touching live sessions.
	target, targetDir := openVaultHost(t)
	seedOwnerAndIndexer(t, target, "live-owner", target.EncryptSecret("indexers.api_key", "LIVE_SECRET"))
	if err := target.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		var uid int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'live-owner'").Scan(&uid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES ('live-sess-hash', ?, '2099-01-01T00:00:00Z', ?)",
			uid, ts); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO user_invites (code_hash, code_prefix, role, weekly_quota, auto_approve, max_rating, created_by, expires_at, created_at) VALUES ('live-invite-hash', 'VBR1', 'member', 5, 0, 'PG', ?, 4102444800, ?)",
			uid, ts)
		return err
	}); err != nil {
		t.Fatalf("seed live session/invite: %v", err)
	}

	backupsDir := filepath.Join(targetDir, "backups")
	paused := false
	_, err = backup.RestoreArchive(ctx, target, bytes.NewReader(archive), backupsDir, vaultTestPass,
		func() { paused = true }, func() {})
	if !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("RestoreArchive(newer schema) error = %v, want db.ErrDatabaseNewer", err)
	}
	if paused {
		t.Fatal("RestoreArchive paused background workers for an incompatible future-schema backup")
	}

	if entries, rerr := os.ReadDir(backupsDir); rerr == nil {
		for _, ent := range entries {
			if strings.Contains(ent.Name(), "pre_restore") {
				t.Fatalf("unexpected pre_restore backup written for rejected archive: %s", ent.Name())
			}
		}
	}

	var sessions, activeInvites int
	if err := target.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if err := target.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_invites WHERE revoked = 0").Scan(&activeInvites); err != nil {
		t.Fatalf("count invites: %v", err)
	}
	if sessions != 1 || activeInvites != 1 {
		t.Fatalf("live state disturbed after rejected restore: sessions=%d activeInvites=%d, want 1 and 1", sessions, activeInvites)
	}
}

func TestVerifyAndRestoreRejectFutureVaultCipherVersion(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		mutate func(t *testing.T, snapPath string)
	}{
		{
			name: "future vault_key_check",
			mutate: func(t *testing.T, snapPath string) {
				execSnapshotSQL(t, snapPath,
					"INSERT INTO schema_meta (key, value) VALUES ('vault_key_check', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
					futureVaultEnvelope)
			},
		},
		{
			name: "future column secret alongside v1 vault_key_check",
			mutate: func(t *testing.T, snapPath string) {
				execSnapshotSQL(t, snapPath, "UPDATE indexers SET api_key = ?", futureVaultEnvelope)
			},
		},
		{
			name: "future setting secret alongside v1 column secret",
			mutate: func(t *testing.T, snapPath string) {
				execSnapshotSQL(t, snapPath,
					`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('email', 'password', ?, '2026-01-01T00:00:00Z')
					 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
					`"`+futureVaultEnvelope+`"`)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, _ := openVaultHost(t)
			seedOwnerAndIndexer(t, src, "owner", src.EncryptSecret("indexers.api_key", vaultTestSecret))

			snapDir := t.TempDir()
			snapName, _, err := src.CreateVerifiedBackup(ctx, snapDir, "export")
			if err != nil {
				t.Fatalf("CreateVerifiedBackup: %v", err)
			}
			snapPath := filepath.Join(snapDir, snapName)
			tc.mutate(t, snapPath)

			archive := encryptSnapshotBytes(t, snapPath, src.ExportVaultKeyForBackup())

			_, err = backup.VerifyArchive(ctx, bytes.NewReader(archive), t.TempDir(), vaultTestPass)
			if !errors.Is(err, db.ErrUnsupportedVaultVersion) {
				t.Fatalf("VerifyArchive error = %v, want db.ErrUnsupportedVaultVersion", err)
			}
			if got := backup.ErrorCode(err); got != "unsupported_vault_version" {
				t.Fatalf("ErrorCode = %q, want unsupported_vault_version", got)
			}

			target, targetDir := openVaultHost(t)
			seedOwnerAndIndexer(t, target, "live-owner", target.EncryptSecret("indexers.api_key", "LIVE_SECRET"))
			paused := false
			_, err = backup.RestoreArchive(ctx, target, bytes.NewReader(archive), filepath.Join(targetDir, "backups"), vaultTestPass,
				func() { paused = true }, func() {})
			if !errors.Is(err, db.ErrUnsupportedVaultVersion) {
				t.Fatalf("RestoreArchive error = %v, want db.ErrUnsupportedVaultVersion", err)
			}
			if paused {
				t.Fatal("RestoreArchive paused background workers for an unsupported future vault backup")
			}
		})
	}
}

func TestRekeySnapshotSecretsRejectsFutureVaultCipherWithoutClobbering(t *testing.T) {
	ctx := context.Background()
	src, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, src, "owner", src.EncryptSecret("indexers.api_key", vaultTestSecret))

	target, _ := openVaultHost(t)

	// Case 1: future v2: envelope in vault_key_check must fail and preserve vault_key_check untouched.
	snapDir1 := t.TempDir()
	snapName1, _, err := src.CreateVerifiedBackup(ctx, snapDir1, "export")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	snapPath1 := filepath.Join(snapDir1, snapName1)
	execSnapshotSQL(t, snapPath1,
		"INSERT INTO schema_meta (key, value) VALUES ('vault_key_check', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		futureVaultEnvelope)

	if _, err := target.RekeySnapshotSecrets(ctx, snapPath1, src.ExportVaultKeyForBackup()); !errors.Is(err, db.ErrUnsupportedVaultVersion) {
		t.Fatalf("RekeySnapshotSecrets(future vault_key_check) = %v, want ErrUnsupportedVaultVersion", err)
	}
	conn1, err := sql.Open("sqlite", db.SQLiteFileURI(snapPath1, true))
	if err != nil {
		t.Fatalf("reopen snap1: %v", err)
	}
	defer conn1.Close()
	var gotCheck string
	if err := conn1.QueryRow("SELECT value FROM schema_meta WHERE key = 'vault_key_check'").Scan(&gotCheck); err != nil {
		t.Fatalf("read vault_key_check: %v", err)
	}
	if gotCheck != futureVaultEnvelope {
		t.Fatalf("vault_key_check clobbered: got %q, want %q", gotCheck, futureVaultEnvelope)
	}

	// Case 2: future v2: envelope in indexers.api_key must also fail and not rewrite vault_key_check.
	snapDir2 := t.TempDir()
	snapName2, _, err := src.CreateVerifiedBackup(ctx, snapDir2, "export")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	snapPath2 := filepath.Join(snapDir2, snapName2)
	execSnapshotSQL(t, snapPath2, "UPDATE indexers SET api_key = ?", futureVaultEnvelope)

	if _, err := target.RekeySnapshotSecrets(ctx, snapPath2, src.ExportVaultKeyForBackup()); !errors.Is(err, db.ErrUnsupportedVaultVersion) {
		t.Fatalf("RekeySnapshotSecrets(future column secret) = %v, want ErrUnsupportedVaultVersion", err)
	}
}
