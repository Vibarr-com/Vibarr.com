package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/library"
)

func TestTransientStatAndSafeResolveErrorsPreserveIndexedRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mediaDir := filepath.Join(dir, "media")
	f1 := filepath.Join(mediaDir, "Movies", "Alpha.mp4")
	f2 := filepath.Join(mediaDir, "Movies", "Bravo.mp4")
	if err := os.MkdirAll(filepath.Dir(f1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f1, []byte("ALPHA"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("BRAVO"), 0o644); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(dbm, 168)
	owner, err := authSvc.CreateOwner(ctx, "pruneowner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-01-01T00:00:00Z')
		 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
		`"`+filepath.ToSlash(mediaDir)+`"`,
	); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/catalog", nil)

	// Warm index with 2 files.
	items, total, _, _, err := srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", true)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("initial query: total=%d len=%d err=%v", total, len(items), err)
	}

	// 1. Inject transient EIO from watchResolveHook on Alpha.mp4: MUST skip Alpha on this response
	// WITHOUT deleting Alpha from watch_media_index or decrementing watch_index_counts!
	prevResolve := watchResolveHook
	prevStat := watchStatHook
	t.Cleanup(func() {
		watchResolveHook = prevResolve
		watchStatHook = prevStat
	})
	watchResolveHook = func(rootDir, relPath string) (string, error) {
		if relPath == "Movies/Alpha.mp4" {
			return "", errors.New("simulated EIO from EvalSymlinks")
		}
		return prevResolve(rootDir, relPath)
	}
	items, total, _, _, err = srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", false)
	if err != nil || len(items) != 1 || total != 2 {
		t.Fatalf("transient SafeResolve EIO: total=%d len=%d err=%v, want total=2 len=1", total, len(items), err)
	}
	var dbCnt int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index").Scan(&dbCnt); err != nil || dbCnt != 2 {
		t.Fatalf("transient SafeResolve EIO deleted indexed row: count=%d err=%v, want 2", dbCnt, err)
	}

	// 2. Inject transient EACCES/EIO from watchStatHook on Bravo.mp4: MUST preserve row too!
	watchResolveHook = prevResolve
	watchStatHook = func(name string) (os.FileInfo, error) {
		if filepath.Base(name) == "Bravo.mp4" {
			return nil, errors.New("simulated NAS permission glitch")
		}
		return prevStat(name)
	}
	items, total, _, _, err = srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", false)
	if err != nil || len(items) != 1 || total != 2 {
		t.Fatalf("transient Stat EIO: total=%d len=%d err=%v, want total=2 len=1", total, len(items), err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index").Scan(&dbCnt); err != nil || dbCnt != 2 {
		t.Fatalf("transient Stat EIO deleted indexed row: count=%d err=%v, want 2", dbCnt, err)
	}

	// 3. Restore hooks and genuinely delete Bravo.mp4 (os.ErrNotExist): MUST prune Bravo and adjust total to 1!
	watchStatHook = prevStat
	if err := os.Remove(f2); err != nil {
		t.Fatal(err)
	}
	items, total, _, _, err = srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", false)
	if err != nil || len(items) != 1 || total != 1 {
		t.Fatalf("genuine os.ErrNotExist deletion: total=%d len=%d err=%v, want total=1 len=1", total, len(items), err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index").Scan(&dbCnt); err != nil || dbCnt != 1 {
		t.Fatalf("genuine deletion should leave 1 indexed row, got %d (err=%v)", dbCnt, err)
	}
}

func TestSecondaryRootOutagePreservesRowsAcrossPruningAndFullRebuild(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mainDir := filepath.Join(dir, "main")
	nasDir := filepath.Join(dir, "nas")
	for _, p := range []string{
		filepath.Join(mainDir, "Movies", "MainFilm.mp4"),
		filepath.Join(nasDir, "Movies", "NasFilm.mp4"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("VIDEO"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	authSvc := auth.NewService(dbm, 168)
	owner, err := authSvc.CreateOwner(ctx, "nasowner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-01-01T00:00:00Z')
		 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
		`"`+filepath.ToSlash(mainDir)+`"`,
	); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	if err := srv.library.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	nasRoot, err := srv.library.AddRoot(ctx, library.AddInput{
		Label: "NAS", Path: nasDir, MediaKind: library.KindMovie,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/catalog", nil)

	// Initial forced build indexes both MainFilm.mp4 and NasFilm.mp4.
	items, total, _, _, err := srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", true)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("initial multi-root build: total=%d len=%d err=%v, want 2/2", total, len(items), err)
	}

	// Simulate an unmounted NAS mountpoint containing residual hidden OS files (.DS_Store & Movies/.DS_Store)
	// and lacking its .vibarr-root-id marker and NasFilm.mp4.
	if err := os.RemoveAll(nasDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nasDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nasDir, ".DS_Store"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nasDir, "Movies", ".DS_Store"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Page query MUST NOT prune NasFilm.mp4 despite residual .DS_Store files on the unmounted mountpoint.
	items2, total2, _, _, err := srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", false)
	if err != nil || len(items2) != 1 || total2 != 2 {
		t.Fatalf("page query during NAS outage: total=%d len=%d err=%v, want total=2 len=1", total2, len(items2), err)
	}
	var nasIndexed int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index WHERE root_id = ?", string(nasRoot.ID)).Scan(&nasIndexed); err != nil || nasIndexed != 1 {
		t.Fatalf("page pruning deleted unmounted NAS row: count=%d err=%v, want 1", nasIndexed, err)
	}

	// 2. Forced full rebuild (refresh=1) during the same NAS outage MUST ALSO preserve the NAS row!
	items3, total3, _, _, err := srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", true)
	if err != nil || len(items3) != 1 || total3 != 2 {
		t.Fatalf("forced rebuild during NAS outage: total=%d len=%d err=%v, want total=2 len=1", total3, len(items3), err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index WHERE root_id = ?", string(nasRoot.ID)).Scan(&nasIndexed); err != nil || nasIndexed != 1 {
		t.Fatalf("full rebuild wiped unmounted NAS row: count=%d err=%v, want 1", nasIndexed, err)
	}
}
