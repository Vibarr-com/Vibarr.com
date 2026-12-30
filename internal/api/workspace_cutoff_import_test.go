package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestFinishedDownloadIsImportedBeforeItsProtocolIsTurnedOff(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`)
	resp.Body.Close()
	ck := resp.Cookies()

	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	media := filepath.Join(root, "media")
	for _, d := range []string{staging, media} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const release = "Fresh.2021.1080p.BluRay.x264-GRP"
	// A minimal Matroska header followed by filler: enough to pass the importer's check that the
	// file is a real video and not a stub.
	payload := make([]byte, 2<<20)
	copy(payload[0:], []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88})
	copy(payload[8:], []byte("matroska"))
	copy(payload[24:], []byte{0x18, 0x53, 0x80, 0x67, 0xFF})
	payload[len(payload)-1] = 0x42

	stagingJSON, _ := json.Marshal(staging)
	mediaJSON, _ := json.Marshal(media)
	if code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"staging_dir":`+string(stagingJSON)+`,"media_dir":`+string(mediaJSON)+`}`); code != http.StatusOK {
		t.Fatalf("set folders: %d %v", code, body)
	}
	code, movie := doOwner(t, ts, ck, "POST", "/api/v1/movies", `{"title":"Fresh","year":2021,"slots":[{"label":"1080p","profile":"1080p-direct"}]}`)
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("add movie: %d %v", code, movie)
	}
	var titleID, slotID int64
	if err := dbm.Main.QueryRow("SELECT id FROM titles WHERE title = 'Fresh'").Scan(&titleID); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRow("SELECT id FROM slots WHERE title_id = ?", titleID).Scan(&slotID); err != nil {
		t.Fatal(err)
	}

	// A sweep is busy while the torrent finishes and the owner switches torrents off.
	releaseSweep := srv.Importer().HoldSweepForTest()
	defer releaseSweep()

	// A built-in torrent for the movie that has already finished downloading.
	dl := srv.Downloads()
	torrentFile, hash := api.PrepareBuiltInTorrentForTest(t, dl, staging, release+".mkv", payload)
	torSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(torrentFile)
	}))
	t.Cleanup(torSrv.Close)
	if _, disp, err := dl.Grab(context.Background(), downloads.GrabInput{
		Target:       downloads.DownloadTarget{TitleID: &titleID, SlotID: slotID},
		ReleaseTitle: release, Link: torSrv.URL + "/dl", Protocol: "torrent", SizeBytes: int64(len(payload)),
	}); err != nil || disp.ExternalID != hash {
		t.Fatalf("torrent grab: %+v err %v", disp, err)
	}
	api.WaitBuiltInTorrentFinishedForTest(t, dl, hash)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(filepath.Join(staging, "torrents", hash, release+".mkv"), old, old)
	seedRow(t, dbm, "UPDATE slots SET status = 'grabbed' WHERE id = ?", slotID)

	time.AfterFunc(300*time.Millisecond, releaseSweep)
	code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"usenet","confirm_stop":true}`)
	if code != http.StatusOK {
		t.Fatalf("switch torrents off: %d %v", code, body)
	}

	var state, lastErr, slotStatus, filePath string
	_ = dbm.Main.QueryRow("SELECT state, last_error FROM downloads WHERE external_id = ?", hash).Scan(&state, &lastErr)
	_ = dbm.Main.QueryRow("SELECT status, file_path FROM slots WHERE id = ?", slotID).Scan(&slotStatus, &filePath)
	if state != "imported" {
		t.Fatalf("a download that had already finished must be imported, not stopped: state=%q last_error=%q", state, lastErr)
	}
	if slotStatus != "available" || filePath == "" {
		t.Fatalf("the movie must be available after the switch: status=%q file=%q", slotStatus, filePath)
	}
	if _, err := os.Stat(filepath.Join(media, filepath.FromSlash(filePath))); err != nil {
		t.Fatalf("the imported file must be in the library: %v", err)
	}
}
