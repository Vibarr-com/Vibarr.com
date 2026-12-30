package decision

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestGetCustomReturnsErrorOnCorruptProfileJSON(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)",
			ProfilesNamespace, "corrupt-profile", "{invalid-json", time.Now().UTC().Format(time.RFC3339Nano),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	st := NewStore(dbm)
	_, ok, err := st.Get(ctx, "corrupt-profile")
	if err == nil || ok {
		t.Fatalf("Get on corrupt JSON = (ok=%v, err=%v), want (false, non-nil error)", ok, err)
	}
}
