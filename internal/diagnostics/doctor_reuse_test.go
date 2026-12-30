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

func checkNamed(t *testing.T, rep diagnostics.DoctorReport, namePart string) diagnostics.CheckResult {
	t.Helper()
	for _, c := range rep.Checks {
		if strings.Contains(c.Name, namePart) {
			return c
		}
	}
	t.Fatalf("no %q check in %+v", namePart, rep.Checks)
	return diagnostics.CheckResult{}
}

// The report is fetched on every dashboard refresh. A second report straight after a passing one must
// not write probe files to the staging and media folders again.
func TestDoctorDoesNotRepeatAPassingHardlinkProbe(t *testing.T) {
	dir := t.TempDir()
	staging, media := filepath.Join(dir, "staging"), filepath.Join(dir, "media")
	for _, d := range []string{staging, media} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	if c := checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5), "Hardlink"); c.Status != "ok" {
		t.Fatalf("first probe: %+v", c)
	}
	// With the staging folder gone a new probe could only fail, so an ok result proves none ran.
	if err := os.RemoveAll(staging); err != nil {
		t.Fatal(err)
	}
	if c := checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5), "Hardlink"); c.Status != "ok" {
		t.Fatalf("second report probed the folders again: %+v", c)
	}

	// Other folders are always probed, and a failing result is never reused.
	otherStaging := filepath.Join(dir, "staging2")
	if c := checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, otherStaging, media, 5), "Hardlink"); c.Status == "ok" {
		t.Fatalf("missing staging folder reported ok: %+v", c)
	}
	if err := os.MkdirAll(otherStaging, 0o755); err != nil {
		t.Fatal(err)
	}
	if c := checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, otherStaging, media, 5), "Hardlink"); c.Status != "ok" {
		t.Fatalf("repaired folder still reported as failing: %+v", c)
	}
}

// Two reports in a row read the database files once: the second reuses the first's passing result.
func TestDoctorReusesARecentIntegrityPass(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	dbm, err := db.Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO titles (media_type, title, overview, created_at, updated_at) SELECT 'movie', 'T', hex(randomblob(2000)), 'now', 'now' FROM (SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4), (SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4), (SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4)"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}

	if c := checkNamed(t, diagnostics.RunDoctor(ctx, dbm, dir, 5), "Main DB Integrity"); c.Status != "ok" {
		t.Fatalf("first report: %+v", c)
	}
	fi, err := os.Stat(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(mainPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(strings.Repeat("\xA5", 64*1024)), fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if c := checkNamed(t, diagnostics.RunDoctor(ctx, dbm, dir, 5), "Main DB Integrity"); c.Status != "ok" {
		t.Fatalf("second report read the files again instead of reusing the pass: %+v", c)
	}
	// An explicit check finds the damage, and the report then shows it.
	if rep := dbm.CheckIntegrity(ctx); rep.MainProblem == "" {
		t.Fatal("explicit check missed the damage")
	}
	if c := checkNamed(t, diagnostics.RunDoctor(ctx, dbm, dir, 5), "Main DB Integrity"); c.Status != "error" {
		t.Fatalf("report after a failed check: %+v", c)
	}
}
