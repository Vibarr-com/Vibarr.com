package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/library"
)

func TestImportFolderFollowsTitleAssignment(t *testing.T) {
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
	mainDir := filepath.Join(dir, "media")
	nasDir := filepath.Join(dir, "nas")
	ssdDir := filepath.Join(dir, "ssd")
	for _, p := range []string{mainDir, nasDir, ssdDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(mainDir)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)", string(raw), now); err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()

	nas, err := s.library.AddRoot(ctx, library.AddInput{Path: nasDir, Label: "NAS", MediaKind: library.KindTV})
	if err != nil {
		t.Fatal(err)
	}
	ssd, err := s.library.AddRoot(ctx, library.AddInput{Path: ssdDir, Label: "SSD"})
	if err != nil {
		t.Fatal(err)
	}
	title := func(mediaType, name string) int64 {
		res, err := dbm.Main.Exec("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES (?, ?, 2020, ?, ?)", mediaType, name, now, now)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}

	existingShow := title("tv", "Existing Show")
	if _, err := dbm.Main.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'available', 'TV/Existing Show/Season 01/e1.mkv', ?, ?)", existingShow, now, now); err != nil {
		t.Fatal(err)
	}
	nasShow := title("tv", "NAS Show")
	if _, err := s.library.AssignTitle(ctx, nasShow, nas.ID, library.SourceOwner); err != nil {
		t.Fatal(err)
	}
	if err := s.library.SetDefault(ctx, library.KindTV, ssd.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.library.SetDefault(ctx, library.KindMovie, ssd.ID); err != nil {
		t.Fatal(err)
	}

	check := func(id int64, want string) {
		t.Helper()
		if got := s.importMediaDirCtx(library.WithTitle(ctx, id)); got != want {
			t.Fatalf("title %d imports into %q, want %q", id, got, want)
		}
	}
	check(existingShow, mainDir)
	check(nasShow, nasDir)
	newShow := title("tv", "Brand New Show")
	check(newShow, ssdDir)

	if err := s.library.SetDefault(ctx, library.KindTV, nas.ID); err != nil {
		t.Fatal(err)
	}
	check(newShow, ssdDir)
	check(title("tv", "Later Show"), nasDir)
	check(title("movie", "New Movie"), ssdDir)

	if got := s.importMediaDirCtx(ctx); got != mainDir {
		t.Fatalf("download without a title imports into %q, want the main folder", got)
	}

	split := title("movie", "Split")
	for i, root := range []any{nil, string(ssd.ID)} {
		if _, err := dbm.Main.Exec("INSERT INTO slots (title_id, label, status, file_path, root_id, created_at, updated_at) VALUES (?, ?, 'available', 'Movies/Split/s.mkv', ?, ?, ?)", split, []string{"A", "B"}[i], root, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.importMediaDirCtx(library.WithTitle(ctx, split)); got != "" {
		t.Fatalf("a title split across folders must wait, not import into %q", got)
	}
}
