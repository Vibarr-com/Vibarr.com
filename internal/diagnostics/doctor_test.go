package diagnostics_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

func TestRunDoctorWithPathsVerifiesBothDBsAndHardlinks(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	media := filepath.Join(dir, "media")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	rep := diagnostics.RunDoctorWithPaths(context.Background(), dbm, dir, staging, media, 5.0)
	if rep.DiskFloorGB != 5.0 || rep.StagingDir != staging || rep.MediaDir != media {
		t.Fatalf("unexpected report header: %+v", rep)
	}
	seenMain, seenAct, seenHL := false, false, false
	for _, c := range rep.Checks {
		if c.Name == "SQLite Main DB Integrity" && c.Status == "ok" {
			seenMain = true
		}
		if c.Name == "SQLite Activity DB Integrity" && c.Status == "ok" {
			seenAct = true
		}
		if strings.Contains(c.Name, "Staging → Media Hardlink") && c.Status == "ok" {
			seenHL = true
		}
	}
	if !seenMain || !seenAct || !seenHL {
		t.Fatalf("missing expected doctor checks: main=%v act=%v hl=%v checks=%+v", seenMain, seenAct, seenHL, rep.Checks)
	}
}

func TestDoctorWALAndMediaBinaryChecksAndCheckpoint(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	rep := diagnostics.RunDoctorWithPaths(context.Background(), dbm, dir, "", "", 5.0)
	seenWAL, seenFF := false, false
	for _, c := range rep.Checks {
		if c.Name == "SQLite WAL Checkpoint Health" {
			seenWAL = true
		}
		if c.Name == "FFmpeg & FFprobe Media Engine" {
			seenFF = true
		}
	}
	if !seenWAL || !seenFF {
		t.Fatalf("expected WAL & FFmpeg checks in doctor report, got %+v", rep.Checks)
	}

	res := diagnostics.CheckpointWAL(context.Background(), dbm)
	if res["ok"] != true {
		t.Fatalf("expected ok=true from CheckpointWAL, got %+v", res)
	}
}
