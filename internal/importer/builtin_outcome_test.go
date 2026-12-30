package importer

import (
	"context"
	"crypto/sha1"
	"encoding/json"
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

// builtInUsenet adds a built-in Usenet provider whose engine keeps its state under staging.
// No test connects to the provider.
func builtInUsenet(t *testing.T, dl *downloads.Service, staging string) downloads.ClientConfig {
	t.Helper()
	dl.SetNativeStagingDir(staging)
	t.Cleanup(dl.Close)
	c, err := dl.AddClient(context.Background(), downloads.AddClientInput{
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// storeOutcome records a finished built-in Usenet job the way the engine does, so the next
// engine start reports it as completed or failed.
func storeOutcome(t *testing.T, staging string, c downloads.CompletedDownload) {
	t.Helper()
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.Kind = downloads.ClientKindVibarrUsenet
	raw, err := json.Marshal(struct {
		downloads.CompletedDownload
		FinishedAt int64 `json:"finished_at"`
	}{c, 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, c.ExternalID+".done.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// finishedBuiltInTorrent grabs a single-file torrent whose data is already in Staging, so the
// built-in engine completes it after its check without any peer, and waits until it is reported
// finished. It returns the download row the grab created.
func finishedBuiltInTorrent(t *testing.T, dl *downloads.Service, dbm *db.Manager, staging, release, file string, content []byte) downloads.DownloadItem {
	t.Helper()
	ctx := context.Background()
	for k, v := range map[string]string{"staging_dir": staging, "download_mode": "torrent"} {
		raw, _ := json.Marshal(v)
		if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, 't') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json", k, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	dl.SetBuiltInTorrentConfigDir(filepath.Join(filepath.Dir(staging), "config"))
	dl.SetBuiltInTorrentVPNCheck(func(context.Context) (bool, string) { return false, "test VPN is down" })
	t.Cleanup(func() { dl.CloseWithTimeout(10 * time.Second) })
	cfg := dl.TorrentSettings(ctx)
	cfg.Enabled, cfg.ListenPort = true, 0
	if _, err := dl.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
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
	hash := mi.InfoHash.Hex()
	dataDir := filepath.Join(staging, "torrents", hash)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, file), content, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(data)
	}))
	defer idx.Close()
	item, disp, err := dl.Grab(ctx, downloads.GrabInput{ReleaseTitle: release, Link: idx.URL + "/dl", Protocol: "torrent", SizeBytes: int64(len(content))})
	if err != nil || disp.ExternalID != hash {
		t.Fatalf("torrent grab: %+v err %v", disp, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		completed, _ := dl.PollCompleted(ctx)
		for _, c := range completed {
			if c.ExternalID == hash && !c.Failed {
				return item
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the built-in torrent never finished its check")
	return item
}
