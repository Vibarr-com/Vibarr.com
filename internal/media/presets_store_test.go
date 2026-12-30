package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func openPresetDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func storedPresetsJSON(t *testing.T, dbm *db.Manager) string {
	t.Helper()
	var raw string
	err := dbm.Main.QueryRowContext(context.Background(),
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		customPresetsNamespace, customPresetsKey).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	return raw
}

func putStoredPresetsJSON(t *testing.T, dbm *db.Manager, raw string) {
	t.Helper()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, '2026-01-01T00:00:00Z')
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
			customPresetsNamespace, customPresetsKey, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSavingProfilesAtTheSameTimeKeepsAllOfThem(t *testing.T) {
	dbm := openPresetDB(t)
	ctx := context.Background()
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: fmt.Sprintf("Profile %d", i), VideoCodec: "hevc"})
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	if got := len(LoadCustomPresets(ctx, dbm)); got != n {
		t.Fatalf("%d saves reported success but %d profiles are stored", n, got)
	}
}

func TestSavingAProfileKeepsStoredEntriesTheRulesNowReject(t *testing.T) {
	dbm := openPresetDB(t)
	ctx := context.Background()
	putStoredPresetsJSON(t, dbm, `[
		{"id":"custom-good","name":"Good","container":"mp4","video_codec":"hevc"},
		{"id":"custom-old","name":"Old rules","container":"mp4","video_codec":"mpeg2"}
	]`)

	if _, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: "Another", VideoCodec: "h264"}); err != nil {
		t.Fatalf("SaveCustomPreset: %v", err)
	}
	raw := storedPresetsJSON(t, dbm)
	var stored []map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("stored list is not valid JSON: %v", err)
	}
	if len(stored) != 3 || !strings.Contains(raw, `"custom-old"`) || !strings.Contains(raw, `"mpeg2"`) {
		t.Fatalf("saving an unrelated profile erased a stored one: %s", raw)
	}
	if got := len(LoadCustomPresets(ctx, dbm)); got != 2 {
		t.Errorf("%d usable profiles; want 2", got)
	}

	if err := DeleteCustomPreset(ctx, dbm, "custom-good"); err != nil {
		t.Fatalf("DeleteCustomPreset: %v", err)
	}
	if raw := storedPresetsJSON(t, dbm); !strings.Contains(raw, `"custom-old"`) || strings.Contains(raw, `"custom-good"`) {
		t.Fatalf("delete removed the wrong entries: %s", raw)
	}
}

func TestSavingAProfileStopsWhenTheStoredListCannotBeRead(t *testing.T) {
	dbm := openPresetDB(t)
	ctx := context.Background()
	const damaged = `[{"id":"custom-good","name":"Good"`
	putStoredPresetsJSON(t, dbm, damaged)

	if _, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: "Another", VideoCodec: "h264"}); err == nil {
		t.Error("save succeeded on top of a stored list that could not be read")
	}
	if err := DeleteCustomPreset(ctx, dbm, "custom-good"); err == nil {
		t.Error("delete succeeded on top of a stored list that could not be read")
	}
	if got := storedPresetsJSON(t, dbm); got != damaged {
		t.Errorf("the stored list was overwritten: %s", got)
	}
}
