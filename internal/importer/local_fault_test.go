package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestFailureCausedByThisInstallDoesNotBlocklistTheRelease(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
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
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}

	track := func(release, extID string, localFault bool) int64 {
		t.Helper()
		item, cerr := dl.CreateDownload(ctx, release, "usenet")
		if cerr != nil {
			t.Fatal(cerr)
		}
		if werr := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Built-In', external_id = ? WHERE id = ?", client.ID, extID, item.ID)
			return e
		}); werr != nil {
			t.Fatal(werr)
		}
		outcome := fmt.Sprintf(`{"client_id":%d,"client_name":"Built-In","kind":"vibarr_usenet","external_id":%q,"name":%q,"output_path":%q,"failed":true,"fail_reason":"could not finish","local_fault":%t,"finished_at":1}`,
			client.ID, extID, release, filepath.Join(staging, release), localFault)
		if werr := os.WriteFile(filepath.Join(stateDir, extID+".done.json"), []byte(outcome), 0o600); werr != nil {
			t.Fatal(werr)
		}
		return item.ID
	}
	localID := track("Local.Fault.2021.1080p", "vibarr_nzb_local0000001", true)
	releaseID := track("Bad.Release.2021.1080p", "vibarr_nzb_release00001", false)

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return filepath.Join(dir, "media") },
	}, Options{})
	if _, err := imp.Sweep(ctx); err != nil {
		t.Fatal(err)
	}

	for _, id := range []int64{localID, releaseID} {
		got, gerr := dl.GetDownload(ctx, id)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if got.State != "failed" {
			t.Fatalf("download %d state = %q, want failed", id, got.State)
		}
	}
	blocked := func(release string) int {
		var n int
		if qerr := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE release_title = ?", release).Scan(&n); qerr != nil {
			t.Fatal(qerr)
		}
		return n
	}
	if n := blocked("Local.Fault.2021.1080p"); n != 0 {
		t.Fatalf("release blocklisted for a failure caused by this install (%d rows)", n)
	}
	if n := blocked("Bad.Release.2021.1080p"); n != 1 {
		t.Fatalf("a failed release should be blocklisted once, got %d rows", n)
	}
}
