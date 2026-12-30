package downloads_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// Downloads handed to an external client that Vibarr no longer talks to must not stay active for
// ever: nothing polls that client, so their movie would stay "grabbed" and never be searched again.
func TestDownloadsOfUnsupportedClientsAreSettledOnStart(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour).UTC().Format(time.RFC3339Nano)
	var movieID, slotID, sabID, builtinID int64
	mustScan := func(q string, dest *int64, args ...any) {
		t.Helper()
		if err := dbm.Main.QueryRow(q, args...).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	mustScan("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Charade', 1963, ?, ?) RETURNING id", &movieID, old, old)
	mustScan("INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'HD', 'grabbed', ?, ?) RETURNING id", &slotID, movieID, old, old)
	mustScan("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', '', '', 'vibarr', 1, ?, ?) RETURNING id", &sabID, old, old)
	mustScan("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Provider', 'vibarr_usenet', 'nntps://news.example.invalid:563', '', '', 'vibarr', 1, ?, ?) RETURNING id", &builtinID, old, old)

	var stuckID, doneID, builtinDL int64
	mustScan("INSERT INTO downloads (title_id, slot_id, client_id, client_name, release_title, protocol, external_id, dispatched, state, created_at, updated_at) VALUES (?, ?, ?, 'Home SAB', 'Charade.1963.1080p.BluRay', 'usenet', 'SABnzbd_nzo_1', 1, 'downloading', ?, ?) RETURNING id", &stuckID, movieID, slotID, sabID, old, old)
	mustScan("INSERT INTO downloads (client_id, client_name, release_title, protocol, external_id, dispatched, state, created_at, updated_at) VALUES (?, 'Home SAB', 'Other.2001.1080p', 'usenet', 'SABnzbd_nzo_2', 1, 'imported', ?, ?) RETURNING id", &doneID, sabID, old, old)
	mustScan("INSERT INTO downloads (client_id, client_name, release_title, protocol, external_id, dispatched, state, created_at, updated_at) VALUES (?, 'Provider', 'Builtin.2002.1080p', 'usenet', 'vibarr_nzb_aa', 1, 'downloading', ?, ?) RETURNING id", &builtinDL, builtinID, old, old)
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	dbm, err = db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := downloads.NewService(dbm)

	state, lastErr := downloadState(t, dbm, stuckID)
	if state != "failed" || !strings.Contains(lastErr, "Home SAB") || !strings.Contains(lastErr, "Manual Import") {
		t.Fatalf("download of a removed client kind after start = %q %q, want failed with a note naming the client and Manual Import", state, lastErr)
	}
	var slotStatus string
	if err := dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", slotID).Scan(&slotStatus); err != nil {
		t.Fatal(err)
	}
	if slotStatus != "missing" {
		t.Fatalf("slot status = %q, want missing so it is searched again", slotStatus)
	}
	var blocked int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM release_blocklist").Scan(&blocked)
	if blocked != 0 {
		t.Fatalf("the release was blocklisted although nothing was wrong with it")
	}
	if state, _ := downloadState(t, dbm, doneID); state != "imported" {
		t.Fatalf("a finished download changed state: %q", state)
	}
	if state, _ := downloadState(t, dbm, builtinDL); state != "downloading" {
		t.Fatalf("a built-in download changed state: %q", state)
	}

	clients, err := svc.ListClients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if c.ID == sabID && c.Enabled {
			t.Fatalf("a client Vibarr cannot use is still listed as switched on")
		}
		if c.ID == builtinID && !c.Enabled {
			t.Fatalf("the built-in client was switched off")
		}
	}
}
