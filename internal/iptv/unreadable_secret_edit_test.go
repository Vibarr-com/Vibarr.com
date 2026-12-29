package iptv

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

func TestRenamingPlaylistKeepsStoredURLTheVaultCannotRead(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm, t.TempDir())
	orphan := foreignCiphertext(t, "iptv.source_url", "https://tv.example.invalid/get.php?password=from-another-install")
	res, err := dbm.Main.ExecContext(ctx, `INSERT INTO iptv_playlists (name, source_type, url, created_at, updated_at) VALUES ('list', 'url', ?, 't', 't')`, orphan)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()

	name := "renamed"
	if _, err := svc.UpdatePlaylist(ctx, id, SourcePatch{Name: &name}); err != nil {
		t.Fatalf("UpdatePlaylist: %v", err)
	}
	var stored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT url FROM iptv_playlists WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != orphan {
		t.Fatalf("renaming destroyed the stored URL: %q", stored)
	}

	newURL := "https://tv.example.invalid/get.php?password=freshly-entered"
	if _, err := svc.UpdatePlaylist(ctx, id, SourcePatch{URL: &newURL}); err != nil {
		t.Fatalf("UpdatePlaylist with new URL: %v", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT url FROM iptv_playlists WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := dbm.MustDecryptSecret("iptv.source_url", stored); got != newURL {
		t.Fatalf("re-entered URL not saved: %q", got)
	}

	content := "#EXTM3U\n#EXTINF:-1,One\nhttps://tv.example.invalid/one.ts\n"
	if _, err := svc.UpdatePlaylist(ctx, id, SourcePatch{Content: &content, Filename: "list.m3u"}); err != nil {
		t.Fatalf("UpdatePlaylist with upload: %v", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT url FROM iptv_playlists WHERE id = ?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "" {
		t.Fatalf("switching to an uploaded file must still clear the URL, got %q", stored)
	}
}
