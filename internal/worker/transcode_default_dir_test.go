package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
)

func TestTranscodeUsesDefaultMediaDirWhenSettingUnset(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	defaultMedia := config.DefaultMediaDir()
	if defaultMedia == "" {
		t.Fatal("expected non-empty DefaultMediaDir")
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	store := media.NewTranscodeStore(dbm)
	q := jobs.NewQueue(dbm)
	bus := events.NewBus(dbm)
	eng := NewEngine(dbm, q, bus, nil, nil, nil, dir)
	eng.SetTranscoder(store, media.DefaultRunner())

	// Intentionally leave settings.general.media_dir unset to match a fresh install.
	if err := os.MkdirAll(filepath.Join(defaultMedia, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rel := "Movies/MissingSample.mkv"
	tj, err := store.Create(ctx, rel, "1080p-av1-compact", "software", media.StoredOptions{}, false, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(ctx, "media.transcode", map[string]any{"transcode_id": tj.ID, "origin": "api.transcodes"}, 1, "transcode:"+rel); err != nil {
		t.Fatal(err)
	}

	if !eng.ProcessOneTranscode(ctx) {
		t.Fatal("expected ProcessOneTranscode to process queued job")
	}
	got, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Error, "media_dir is not configured") {
		t.Fatalf("transcode must fall back to DefaultMediaDir when media_dir setting is unset, got error %q", got.Error)
	}
}
