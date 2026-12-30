package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestArchiveHealthDoesNotProtectFilesOfAFailedImport(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	for _, d := range []string{stateDir, mediaDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	dl := downloads.NewService(dbm)
	defer dl.Close()
	dl.SetNativeStagingDir(staging)
	client, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet,
		BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}

	jobFor := func(release, extID string) string {
		jobDir := filepath.Join(staging, release)
		if err := os.MkdirAll(jobDir, 0o755); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(jobDir, release+".mkv")
		if err := os.WriteFile(bad, []byte("<html>not a video</html>"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		_ = os.Chtimes(bad, old, old)
		outcome := fmt.Sprintf(`{"client_id":%d,"client_name":"Built-In","kind":"vibarr_usenet","external_id":%q,"name":%q,"output_path":%q,"size_bytes":24,"failed":false,"finished_at":%d}`,
			client.ID, extID, release, jobDir, time.Now().UnixNano())
		if err := os.WriteFile(filepath.Join(stateDir, extID+".done.json"), []byte(outcome), 0o600); err != nil {
			t.Fatal(err)
		}
		item, err := dl.CreateDownload(ctx, release, "usenet")
		if err != nil {
			t.Fatal(err)
		}
		_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Built-In', external_id = ?, dispatched = 1 WHERE id = ?", client.ID, extID, item.ID)
			return e
		})
		return fmt.Sprint(item.ID)
	}
	failedID := jobFor("Broken.Movie.2001.1080p-GRP", "vibarr_nzb_failed000001")
	jobFor("Waiting.Movie.2002.1080p-GRP", "vibarr_nzb_waits0000001")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET state = 'failed', last_error = 'corrupt' WHERE id = ?", failedID)
		return e
	})

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 60 * time.Second})
	rep, err := imp.ScanStagingHealth(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range rep.Findings {
		switch {
		case strings.HasPrefix(f.RelPath, "Broken.Movie"):
			seen["broken"] = true
			if f.Active {
				t.Fatalf("files of a failed import are shown as an active transfer: %+v", f)
			}
		case strings.HasPrefix(f.RelPath, "Waiting.Movie"):
			seen["waiting"] = true
			if !f.Active {
				t.Fatalf("files of a download still waiting for import must stay protected: %+v", f)
			}
		}
	}
	if !seen["broken"] || !seen["waiting"] {
		t.Fatalf("expected findings for both job folders, got %+v", rep.Findings)
	}
}
