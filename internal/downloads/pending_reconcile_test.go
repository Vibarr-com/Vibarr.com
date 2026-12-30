package downloads_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func insertDownloadRow(t *testing.T, dbm *db.Manager, release, state, client, updated string) int64 {
	t.Helper()
	var id int64
	if err := dbm.Main.QueryRow(
		"INSERT INTO downloads (release_title, protocol, state, client_name, dispatched, created_at, updated_at) VALUES (?, 'usenet', ?, ?, 1, ?, ?) RETURNING id",
		release, state, client, updated, updated,
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func downloadState(t *testing.T, dbm *db.Manager, id int64) (string, string) {
	t.Helper()
	var state, lastErr string
	if err := dbm.Main.QueryRow("SELECT state, COALESCE(last_error, '') FROM downloads WHERE id = ?", id).Scan(&state, &lastErr); err != nil {
		t.Fatal(err)
	}
	return state, lastErr
}

func TestStrandedPendingDispatchIsSettledOnStart(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	stranded := insertDownloadRow(t, dbm, "Stranded.Release.1080p", "pending_dispatch", "Home NZB", old)
	grabbed := insertDownloadRow(t, dbm, "Grabbed.Release.1080p", "grabbed", "Home NZB", old)
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	dbm, err = db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	_ = downloads.NewService(dbm)

	state, lastErr := downloadState(t, dbm, stranded)
	if state != "dispatch_unknown" || !strings.Contains(lastErr, "Home NZB") {
		t.Fatalf("stranded intent after start = %q %q, want dispatch_unknown naming the client", state, lastErr)
	}
	if state, _ := downloadState(t, dbm, grabbed); state != "grabbed" {
		t.Fatalf("a dispatched download changed state on start: %q", state)
	}
}

func TestReconcilePendingDispatchLeavesFreshIntentsAlone(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	fresh := insertDownloadRow(t, dbm, "Fresh.Release.720p", "pending_dispatch", "", now.Format(time.RFC3339Nano))
	stale := insertDownloadRow(t, dbm, "Stale.Release.720p", "pending_dispatch", "", now.Add(-10*time.Minute).Format(time.RFC3339Nano))
	garbled := insertDownloadRow(t, dbm, "Garbled.Release.720p", "pending_dispatch", "", "not a time")

	n, err := svc.ReconcilePendingDispatch(ctx, now.Add(-time.Minute))
	if err != nil || n != 2 {
		t.Fatalf("ReconcilePendingDispatch = %d, %v; want 2 settled", n, err)
	}
	if state, _ := downloadState(t, dbm, fresh); state != "pending_dispatch" {
		t.Fatalf("an intent still inside the window was settled: %q", state)
	}
	for _, id := range []int64{stale, garbled} {
		if state, lastErr := downloadState(t, dbm, id); state != "dispatch_unknown" || !strings.Contains(lastErr, "the download client") {
			t.Fatalf("row %d = %q %q, want dispatch_unknown", id, state, lastErr)
		}
	}
	if n, err := svc.ReconcilePendingDispatch(ctx, now.Add(-time.Minute)); err != nil || n != 0 {
		t.Fatalf("second pass = %d, %v; want nothing left to settle", n, err)
	}
}

func TestGrabBlocksDuplicateWhenDispatchUnknownOrPending(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = insertDownloadRow(t, dbm, "Uncertain.Release.1080p", "dispatch_unknown", "SABnzbd", now)
	_ = insertDownloadRow(t, dbm, "Inflight.Release.1080p", "pending_dispatch", "SABnzbd", now)

	for _, title := range []string{"Uncertain.Release.1080p", "Inflight.Release.1080p"} {
		_, _, err := svc.Grab(ctx, downloads.GrabInput{
			ReleaseTitle: title,
			Protocol:     "usenet",
			Link:         "https://indexer.example/get?id=1",
		})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "already") {
			t.Fatalf("Grab(%q) = %v, want duplicate rejection", title, err)
		}
	}
}
