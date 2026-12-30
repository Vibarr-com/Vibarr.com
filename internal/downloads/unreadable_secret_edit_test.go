package downloads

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

func TestRenamingDownloadClientKeepsStoredSecretTheVaultCannotRead(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm)
	orphan := foreignCiphertext(t, "download_clients.secret", "secret-from-another-install")
	res, err := dbm.Main.ExecContext(ctx, `INSERT INTO download_clients (name, kind, base_url, secret, created_at, updated_at) VALUES ('c', 'vibarr_usenet', 'nntps://news.example.invalid:563', ?, 't', 't')`, orphan)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()

	name := "renamed"
	if _, err := svc.PatchClient(ctx, id, PatchClientInput{Name: &name}); err != nil {
		t.Fatalf("PatchClient: %v", err)
	}
	var stored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT secret FROM download_clients WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != orphan {
		t.Fatalf("renaming destroyed the stored secret: %q", stored)
	}

	newSecret := "freshly-entered-secret"
	if _, err := svc.PatchClient(ctx, id, PatchClientInput{Secret: &newSecret}); err != nil {
		t.Fatalf("PatchClient with new secret: %v", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT secret FROM download_clients WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := dbm.MustDecryptSecret("download_clients.secret", stored); got != newSecret {
		t.Fatalf("re-entered secret not saved: %q", got)
	}
}
