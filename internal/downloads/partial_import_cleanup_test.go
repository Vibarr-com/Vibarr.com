package downloads

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestPartialImportPreventsTorrentAndUsenetAutoCleanup(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	ctx := context.Background()
	now := "2026-12-18T00:00:00Z"

	var clientID int64
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		cr, err := tx.ExecContext(ctx, `INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Built-In BT', 'vibarr_torrent', '', 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		clientID, _ = cr.LastInsertId()

		tr, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 1396, 'Show', 2008, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		titleID, _ := tr.LastInsertId()

		// 1. Fully imported download (no leftover files) -> eligible for cleanup
		_, err = tx.ExecContext(ctx, `INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			VALUES (?, ?, 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'Clean.Pack', 'torrent', 'imported', '', ?, ?)`, titleID, clientID, now, now)
		if err != nil {
			return err
		}
		// 2. Partially imported torrent (leftover unmatched episodes) -> MUST NOT be cleaned up
		_, err = tx.ExecContext(ctx, `INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			VALUES (?, ?, 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'Partial.Pack', 'torrent', 'imported', ?, ?, ?)`, titleID, clientID, PartialImportMarker(2), now, now)
		if err != nil {
			return err
		}
		// 3. Partially imported Usenet release -> MUST NOT be reaped by aged-outcome cleanup
		_, err = tx.ExecContext(ctx, `INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			VALUES (?, ?, 'vibarr_nzb_partial123', 'Partial.Movie.CD1.CD2', 'usenet', 'imported', ?, ?, ?)`, titleID, clientID, PartialImportMarker(1), now, now)
		if err != nil {
			return err
		}
		// 4. Fully imported Usenet release -> eligible for aged-outcome cleanup
		_, err = tx.ExecContext(ctx, `INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			VALUES (?, ?, 'vibarr_nzb_clean456', 'Clean.Movie', 'usenet', 'imported', '', ?, ?)`, titleID, clientID, now, now)
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	if !svc.builtInTorrentFullyImported(ctx, clientID, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Fatalf("expected fully imported torrent to be eligible for cleanup")
	}
	if svc.builtInTorrentFullyImported(ctx, clientID, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb") {
		t.Fatalf("partial-import torrent must NOT be reported as fully imported for auto-deletion")
	}
	if svc.noDownloadAwaitsImport(ctx, "vibarr_nzb_partial123") {
		t.Fatalf("partial-import Usenet download must NOT be eligible for outcome auto-deletion")
	}
	if !svc.noDownloadAwaitsImport(ctx, "vibarr_nzb_clean456") {
		t.Fatalf("cleanly imported Usenet download should be eligible for aged outcome cleanup")
	}
}

func TestNativeUsenetTrimCompletedAndSweepOrphansPreservePartialImport(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(dir, "staging")
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	now := "2026-12-18T00:00:00Z"
	ctx := context.Background()

	var clientID int64
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		cr, err := tx.ExecContext(ctx,
			`INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Built-In Usenet', 'vibarr_usenet', '', 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		clientID, _ = cr.LastInsertId()

		tr, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 1396, 'Show', 2008, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		titleID, _ := tr.LastInsertId()

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			 VALUES (?, ?, 'vibarr_nzb_aaaa1111aaaa', 'Partial.Pack', 'usenet', 'imported', ?, ?, ?)`,
			titleID, clientID, PartialImportMarker(2), now, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, client_id, external_id, release_title, protocol, state, last_error, created_at, updated_at)
			 VALUES (?, ?, 'vibarr_nzb_bbbb2222bbbb', 'Clean.Pack', 'usenet', 'imported', '', ?, ?)`,
			titleID, clientID, now, now)
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	svc := NewService(dbm)
	svc.SetNativeStagingDir(stagingDir)
	e := svc.native

	partialComp := &CompletedDownload{
		ClientID:   clientID,
		Kind:       ClientKindVibarrUsenet,
		ExternalID: "vibarr_nzb_aaaa1111aaaa",
		Name:       "Partial.Pack",
	}
	cleanComp := &CompletedDownload{
		ClientID:   clientID,
		Kind:       ClientKindVibarrUsenet,
		ExternalID: "vibarr_nzb_bbbb2222bbbb",
		Name:       "Clean.Pack",
	}
	e.persistOutcome(ctx, *partialComp)
	e.persistOutcome(ctx, *cleanComp)
	e.mu.Lock()
	e.completed = []*CompletedDownload{partialComp, cleanComp}
	e.mu.Unlock()

	e.trimCompleted(ctx, []*CompletedDownload{partialComp, cleanComp})

	e.mu.Lock()
	remaining := append([]*CompletedDownload{}, e.completed...)
	e.mu.Unlock()
	if len(remaining) != 1 || remaining[0].ExternalID != partialComp.ExternalID {
		t.Fatalf("expected only partial-import completion to survive trimCompleted, got %+v", remaining)
	}
	sdir := e.stateDir(ctx)
	if !exists(filepath.Join(sdir, partialComp.ExternalID+nativeOutcomeSuffix)) {
		t.Fatalf("partial-import outcome file was deleted by trimCompleted")
	}
	if exists(filepath.Join(sdir, cleanComp.ExternalID+nativeOutcomeSuffix)) {
		t.Fatalf("cleanly imported outcome file should have been deleted by trimCompleted")
	}

	// Even if a partial-import job is not in the in-memory known set, sweepOrphans must keep its folder.
	partialDir := taggedFolder(t, stagingDir, "Partial.Pack-11aaaa", partialComp.ExternalID)
	cleanDir := taggedFolder(t, stagingDir, "Clean.Pack-22bbbb", cleanComp.ExternalID)
	age(t, partialDir, 3*time.Hour)
	age(t, cleanDir, 3*time.Hour)

	e.sweepOrphans(ctx, map[string]bool{}, time.Hour)

	if !exists(partialDir) {
		t.Fatalf("partial-import staging folder was deleted by sweepOrphans")
	}
	if exists(cleanDir) {
		t.Fatalf("cleanly imported staging folder should have been deleted by sweepOrphans")
	}
}
