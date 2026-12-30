package hunt

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// addHeldProvider adds a built-in Usenet provider. The engine is held, so grabbed jobs stay queued
// without contacting the provider.
func addHeldProvider(t *testing.T, dl *downloads.Service, name string) downloads.ClientConfig {
	t.Helper()
	ctx := context.Background()
	dl.SetNativeStagingDir(t.TempDir())
	c, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: name, Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563",
		Username: "user", Secret: "provider-secret", Category: "vibarr",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}
	if _, err := dl.ControlBulk(ctx, c.ID, "pause_all"); err != nil {
		t.Fatalf("hold the built-in Usenet engine: %v", err)
	}
	t.Cleanup(dl.Close)
	return c
}

// breakStaging makes every built-in Usenet provider turn a download down: the Staging folder
// cannot be created.
func breakStaging(t *testing.T, dl *downloads.Service) {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dl.SetNativeStagingDir(filepath.Join(blocker, "staging"))
}

// addTorrentClientRow registers the built-in torrent downloader without starting its engine.
func addTorrentClientRow(t *testing.T, dbm *db.Manager) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec(
		"INSERT INTO download_clients (name, kind, base_url, category, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', 'vibarr', 1, ?, ?)",
		now, now); err != nil {
		t.Fatalf("add torrent client: %v", err)
	}
}

// queuedDownloads counts the downloads handed to a downloader.
func queuedDownloads(t *testing.T, dbm *db.Manager) int {
	t.Helper()
	var n int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM downloads WHERE dispatched = 1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
