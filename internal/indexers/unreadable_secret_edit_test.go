package indexers

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// foreignCiphertext seals plain with the vault key of a different install, so the database under
// test holds a credential its own key cannot read.
func foreignCiphertext(t *testing.T, aad, plain string) string {
	t.Helper()
	dir := t.TempDir()
	other, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open second install: %v", err)
	}
	defer other.Close()
	return other.EncryptSecret(aad, plain)
}

func openEditTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func TestRenamingIndexerKeepsStoredKeyTheVaultCannotRead(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm, nil)
	orphan := foreignCiphertext(t, "indexers.api_key", "key-from-another-install")
	res, err := dbm.Main.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, created_at, updated_at) VALUES ('idx', 'newznab', 'https://idx.example.invalid', ?, 't', 't')`, orphan)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()

	name := "renamed"
	if _, err := svc.Patch(ctx, id, PatchIndexerInput{Name: &name}); err != nil {
		t.Fatalf("Patch: %v", err)
	}
	var stored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != orphan {
		t.Fatalf("renaming destroyed the stored key: %q", stored)
	}

	newKey := "freshly-entered-key"
	if _, err := svc.Patch(ctx, id, PatchIndexerInput{APIKey: &newKey}); err != nil {
		t.Fatalf("Patch with new key: %v", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := dbm.MustDecryptSecret("indexers.api_key", stored); got != newKey {
		t.Fatalf("re-entered key not saved: %q", got)
	}
}
