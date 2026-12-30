package media

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateQueuesEveryBuiltinAndCustomPreset(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()
	store := NewTranscodeStore(dbm)

	ids := []string{}
	for _, p := range BuiltinOptimizerPresets() {
		ids = append(ids, p.ID)
	}
	custom, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: "Archive MKV", Container: "mkv", VideoCodec: "hevc", AudioAction: "copy"})
	if err != nil {
		t.Fatalf("SaveCustomPreset: %v", err)
	}
	ids = append(ids, custom.ID)

	for i, id := range ids {
		rel := filepath.ToSlash(filepath.Join("movies", id, "clip.mkv"))
		job, err := store.Create(ctx, rel, id, "auto", StoredOptions{}, false, int64(1000+i), 1)
		if err != nil {
			t.Errorf("preset %q could not be queued: %v", id, err)
			continue
		}
		if job.PresetID != id || job.State != "queued" {
			t.Errorf("preset %q stored as %q in state %q", id, job.PresetID, job.State)
		}
	}
}
