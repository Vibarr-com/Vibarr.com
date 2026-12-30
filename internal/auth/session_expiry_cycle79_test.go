package auth

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestVerifySessionParsesExpiryAndFailsClosedOnCorruptTimestamp(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm, 72)
	ctx := context.Background()
	u, err := svc.CreateOwner(ctx, "owner", "Str0ng!Pass#2026")
	if err != nil {
		t.Fatal(err)
	}

	// Valid future session written with short RFC3339 (no fractional seconds) must verify cleanly.
	tokValid, err := svc.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	shortFuture := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second).Format(time.RFC3339)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE sessions SET expires_at = ? WHERE token_hash = ?", shortFuture, sha256Hex(tokValid))
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifySession(ctx, tokValid); err != nil {
		t.Fatalf("expected valid RFC3339 session to verify, got %v", err)
	}

	// Corrupt non-timestamp string (previously evaluated > nowStr in ASCII!) must FAIL CLOSED and revoke session.
	tokCorrupt, err := svc.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE sessions SET expires_at = 'zzzz-not-a-timestamp' WHERE token_hash = ?", sha256Hex(tokCorrupt))
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifySession(ctx, tokCorrupt); err == nil {
		t.Fatal("expected corrupt expires_at session to fail closed, but it verified")
	}
}
