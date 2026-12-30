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

// Right after setup neither the staging nor the media folder exists yet. The report must say the
// folders are not set up yet instead of warning about a folder the user never chose.
func TestDoctorFreshInstallReportsFoldersNotSetUpYet(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	staging, media := filepath.Join(dir, "fresh-staging"), filepath.Join(dir, "fresh-media")
	c := checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5), "Hardlink")
	if c.Status != "info" || !strings.Contains(c.Detail, "not set up yet") {
		t.Fatalf("fresh install: want info \"not set up yet\", got %+v", c)
	}

	// Once the media folder exists, a missing staging folder is a real problem again.
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	c = checkNamed(t, diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5), "Hardlink")
	if c.Status != "warn" {
		t.Fatalf("missing staging with a media folder: want warn, got %+v", c)
	}
}

// A fresh install has never created its library or download folder. The finish screen of setup must
// not greet the owner with red "missing or unmounted" errors for folders they have not chosen yet;
// once the library holds titles, the same missing folders are real errors again.
func TestDoctorFreshInstallMountChecksAreNotErrors(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	staging, media := filepath.Join(dir, "fresh-staging"), filepath.Join(dir, "fresh-media")
	rep := diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5)
	for _, name := range []string{"Media Library Mount", "Download Staging Mount"} {
		c := checkNamed(t, rep, name)
		if c.Status != "info" || !strings.Contains(c.Detail, "not chosen yet") {
			t.Fatalf("fresh install %s: want info \"not chosen yet\", got %+v", name, c)
		}
	}

	if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Film', 2020, 'now', 'now')"); err != nil {
		t.Fatal(err)
	}
	rep = diagnostics.RunDoctorWithPaths(ctx, dbm, dir, staging, media, 5)
	for _, name := range []string{"Media Library Mount", "Download Staging Mount"} {
		if c := checkNamed(t, rep, name); c.Status != "error" {
			t.Fatalf("library with titles %s: want error, got %+v", name, c)
		}
	}
}
