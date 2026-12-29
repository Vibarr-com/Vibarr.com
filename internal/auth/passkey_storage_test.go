package auth

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
	"github.com/vibarr/vibarr/internal/db"
)

func TestPasskeysSurviveBackupAndRestore(t *testing.T) {
	f := newPasskeyFixture(t)
	kept, addedLater := pt.New(t, pt.ES256), pt.New(t, pt.EdDSA)
	kept.SignCount = 5
	f.mustRegister(f.member, kept, "Kept")

	backups := t.TempDir()
	name, _, err := f.dbm.CreateVerifiedBackup(f.ctx, backups, "manual")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}

	// After the backup: one passkey is added, the backed-up one is used and then removed.
	f.mustRegister(f.member, addedLater, "Added later")
	kept.SignCount = 9
	if _, err := f.signIn(kept, testPasskeyRP); err != nil {
		t.Fatalf("sign-in before restore: %v", err)
	}
	list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID)
	for _, pk := range list {
		if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, pk.ID); err != nil {
			t.Fatalf("DeletePasskey: %v", err)
		}
	}

	if err := f.dbm.RestoreMain(f.ctx, filepath.Join(backups, name)); err != nil {
		t.Fatalf("RestoreMain: %v", err)
	}
	list, err = f.svc.ListPasskeys(f.ctx, f.member.ID)
	if err != nil || len(list) != 1 || list[0].Name != "Kept" || list[0].Origin != testPasskeyOrigin || list[0].LastUsedAt != "" {
		t.Fatalf("after restore list = %+v err=%v, want only the backed-up passkey as it was", list, err)
	}
	if _, err := f.signIn(addedLater, testPasskeyRP); !errors.Is(err, errPasskeyUnknown) {
		t.Fatalf("passkey added after the backup still signs in: %v", err)
	}
	kept.SignCount = 6
	login, err := f.signIn(kept, testPasskeyRP)
	if err != nil || login.User.Username != "alice" {
		t.Fatalf("restored passkey sign-in: %v", err)
	}
}

func TestPasskeyTablesAreAddedToAnOlderDatabaseWithoutTouchingItsAccounts(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	older, err := sql.Open("sqlite", mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := older.Exec(`
		CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'member',
			totp_secret TEXT,
			totp_enabled INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		);
		CREATE TABLE sessions (
			token_hash TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL
		);
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (4, 'longtime', '$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy', 'owner', '2025-01-01T00:00:00Z');
		PRAGMA user_version = 1;
	`); err != nil {
		t.Fatalf("seed older database: %v", err)
	}
	_ = older.Close()

	for pass := 1; pass <= 2; pass++ {
		dbm, err := db.Open(mainPath, actPath)
		if err != nil {
			t.Fatalf("open %d of the older database: %v", pass, err)
		}
		var tables, users, version int
		_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('passkeys', 'passkey_users')").Scan(&tables)
		_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM users WHERE id = 4 AND username = 'longtime' AND role = 'owner'").Scan(&users)
		_ = dbm.Main.QueryRow("PRAGMA user_version").Scan(&version)
		if tables != 2 || users != 1 || version != db.MainSchemaVersion {
			t.Fatalf("open %d: passkey tables=%d, account rows=%d, schema version=%d", pass, tables, users, version)
		}

		f := &passkeyFixture{t: t, ctx: t.Context(), svc: NewService(dbm, 168), dbm: dbm, tokens: map[int64]string{}}
		longtime := &User{ID: 4, Username: "longtime", Role: "owner", AuthMethod: "session"}
		a := pt.New(t, pt.ES256)
		f.mustRegister(longtime, a, "After upgrade")
		if login, err := f.signIn(a, testPasskeyRP); err != nil || login.User.ID != 4 {
			t.Fatalf("open %d: passkey sign-in on the upgraded database: %v", pass, err)
		}
		if list, _ := f.svc.ListPasskeys(f.ctx, 4); len(list) != pass {
			t.Fatalf("open %d: %d passkeys stored, want %d (earlier ones must survive a reopen)", pass, len(list), pass)
		}
		if err := dbm.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResetAllDataRemovesPasskeys(t *testing.T) {
	f := newPasskeyFixture(t)
	f.mustRegister(f.member, pt.New(t, pt.ES256), "Key")
	if err := f.dbm.ResetAllData(f.ctx); err != nil {
		t.Fatalf("ResetAllData: %v", err)
	}
	var passkeys, handles int
	_ = f.dbm.Main.QueryRow("SELECT (SELECT COUNT(*) FROM passkeys), (SELECT COUNT(*) FROM passkey_users)").Scan(&passkeys, &handles)
	if passkeys != 0 || handles != 0 {
		t.Fatalf("after a full reset %d passkeys and %d handles remain", passkeys, handles)
	}
}
