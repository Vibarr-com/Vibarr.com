package worker_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/worker"
)

func runSmartCleanupOnce(t *testing.T, dbm *db.Manager, dir string) scheduler.Schedule {
	t.Helper()
	ctx := context.Background()
	bus := events.NewBus(dbm)
	sched := scheduler.New(dbm, bus, time.UTC)
	if err := sched.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)
	eng.SetScheduler(sched, cleanup.NewService(dbm))
	list, _ := sched.List(ctx)
	var id int64
	for _, s := range list {
		if s.Task == "smart_cleanup" {
			id = s.ID
		}
	}
	if id == 0 {
		t.Fatal("smart_cleanup not seeded")
	}
	if err := sched.RunNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	sched.Wait()
	sc, err := sched.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

// Switching the Storage Cleanup tool off must also stop its scheduled run.
func TestScheduledCleanupSkipsWhenTheToolIsSwitchedOff(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	if _, err := dbm.Main.Exec(
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'module_cleanup', 'false', ?)",
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	sc := runSmartCleanupOnce(t, dbm, dir)
	if sc.LastStatus != "skipped" || sc.LastSummary != "cleanup disabled" {
		t.Fatalf("want the run skipped as disabled, got status=%q summary=%q error=%q", sc.LastStatus, sc.LastSummary, sc.LastError)
	}
}

// With the switch never saved, the scheduled run still goes ahead.
func TestScheduledCleanupRunsWhenTheSwitchWasNeverSaved(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	sc := runSmartCleanupOnce(t, dbm, dir)
	if sc.LastSummary == "cleanup disabled" || sc.LastStatus == "error" {
		t.Fatalf("an unsaved switch must not stop the run, got status=%q summary=%q error=%q", sc.LastStatus, sc.LastSummary, sc.LastError)
	}
}

// Files deleted together with a title still leave the recycle bin on time while the tool is off. Files a
// cleanup rule moved there wait until the tool is on again.
func TestScheduledCleanupStillEmptiesTheRecycleBinWhenTheToolIsOff(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "media")
	bin := filepath.Join(media, cleanup.TrashDirName)
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	now := time.Now().UTC()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := dbm.Main.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mediaJSON, _ := json.Marshal(media)
	exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'module_cleanup', 'false', '')")
	exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '')", string(mediaJSON))
	files := []struct {
		name, reason string
		expires      time.Time
		kept         bool
	}{
		{"removed-old.mkv", "title_deleted", now.Add(-time.Hour), false},
		{"removed-new.mkv", "title_deleted", now.Add(time.Hour), true},
		{"rule-old.mkv", "cleanup", now.Add(-time.Hour), true},
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(bin, f.name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at)
			VALUES (?, ?, 999, 0, 'movie', 'Gone', 1, ?, 0, '', ?)`,
			"Movies/"+f.name, cleanup.TrashDirName+"/"+f.name, f.reason, f.expires.Format(time.RFC3339))
	}

	sc := runSmartCleanupOnce(t, dbm, dir)
	if sc.LastStatus == "error" {
		t.Fatalf("the run failed: %s", sc.LastError)
	}
	for _, f := range files {
		_, err := os.Stat(filepath.Join(bin, f.name))
		if f.kept && err != nil {
			t.Errorf("%s was erased: %v", f.name, err)
		}
		if !f.kept && !os.IsNotExist(err) {
			t.Errorf("%s is still in the recycle bin after its restore window (summary %q)", f.name, sc.LastSummary)
		}
	}
}
