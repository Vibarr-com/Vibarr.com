package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newWatchIndexTestServer(t *testing.T) (*Server, *db.Manager, *auth.User, string) {
	t.Helper()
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
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(dbm, 168)
	owner, err := authSvc.CreateOwner(ctx, "catalogowner", "StrongPass123!")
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
	return srv, dbm, owner, mediaDir
}

func TestCatalogKeepsProgressForNonASCIIUppercasePaths(t *testing.T) {
	ctx := context.Background()
	srv, _, owner, mediaDir := newWatchIndexTestServer(t)
	rels := []string{
		"Movies/Heat (1995)/Heat.mp4",
		"Movies/Брат (1997)/Брат.mp4",
		"Movies/Été (2001)/Été.mp4",
	}
	for _, rel := range rels {
		p := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("VIDEO"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/catalog", nil)
	items, total, _, _, err := srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", true)
	if err != nil || total != len(rels) || len(items) != len(rels) {
		t.Fatalf("initial query: total=%d len=%d err=%v", total, len(items), err)
	}
	for _, it := range items {
		if _, err := srv.upsertWatchProgressAt(ctx, owner.ID, "", it.ProgressKey, 600, 3600, 0, time.Time{}); err != nil {
			t.Fatalf("save progress %q: %v", it.ProgressKey, err)
		}
	}
	items, _, _, _, err = srv.queryLocalWatchV1Page(ctx, req, owner, "Test", 0, 10, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != len(rels) {
		t.Fatalf("items = %d, want %d", len(items), len(rels))
	}
	for _, it := range items {
		if it.PositionS != 600 || it.DurationS != 3600 {
			t.Errorf("%q: position_s=%v duration_s=%v, want 600/3600", it.ProgressKey, it.PositionS, it.DurationS)
		}
	}
}

func TestSQLiteLowerMatchesDatabaseLower(t *testing.T) {
	_, dbm, _, _ := newWatchIndexTestServer(t)
	for _, in := range []string{"Movies/Heat.MP4", "Movies/Брат (1997)/БРАТ.mp4", "Été/ÜBER Šà.MKV", ""} {
		var got string
		if err := dbm.Main.QueryRowContext(context.Background(), "SELECT LOWER(?)", in).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := sqliteLower(in); got != want {
			t.Errorf("sqliteLower(%q) = %q, database LOWER = %q", in, want, got)
		}
	}
}
