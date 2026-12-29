package api

import (
	"context"
	"crypto/sha1"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/torrent"
)

// testProviderHost is the news server every test provider points at; it never resolves.
const testProviderHost = "news.example.invalid"

// HoldBuiltInUsenetForTest adds a built-in Usenet provider and holds its engine, so grabbed
// jobs stay queued (paused) without contacting the provider.
func HoldBuiltInUsenetForTest(t *testing.T, dl *downloads.Service, name string) downloads.ClientConfig {
	t.Helper()
	ctx := context.Background()
	dl.SetNativeStagingDir(t.TempDir())
	c, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: name, Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://" + testProviderHost + ":563",
		Username: "user", Secret: "provider-secret", Category: "vibarr",
	})
	if err != nil {
		t.Fatalf("add built-in Usenet provider: %v", err)
	}
	if _, err := dl.ControlBulk(ctx, c.ID, "pause_all"); err != nil {
		t.Fatalf("hold the built-in Usenet engine: %v", err)
	}
	t.Cleanup(dl.Close)
	return c
}

// QueueHeldNZBForTest grabs a one-file NZB for release into the held built-in Usenet engine
// and returns the job's external ID.
func QueueHeldNZBForTest(t *testing.T, dl *downloads.Service, release string, target downloads.DownloadTarget) string {
	t.Helper()
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p@example.invalid" date="1700000000" subject="&quot;`+release+`.mkv&quot; yEnc (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1024" number="1">seg1@example.invalid</segment></segments></file></nzb>`)
	}))
	t.Cleanup(nzbSrv.Close)
	_, disp, err := dl.Grab(context.Background(), downloads.GrabInput{
		Target: target, ReleaseTitle: release, Link: nzbSrv.URL + "/get.nzb", Protocol: "usenet", SizeBytes: 1024,
	})
	if err != nil {
		t.Fatalf("grab %s: %v", release, err)
	}
	if !disp.Dispatched || disp.ExternalID == "" {
		t.Fatalf("grab %s was not handed to the built-in Usenet engine: %+v", release, disp)
	}
	return disp.ExternalID
}

// BreakBuiltInUsenetStagingForTest makes every built-in Usenet provider turn a download down:
// the Staging folder cannot be created.
func BreakBuiltInUsenetStagingForTest(t *testing.T, dl *downloads.Service) {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dl.SetNativeStagingDir(filepath.Join(blocker, "staging"))
}

// AddBuiltInTorrentRowForTest registers the built-in torrent downloader without starting its engine.
func AddBuiltInTorrentRowForTest(t *testing.T, dbm *db.Manager) int64 {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := dbm.Main.Exec(
		"INSERT INTO download_clients (name, kind, base_url, category, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', 'vibarr', 1, ?, ?)",
		now, now)
	if err != nil {
		t.Fatalf("add built-in torrent client: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// PrepareBuiltInTorrentForTest turns on the built-in torrent engine (offline: its VPN check
// fails) and places the data of a one-file torrent in staging/torrents/<hash>/, so a grab of the
// returned .torrent completes after its check without any peers. The settings staging_dir must
// already point at staging.
func PrepareBuiltInTorrentForTest(t *testing.T, dl *downloads.Service, staging, file string, content []byte) (torrentFile []byte, hash string) {
	t.Helper()
	ctx := context.Background()
	dl.SetBuiltInTorrentConfigDir(filepath.Join(filepath.Dir(staging), "torrent-config"))
	dl.SetBuiltInTorrentVPNCheck(func(context.Context) (bool, string) { return false, "test VPN is down" })
	t.Cleanup(func() { dl.CloseWithTimeout(10 * time.Second) })
	cfg := dl.TorrentSettings(ctx)
	cfg.Enabled, cfg.ListenPort = true, 0
	if _, err := dl.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatalf("turn on the built-in torrent engine: %v", err)
	}

	const pieceLen = 16 << 10
	var pieces []byte
	for off := 0; off < len(content); off += pieceLen {
		h := sha1.Sum(content[off:min(off+pieceLen, len(content))])
		pieces = append(pieces, h[:]...)
	}
	data, err := torrent.Encode(map[string]any{"info": map[string]any{
		"name": file, "length": int64(len(content)), "piece length": int64(pieceLen), "pieces": string(pieces),
	}})
	if err != nil {
		t.Fatal(err)
	}
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash = mi.InfoHash.Hex()
	dataDir := filepath.Join(staging, "torrents", hash)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, file), content, 0o644); err != nil {
		t.Fatal(err)
	}
	return data, hash
}

// WaitBuiltInTorrentFinishedForTest waits until the built-in torrent with this hash reports
// itself finished.
func WaitBuiltInTorrentFinishedForTest(t *testing.T, dl *downloads.Service, hash string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		completed, _ := dl.PollCompleted(context.Background())
		for _, c := range completed {
			if c.ExternalID == hash && !c.Failed {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the built-in torrent never finished its check")
}
