package scanner

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRefreshTrackedLibraryMatchesAndFulfills(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	// Seed a tracked missing movie + an approved request, plus a tracked TV show with 2 missing episodes.
	ctx := context.Background()
	now := "2026-12-18T00:00:00Z"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		r1, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', 603, 'The Matrix', 1999, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		mID, _ := r1.LastInsertId()
		if _, err := tx.ExecContext(ctx, `INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'missing', ?, ?)`, mID, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) VALUES (1, 'owner', 'movie', 603, 'The Matrix', 1999, 'approved', '', ?, ?)`, now, now); err != nil {
			return err
		}

		r2, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 1396, 'Breaking Bad', 2008, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		tvID, _ := r2.LastInsertId()
		if _, err := tx.ExecContext(ctx, `INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, 1, 1, 'missing', ?, ?), (?, 1, 2, 'missing', ?, ?)`, tvID, now, now, tvID, now, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Drop files on disk (simulating Sonarr/Radarr or manual copy).
	moviePath := filepath.Join(mediaRoot, "Movies", "The Matrix (1999)", "The.Matrix.1999.1080p.BluRay.x264.mkv")
	ep1Path := filepath.Join(mediaRoot, "TV", "Breaking Bad", "Season 01", "Breaking.Bad.S01E01.1080p.WEB-DL.mkv")
	for _, p := range []string{moviePath, ep1Path} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, make([]byte, 2048), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: mediaRoot}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.ScannedRoots != 1 || res.Matched != 2 || res.RequestsFulfilled != 1 {
		t.Fatalf("unexpected refresh result: %+v", res)
	}

	var mStatus, reqStatus string
	var tvHave int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM slots LIMIT 1").Scan(&mStatus)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM requests LIMIT 1").Scan(&reqStatus)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE status = 'available'").Scan(&tvHave)
	if mStatus != "available" || reqStatus != "fulfilled" || tvHave != 1 {
		t.Fatalf("expected movie=available req=fulfilled tvHave=1, got movie=%q req=%q tvHave=%d", mStatus, reqStatus, tvHave)
	}

	// Remove the episode file from disk (keeping the movie so root is non-empty/mounted) and re-scan.
	if err := os.Remove(ep1Path); err != nil {
		t.Fatalf("remove ep1: %v", err)
	}
	res2, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: mediaRoot}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary #2: %v", err)
	}
	if res2.ClearedMissing != 1 {
		t.Fatalf("expected 1 cleared missing episode, got %+v", res2)
	}
}

func TestRefreshTrackedLibraryUnmountedNASGuard(t *testing.T) {
	dir := t.TempDir()
	emptyMount := filepath.Join(dir, "unmounted_nas")
	if err := os.MkdirAll(emptyMount, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-18T00:00:00Z"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		r1, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', 603, 'The Matrix', 1999, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		mID, _ := r1.LastInsertId()
		_, err = tx.ExecContext(ctx, `INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', 'Movies/The Matrix.mkv', ?, ?)`, mID, now, now)
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: emptyMount}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.ClearedMissing != 0 || len(res.Warnings) == 0 {
		t.Fatalf("expected mount guard to preserve DB and emit warning, got %+v", res)
	}
	var st string
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM slots LIMIT 1").Scan(&st)
	if st != "available" {
		t.Fatalf("mount guard failed — slot status changed to %q", st)
	}
}

func TestRefreshTrackedLibraryMassVanishGuardWithStubDirs(t *testing.T) {
	dir := t.TempDir()
	stubMount := filepath.Join(dir, "nas_stub")
	// Non-empty root containing only stub dirs (like lost+found or empty movies/) while the real share is unmounted.
	if err := os.MkdirAll(filepath.Join(stubMount, "lost+found"), 0o755); err != nil {
		t.Fatalf("mkdir stub: %v", err)
	}
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-18T00:00:00Z"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= 5; i++ {
			r1, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', ?, ?, 2020, 1, ?, ?)`,
				1000+i, "Sample Film", now, now)
			if err != nil {
				return err
			}
			mID, _ := r1.LastInsertId()
			_, err = tx.ExecContext(ctx, `INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, ?, ?)`,
				mID, filepath.ToSlash(filepath.Join("Movies", "Film.mkv")), now, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: stubMount}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.ClearedMissing != 0 {
		t.Fatalf("expected mass-vanish guard to preserve all 5 slots, got ClearedMissing=%d", res.ClearedMissing)
	}
	var avail int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE status = 'available'").Scan(&avail)
	if avail != 5 {
		t.Fatalf("expected all 5 slots to remain available, got %d", avail)
	}
}

func TestRefreshTrackedLibraryDoesNotLinkFilesAcrossRoots(t *testing.T) {
	dir := t.TempDir()
	rootA := filepath.Join(dir, "rootA")
	rootB := filepath.Join(dir, "rootB")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	fileB := filepath.Join(rootB, "Movies", "Dune (2021)", "Dune.2021.1080p.WEB-DL.mkv")
	if err := os.MkdirAll(filepath.Dir(fileB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-21T00:00:00Z"
	const rootAID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const rootBID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES (?, 'Root A', ?, 1, ?, ?), (?, 'Root B', ?, 0, ?, ?)`,
			rootAID, rootA, now, now, rootBID, rootB, now, now); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', 438631, 'Dune', 2021, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		titleID, _ = r.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (?, ?, 'Movies/Dune (2021)', 'scanner', ?, ?)`,
			titleID, rootAID, now, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'missing', ?, ?)`,
			titleID, now, now)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{
		{ID: rootAID, Path: rootA},
		{ID: rootBID, Path: rootB},
	})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.Matched != 0 {
		t.Fatalf("file in root-b must not link to title owned by root-a, got Matched=%d", res.Matched)
	}
	var status, filePath string
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status, COALESCE(file_path, '') FROM slots WHERE title_id = ?", titleID).Scan(&status, &filePath)
	if status != "missing" || filePath != "" {
		t.Fatalf("slot owned by root-a was polluted by root-b file: status=%q file_path=%q", status, filePath)
	}
	told := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "another library folder") && strings.Contains(w, rootB) {
			told = true
		}
	}
	if !told {
		t.Fatalf("the file left out of root-b was not reported, warnings = %q", res.Warnings)
	}
}
