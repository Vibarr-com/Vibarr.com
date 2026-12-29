package downloads_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// A release grabbed while no downloader was switched on is only kept as a note: nothing can send
// it later. Once a downloader of that kind is switched on, the note must end and the movie go
// back to "missing" so it is searched and sent for real, instead of staying "grabbed" for ever.
func TestGrabsWithoutADownloaderAreReleasedWhenOneIsSwitchedOn(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	newSlot := func(title string) (int64, int64) {
		t.Helper()
		var movieID, slotID int64
		if err := dbm.Main.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', ?, 1963, ?, ?) RETURNING id", title, now, now).Scan(&movieID); err != nil {
			t.Fatal(err)
		}
		if err := dbm.Main.QueryRow("INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'HD', 'grabbed', ?, ?) RETURNING id", movieID, now, now).Scan(&slotID); err != nil {
			t.Fatal(err)
		}
		return movieID, slotID
	}
	slotStatus := func(id int64) string {
		t.Helper()
		var st string
		if err := dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	usenetMovie, usenetSlot := newSlot("Charade")
	torrentMovie, torrentSlot := newSlot("Detour")
	usenetDL, disp, err := svc.Grab(ctx, downloads.GrabInput{
		Target: downloads.DownloadTarget{TitleID: &usenetMovie, SlotID: usenetSlot}, ReleaseTitle: "Charade.1963.1080p.BluRay",
		Link: "https://idx.example.invalid/get?id=1", Protocol: "usenet",
	})
	if err != nil || disp.Dispatched {
		t.Fatalf("grab without a downloader: disp=%+v err=%v", disp, err)
	}
	torrentDL, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &torrentMovie, SlotID: torrentSlot}, "Detour.1945.1080p.BluRay", "torrent")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p"}); err != nil {
		t.Fatal(err)
	}

	if state, lastErr := downloadState(t, dbm, usenetDL.ID); state != "failed" || lastErr == "" {
		t.Fatalf("usenet grab kept as a note after a provider was added: %q %q", state, lastErr)
	}
	if st := slotStatus(usenetSlot); st != "missing" {
		t.Fatalf("usenet slot = %q, want missing so it is searched again", st)
	}
	if state, _ := downloadState(t, dbm, torrentDL.ID); state != "grabbed" {
		t.Fatalf("a torrent note was ended by adding a Usenet provider: %q", state)
	}
	if st := slotStatus(torrentSlot); st != "grabbed" {
		t.Fatalf("torrent slot = %q, want it left alone", st)
	}
	var blocked int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM release_blocklist").Scan(&blocked)
	if blocked != 0 {
		t.Fatalf("a release was blocklisted although nothing was wrong with it")
	}
}

func TestGrabsWithoutADownloaderAreReleasedWhenOneIsReEnabled(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	c, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p"})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := svc.PatchClient(ctx, c.ID, downloads.PatchClientInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	dl, disp, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Charade.1963.1080p.BluRay", Link: "https://idx.example.invalid/get?id=1", Protocol: "usenet"})
	if err != nil || disp.Dispatched {
		t.Fatalf("grab with the provider off: disp=%+v err=%v", disp, err)
	}
	newName := "Renamed"
	if _, err := svc.PatchClient(ctx, c.ID, downloads.PatchClientInput{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	if state, _ := downloadState(t, dbm, dl.ID); state != "grabbed" {
		t.Fatalf("renaming a switched-off provider ended the note: %q", state)
	}
	on := true
	if _, err := svc.PatchClient(ctx, c.ID, downloads.PatchClientInput{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if state, _ := downloadState(t, dbm, dl.ID); state != "failed" {
		t.Fatalf("note kept after the provider was switched back on: %q", state)
	}
}

func TestGrabsWithoutADownloaderAreReleasedOnStartWhenOneIsOn(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Provider', 'vibarr_usenet', 'nntps://news.example.invalid:563', '', '', 'vibarr', 1, ?, ?)", old, old); err != nil {
		t.Fatal(err)
	}
	var note, torrentNote int64
	if err := dbm.Main.QueryRow("INSERT INTO downloads (release_title, protocol, state, dispatched, created_at, updated_at) VALUES ('Charade.1963.1080p.BluRay', 'usenet', 'grabbed', 0, ?, ?) RETURNING id", old, old).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRow("INSERT INTO downloads (release_title, protocol, state, dispatched, created_at, updated_at) VALUES ('Detour.1945.1080p.BluRay', 'torrent', 'grabbed', 0, ?, ?) RETURNING id", old, old).Scan(&torrentNote); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	dbm, err = db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	_ = downloads.NewService(dbm)
	if state, _ := downloadState(t, dbm, note); state != "failed" {
		t.Fatalf("usenet note with a provider on after start = %q, want failed", state)
	}
	if state, _ := downloadState(t, dbm, torrentNote); state != "grabbed" {
		t.Fatalf("torrent note without a torrent client changed on start: %q", state)
	}
}
