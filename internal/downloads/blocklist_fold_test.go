package downloads_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestIsReleaseBlocklistedFoldsNonASCIICase(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := downloads.NewService(dbm)
	ctx := context.Background()

	for _, title := range []string{"AMÉLIE.2001.1080p.BluRay-GRP", " 100%_Wolf.2020.720p\t"} {
		if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO release_blocklist (release_title, created_at) VALUES (?, '2026-01-01T00:00:00Z')", title); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]bool{
		"Amélie.2001.1080p.BluRay-GRP": true,
		"amélie.2001.1080p.bluray-grp": true,
		"Amelie.2001.1080p.BluRay-GRP": false,
		"Amália.2001.1080p.BluRay-GRP": false,
		"100%_wolf.2020.720P":          true,
		"100ab_Wolf.2020.720p":         false,
		"AMÉLIE.2001.1080p":            false,
	}
	for title, want := range cases {
		got, err := svc.IsReleaseBlocklisted(ctx, title)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("IsReleaseBlocklisted(%q) = %v, want %v", title, got, want)
		}
	}
}
