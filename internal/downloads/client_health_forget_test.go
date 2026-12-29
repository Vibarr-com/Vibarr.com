package downloads

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// A removed client must not stay in the in-memory failure list: its id is never used again, so
// nothing else would ever take the entry out.
func TestDeletingAClientForgetsItsRecentFailure(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(dbm)
	t.Cleanup(func() {
		svc.Close()
		_ = dbm.Close()
	})
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for i := 0; i < 20; i++ {
		var id int64
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx,
				"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Provider', 'vibarr_usenet', 'nntps://a.example.invalid:563', '', 'k', 'vibarr', 1, ?, ?) RETURNING id",
				now, now).Scan(&id)
		}); err != nil {
			t.Fatal(err)
		}
		svc.noteClientFailure(clientCreds{ID: id, Name: "Provider", Kind: ClientKindVibarrUsenet}, errors.New("connection refused"))
		if err := svc.DeleteClient(ctx, id); err != nil {
			t.Fatal(err)
		}
	}

	svc.health.mu.Lock()
	left, leftWhy := len(svc.health.downUntil), len(svc.health.downWhy)
	svc.health.mu.Unlock()
	if left != 0 || leftWhy != 0 {
		t.Fatalf("failure list still holds %d/%d entries for clients that no longer exist", left, leftWhy)
	}
}
