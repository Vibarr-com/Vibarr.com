package cleanup_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
)

func setupDuplicateTestEnv(t *testing.T) (*db.Manager, *library.Service, *cleanup.Service, string, string, time.Time) {
	t.Helper()
	base := t.TempDir()
	mainDir := filepath.Join(base, "media-main")
	extraDir := filepath.Join(base, "media-extra")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(base, "vibarr.db"), filepath.Join(base, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	fixedNow := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)",
			`"`+filepath.ToSlash(mainDir)+`"`, fixedNow.Format(time.RFC3339Nano),
		)
		return err
	}); err != nil {
		t.Fatalf("seed media_dir: %v", err)
	}

	libSvc := library.New(dbm, library.Options{
		MainPath: func(context.Context) string { return mainDir },
		Now:      func() time.Time { return fixedNow },
	})
	if err := libSvc.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded: %v", err)
	}

	svc := cleanup.NewService(dbm)
	svc.SetClock(func() time.Time { return fixedNow })
	svc.SetRootResolver(libSvc)
	return dbm, libSvc, svc, mainDir, extraDir, fixedNow
}

func writeAgedVideo(t *testing.T, rootDir, rel string, size int, modTime time.Time) string {
	t.Helper()
	full := filepath.Join(rootDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte('A' + (i % 26))
	}
	if err := os.WriteFile(full, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(full, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestAuditDuplicatesMultiRootHardlinksMultiSlotImportGuardAndTrash(t *testing.T) {
	dbm, libSvc, svc, mainDir, extraDir, fixedNow := setupDuplicateTestEnv(t)
	ctx := context.Background()
	oldTime := fixedNow.Add(-72 * time.Hour)
	oldTS := oldTime.Format(time.RFC3339Nano)
	recentTime := fixedNow.Add(-2 * time.Hour)

	// Register second library root ("Archive NAS").
	extraRoot, err := libSvc.AddRoot(ctx, library.AddInput{
		Label:     "Archive NAS",
		Path:      extraDir,
		MediaKind: library.KindAny,
	})
	if err != nil {
		t.Fatalf("AddRoot: %v", err)
	}

	// 1. Intentional Multi-Slot movie ("Blade Runner 2049"): 4K slot + 1080p slot -> 0 wasted bytes!
	writeAgedVideo(t, mainDir, "Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.2017.2160p.REMUX.mkv", 8000, oldTime)
	writeAgedVideo(t, mainDir, "Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.2017.1080p.WEB-DL.mkv", 3000, oldTime)

	// 2. Real cross-root duplicate movie ("Arrival"): active 2160p in mainDir + unreferenced old 720p in extraDir!
	writeAgedVideo(t, mainDir, "Movies/Arrival (2016)/Arrival.2016.2160p.BluRay.mkv", 9000, oldTime)
	writeAgedVideo(t, extraDir, "Movies/Arrival (2016)/Arrival.2016.720p.HDTV.mkv", 2500, oldTime)

	// 3. Hardlink twin inside mainDir ("Interstellar"): two paths sharing exact dev/inode -> 0 wasted bytes!
	hlSrc := writeAgedVideo(t, mainDir, "Movies/Interstellar (2014)/Interstellar.2014.1080p.BluRay.mkv", 5000, oldTime)
	hlDst := filepath.Join(mainDir, "Movies", "Hardlinks", "Interstellar.2014.1080p.BluRay.Copy.mkv")
	if err := os.MkdirAll(filepath.Dir(hlDst), 0o755); err != nil {
		t.Fatal(err)
	}
	hasHardlink := true
	if err := os.Link(hlSrc, hlDst); err != nil {
		if runtime.GOOS == "windows" {
			hasHardlink = false
		} else {
			t.Fatalf("os.Link: %v", err)
		}
	}

	// 4. Unreferenced orphan video file in extraDir (>24h old -> 1800 wasted bytes).
	writeAgedVideo(t, extraDir, "Movies/Forgotten.Orphan.2019.1080p.WEB-DL.mkv", 1800, oldTime)

	// 5. Recent (<24h) unreferenced file in mainDir -> skipped by 24h import guard!
	writeAgedVideo(t, mainDir, "Movies/Fresh.Import.2026.1080p.WEB-DL.mkv", 4200, recentTime)

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var brID, arrID, intID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 335984, 'Blade Runner 2049', 2017, ?, ?) RETURNING id",
			oldTS, oldTS,
		).Scan(&brID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES
			 (?, '4K', 'available', 'Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.2017.2160p.REMUX.mkv', 8000, '2160p Remux', ?, ?),
			 (?, '1080p', 'available', 'Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.2017.1080p.WEB-DL.mkv', 3000, '1080p WEB-DL', ?, ?)`,
			brID, oldTS, oldTS, brID, oldTS, oldTS,
		); err != nil {
			return err
		}

		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 329865, 'Arrival', 2016, ?, ?) RETURNING id",
			oldTS, oldTS,
		).Scan(&arrID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES
			 (?, 'Primary', 'available', 'Movies/Arrival (2016)/Arrival.2016.2160p.BluRay.mkv', 9000, '2160p BluRay', ?, ?)`,
			arrID, oldTS, oldTS,
		); err != nil {
			return err
		}

		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 157336, 'Interstellar', 2014, ?, ?) RETURNING id",
			oldTS, oldTS,
		).Scan(&intID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES
			 (?, 'Primary', 'available', 'Movies/Interstellar (2014)/Interstellar.2014.1080p.BluRay.mkv', 5000, '1080p BluRay', ?, ?)`,
			intID, oldTS, oldTS,
		)
		return err
	}); err != nil {
		t.Fatalf("seed DB: %v", err)
	}

	rep, err := svc.AuditDuplicates(ctx)
	if err != nil {
		t.Fatalf("AuditDuplicates: %v", err)
	}
	if rep.RootsScanned != 2 {
		t.Fatalf("RootsScanned = %d, want 2", rep.RootsScanned)
	}
	if rep.SkippedRecent != 1 {
		t.Fatalf("SkippedRecent = %d, want 1 (24h import guard)", rep.SkippedRecent)
	}
	if rep.MultiSlotCount != 1 {
		t.Fatalf("MultiSlotCount = %d, want 1", rep.MultiSlotCount)
	}
	if rep.OrphanCount != 1 {
		t.Fatalf("OrphanCount = %d, want 1", rep.OrphanCount)
	}
	if hasHardlink && rep.HardlinkGroupCount < 1 {
		t.Fatalf("expected hardlink group to be counted, got %d", rep.HardlinkGroupCount)
	}
	// Total wasted bytes MUST equal 2500 (Arrival old 720p) + 1800 (Orphan) = 4300!
	// Neither Blade Runner 2049 (intentional 4K + 1080p slots) nor Interstellar (hardlink twin) adds wasted bytes.
	if hasHardlink && rep.WastedBytes != 4300 {
		t.Fatalf("WastedBytes = %d, want 4300 (excluding multi-slot and hardlinks)", rep.WastedBytes)
	}

	var arrivalPairKey string
	for _, g := range rep.Groups {
		switch g.TitleName {
		case "Blade Runner 2049":
			if !g.IntentionalMultiSlot || g.Category != "intentional_multi_slot" || g.WastedBytes != 0 {
				t.Fatalf("Blade Runner 2049 must be intentional_multi_slot with 0 wasted bytes: %+v", g)
			}
		case "Interstellar":
			if hasHardlink && (!g.IsHardlink || g.Category != "hardlink" || g.WastedBytes != 0) {
				t.Fatalf("Interstellar hardlink group must report 0 wasted bytes: %+v", g)
			}
		case "Arrival":
			arrivalPairKey = g.PairKey
			if g.WastedBytes != 2500 || len(g.Files) != 2 || !g.Files[0].SuggestedKeep || g.Files[1].SuggestedKeep {
				t.Fatalf("Arrival duplicate group unexpected: %+v", g)
			}
		}
	}
	if arrivalPairKey == "" {
		t.Fatal("Arrival duplicate group not found")
	}

	// Ignoring Arrival hides it on next scan, and removing the ignore restores it.
	ig, err := svc.AddDuplicateIgnore(ctx, arrivalPairKey, "keep backup copy temporarily")
	if err != nil {
		t.Fatalf("AddDuplicateIgnore: %v", err)
	}
	repIgnored, err := svc.AuditDuplicates(ctx)
	if err != nil {
		t.Fatalf("AuditDuplicates after ignore: %v", err)
	}
	if repIgnored.SkippedIgnored != 1 || repIgnored.WastedBytes != 1800 {
		t.Fatalf("expected Arrival to be skipped while ignored, got skipped=%d wasted=%d", repIgnored.SkippedIgnored, repIgnored.WastedBytes)
	}
	if err := svc.RemoveDuplicateIgnore(ctx, ig.ID); err != nil {
		t.Fatalf("RemoveDuplicateIgnore: %v", err)
	}

	// Trashing an active referenced file MUST be refused!
	if err := svc.TrashDuplicateFile(ctx, "", "Movies/Arrival (2016)/Arrival.2016.2160p.BluRay.mkv"); !errors.Is(err, cleanup.ErrDuplicateStillReferenced) {
		t.Fatalf("expected ErrDuplicateStillReferenced on active slot file, got %v", err)
	}
	// Trashing a <24h recent file MUST be refused by the import guard!
	if err := svc.TrashDuplicateFile(ctx, "", "Movies/Fresh.Import.2026.1080p.WEB-DL.mkv"); !errors.Is(err, cleanup.ErrRecentImportGuard) {
		t.Fatalf("expected ErrRecentImportGuard on <24h file, got %v", err)
	}

	// Trashing the unreferenced duplicate on the secondary root moves it into <extraDir>/.vibarr-trash on the same volume!
	if err := svc.TrashDuplicateFile(ctx, string(extraRoot.ID), "Movies/Arrival (2016)/Arrival.2016.720p.HDTV.mkv"); err != nil {
		t.Fatalf("TrashDuplicateFile on extraRoot: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(extraDir, "Movies/Arrival (2016)/Arrival.2016.720p.HDTV.mkv")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("expected duplicate file moved out of original path, stat err=%v", serr)
	}
	trashEntries, err := os.ReadDir(filepath.Join(extraDir, cleanup.TrashDirName))
	if err != nil || len(trashEntries) != 1 {
		t.Fatalf("expected 1 file in extraDir/.vibarr-trash, got %d err=%v", len(trashEntries), err)
	}

	// Restoring via existing RestoreTrashItem puts the file back cleanly on extraDir!
	trashRows, err := svc.ListTrash(ctx)
	if err != nil || len(trashRows) != 1 || trashRows[0].Reason != "duplicate" {
		t.Fatalf("unexpected library_trash rows: %+v err=%v", trashRows, err)
	}
	if _, err := svc.RestoreTrashItem(ctx, trashRows[0].ID); err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(extraDir, "Movies/Arrival (2016)/Arrival.2016.720p.HDTV.mkv")); serr != nil {
		t.Fatalf("expected restored file back at original extraDir path: %v", serr)
	}
}

func TestAuditDuplicatesRefusesEmptyOrOfflineRoot(t *testing.T) {
	_, _, svc, mainDir, _, _ := setupDuplicateTestEnv(t)
	ctx := context.Background()

	// Remove everything except .vibarr-root-id so mainDir looks empty/unmounted.
	entries, _ := os.ReadDir(mainDir)
	for _, e := range entries {
		if e.Name() != ".vibarr-root-id" {
			_ = os.RemoveAll(filepath.Join(mainDir, e.Name()))
		}
	}

	if _, err := svc.AuditDuplicates(ctx); !errors.Is(err, cleanup.ErrMediaDirUnmounted) {
		t.Fatalf("expected ErrMediaDirUnmounted on empty root, got %v", err)
	}
}
