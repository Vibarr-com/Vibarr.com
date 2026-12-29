package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestFailedAndEncryptedReleasesAutoBlocklistButADiskFullFailureDoesNot(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	d1, err := dl.CreateDownload(ctx, "DMCA.Movie.2025.2160p-BAD", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	d2, err := dl.CreateDownload(ctx, "Disk.Full.2025.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_bad000000001' WHERE id = ?", client.ID, d1.ID)
		_, _ = tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_full00000001' WHERE id = ?", client.ID, d2.ID)
		return nil
	})
	// One release with missing articles and one job stopped by a full disk on this machine.
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_bad000000001", Name: "DMCA.Movie.2025.2160p-BAD", Failed: true, FailReason: "incomplete Usenet download (40/200 missing articles, no PAR2 recovery blocks)"})
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_full00000001", Name: "Disk.Full.2025.1080p", Failed: true, FailReason: "write failed: no space left on device"})

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	rep, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep failed: %v", err)
	}
	if rep.Failed != 2 {
		t.Fatalf("expected 2 failed downloads in sweep, got %+v", rep)
	}

	// A release with missing articles is blocklisted so AutoHunt never re-grabs it in a loop.
	blockedBad, err := dl.IsReleaseBlocklisted(ctx, "DMCA.Movie.2025.2160p-BAD")
	if err != nil || !blockedBad {
		t.Fatalf("expected the failed release to be auto-blocklisted, got blocked=%v err=%v", blockedBad, err)
	}
	// A full disk on this machine is not the release's fault.
	blockedFull, err := dl.IsReleaseBlocklisted(ctx, "Disk.Full.2025.1080p")
	if err != nil || blockedFull {
		t.Fatalf("expected the disk-full failure NOT to be blocklisted, got blocked=%v err=%v", blockedFull, err)
	}

	// Encrypted archive caught by PickVideos MUST ALSO be auto-blocklisted.
	encDir := filepath.Join(stageDir, "Locked.Movie.2025.1080p")
	_ = os.MkdirAll(encDir, 0o755)
	_ = os.WriteFile(filepath.Join(encDir, "locked.zip"), buildEncryptedZIPFixture(t), 0o644)
	d3, err := dl.CreateDownload(ctx, "Locked.Movie.2025.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = imp.ImportOne(ctx, d3.ID, encDir)
	blockedEnc, err := dl.IsReleaseBlocklisted(ctx, "Locked.Movie.2025.1080p")
	if err != nil || !blockedEnc {
		t.Fatalf("expected encrypted archive release to be auto-blocklisted, got blocked=%v err=%v", blockedEnc, err)
	}
}
