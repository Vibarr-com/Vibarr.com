package downloads_test

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/torrent"
)

func builtInTorrentService(t *testing.T, mode string) (*downloads.Service, *db.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	staging := filepath.Join(dir, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for k, v := range map[string]string{"staging_dir": `"` + staging + `"`, "download_mode": `"` + mode + `"`} {
		if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, ?)", k, v, now); err != nil {
			t.Fatal(err)
		}
	}
	svc := downloads.NewService(dbm)
	svc.SetBuiltInTorrentConfigDir(filepath.Join(dir, "config"))
	svc.SetBuiltInTorrentVPNCheck(func(context.Context) (bool, string) { return false, "test VPN is down" })
	t.Cleanup(func() { svc.CloseWithTimeout(10 * time.Second) })
	return svc, dbm, staging
}

func singleFileTorrent(t *testing.T, name string, content []byte) ([]byte, string) {
	t.Helper()
	const pieceLen = 16 << 10
	var pieces []byte
	for off := 0; off < len(content); off += pieceLen {
		h := sha1.Sum(content[off:min(off+pieceLen, len(content))])
		pieces = append(pieces, h[:]...)
	}
	data, err := torrent.Encode(map[string]any{"info": map[string]any{
		"name": name, "length": int64(len(content)), "piece length": int64(pieceLen), "pieces": string(pieces),
	}})
	if err != nil {
		t.Fatal(err)
	}
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	return data, mi.InfoHash.Hex()
}

func findQueueItem(items []downloads.LiveQueueItem, hash string) (downloads.LiveQueueItem, bool) {
	for _, it := range items {
		if it.ExternalID == hash {
			return it, true
		}
	}
	return downloads.LiveQueueItem{}, false
}

func TestBuiltInTorrentSettingsDefaultsAndValidation(t *testing.T) {
	svc, _, staging := builtInTorrentService(t, "usenet")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	if cfg.Enabled || !cfg.RequireVPN || cfg.ListenPort != 51413 || cfg.DefaultSeedRatio != 1.5 {
		t.Fatalf("Usenet-only installs must start with the engine off and VPN required: %+v", cfg)
	}
	bad := cfg
	bad.ListenPort = 22
	if _, err := svc.SaveTorrentSettings(ctx, bad); err == nil {
		t.Fatal("a privileged listen port must be refused")
	}
	bad = cfg
	bad.SaveDir = t.TempDir()
	if _, err := svc.SaveTorrentSettings(ctx, bad); err == nil {
		t.Fatal("a save folder outside Staging must be refused")
	}
	good := cfg
	good.SaveDir = filepath.Join(staging, "torrents-in")
	good.UploadLimitKBps = 500
	if _, err := svc.SaveTorrentSettings(ctx, good); err != nil {
		t.Fatal(err)
	}
	if got := svc.TorrentSettings(ctx); got.SaveDir != good.SaveDir || got.UploadLimitKBps != 500 {
		t.Fatalf("settings did not persist: %+v", got)
	}
	if st := svc.BuiltInTorrent(ctx).Stats(); st.Enabled || st.Running {
		t.Fatalf("Usenet-only mode must keep the engine off: %+v", st)
	}
}

func TestBuiltInTorrentGrabQueueControlAndImportHandoff(t *testing.T) {
	svc, _, staging := builtInTorrentService(t, "torrent")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	if !cfg.Enabled {
		t.Fatal("torrent mode must turn the engine on by default")
	}
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	clients, err := svc.ListClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var client downloads.ClientConfig
	for _, c := range clients {
		if c.Kind == downloads.ClientKindVibarrTorrent {
			client = c
		}
	}
	if client.ID == 0 || client.BaseURL != "vibarr://torrent" || client.Protocol != "torrent" {
		t.Fatalf("turning the engine on must add the built-in torrent client: %+v", clients)
	}
	if _, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Second", Kind: downloads.ClientKindVibarrTorrent, BaseURL: "x"}); !errors.Is(err, downloads.ErrBuiltInTorrentClientExists) {
		t.Fatalf("a second built-in torrent client must be refused, got %v", err)
	}

	content := []byte(strings.Repeat("vibarr built-in torrent test data ", 2000))
	data, hash := singleFileTorrent(t, "Test.Movie.2024.1080p.mkv", content)
	if err := os.MkdirAll(filepath.Join(staging, "torrents", hash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "torrents", hash, "Test.Movie.2024.1080p.mkv"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	indexer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(data)
	}))
	defer indexer.Close()

	item, dispatch, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Test.Movie.2024.1080p", Link: indexer.URL + "/dl?id=1", Protocol: "torrent", SizeBytes: int64(len(content))})
	if err != nil {
		t.Fatal(err)
	}
	if !dispatch.Dispatched || dispatch.ClientKind != downloads.ClientKindVibarrTorrent || dispatch.ExternalID != hash || item.ExternalID != hash {
		t.Fatalf("grab did not reach the built-in engine: %+v", dispatch)
	}
	var done downloads.CompletedDownload
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && done.ExternalID == "" {
		completed, _ := svc.PollCompleted(ctx)
		for _, c := range completed {
			if c.ExternalID == hash && !c.Failed {
				done = c
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if done.ExternalID == "" || done.OutputPath != filepath.Join(staging, "torrents", hash, "Test.Movie.2024.1080p.mkv") ||
		done.Kind != downloads.ClientKindVibarrTorrent || done.SizeBytes != int64(len(content)) {
		t.Fatalf("finished torrent must be handed to import with its staging path: %+v", done)
	}

	magnetHash := strings.Repeat("ab", 20)
	_, md, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Other.Show.S01E01", Link: "magnet:?xt=urn:btih:" + magnetHash + "&dn=Other.Show.S01E01", Protocol: "torrent"})
	if err != nil || md.ExternalID != magnetHash {
		t.Fatalf("magnet grab failed: %+v %v", md, err)
	}
	items, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("queue poll errors: %v", errs)
	}
	q, ok := findQueueItem(items, magnetHash)
	if !ok || q.Kind != downloads.ClientKindVibarrTorrent || q.Protocol != "torrent" || q.State != "downloading" || !strings.Contains(q.Status, "VPN") {
		t.Fatalf("magnet must show in the queue waiting for the VPN: %+v", q)
	}
	if seed, ok := findQueueItem(items, hash); !ok || seed.State != "seeding" || seed.ProgressPct != 100 {
		t.Fatalf("finished torrent must show as seeding: %+v", seed)
	}

	control := func(action string) error {
		_, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: client.ID, ExternalID: magnetHash, Action: action, Priority: "high"})
		return err
	}
	if err := control("pause"); err != nil {
		t.Fatal(err)
	}
	items, _ = svc.PollLiveQueues(ctx)
	if q, _ := findQueueItem(items, magnetHash); q.State != "paused" || !q.Paused {
		t.Fatalf("pause did not take: %+v", q)
	}
	if err := control("resume"); err != nil {
		t.Fatal(err)
	}
	items, _ = svc.PollLiveQueues(ctx)
	if q, _ := findQueueItem(items, magnetHash); q.State != "downloading" {
		t.Fatalf("resume did not take: %+v", q)
	}
	if err := control("priority"); !errors.Is(err, downloads.ErrUnsupportedAction) {
		t.Fatalf("priority must be reported as unsupported, got %v", err)
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: client.ID, ExternalID: "all", Action: "pause"}); err == nil {
		t.Fatal("a non-hash external id must be refused")
	}

	if err := svc.RemoveFromClient(ctx, client.ID, hash, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(staging, "torrents", hash)); !os.IsNotExist(err) {
		t.Fatal("remove with delete files must delete the downloaded data")
	}
	if err := svc.RemoveFromClient(ctx, client.ID, hash, true); err != nil {
		t.Fatalf("removing an already removed torrent must succeed quietly, got %v", err)
	}
	items, _ = svc.PollLiveQueues(ctx)
	if _, ok := findQueueItem(items, hash); ok {
		t.Fatal("a removed torrent must leave the queue")
	}

	if !svc.CloseWithTimeout(10 * time.Second) {
		t.Fatal("shutdown did not finish")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(staging), "config", "torrent_state.json")); err != nil {
		t.Fatalf("shutdown must save the resume state: %v", err)
	}
}

func TestBuiltInTorrentCleanedUpAfterSeedingAndImport(t *testing.T) {
	svc, dbm, staging := builtInTorrentService(t, "torrent")
	ctx := context.Background()
	content := []byte(strings.Repeat("finished and imported torrent data ", 2000))
	data, hash := singleFileTorrent(t, "Done.Movie.2023.1080p.mkv", content)
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(staging, "torrents", hash)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "Done.Movie.2023.1080p.mkv"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(filepath.Dir(staging), "config")
	if err := os.MkdirAll(filepath.Join(configDir, "torrent_meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "torrent_meta", hash+".info"), mi.InfoBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	have := make([]byte, (mi.NumPieces()+7)/8)
	for i := 0; i < mi.NumPieces(); i++ {
		have[i/8] |= 0x80 >> (i % 8)
	}
	state, _ := json.Marshal(map[string]any{"version": 1, "torrents": []map[string]any{{
		"info_hash": hash, "name": mi.Name, "save_dir": staging, "have": base64.StdEncoding.EncodeToString(have),
		"added_at": time.Now().Unix(), "completed_at": time.Now().Unix(), "seed_seconds": 90000, "stopped": true,
	}}})
	if err := os.WriteFile(filepath.Join(configDir, "torrent_state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := svc.TorrentSettings(ctx)
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	indexer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(data)
	}))
	defer indexer.Close()
	if _, d, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Done.Movie.2023.1080p", Link: indexer.URL + "/dl?id=7", Protocol: "torrent"}); err != nil || d.ExternalID != hash {
		t.Fatalf("grab failed: %+v %v", d, err)
	}

	polled := func() bool {
		completed, _ := svc.PollCompleted(ctx)
		for _, c := range completed {
			if c.ExternalID == hash {
				return true
			}
		}
		return false
	}
	if !polled() {
		t.Fatal("a finished torrent waiting for import must be handed to import")
	}
	if _, err := os.Stat(folder); err != nil {
		t.Fatalf("files must stay until the download is imported: %v", err)
	}
	if _, err := dbm.Main.Exec("UPDATE downloads SET state = 'imported' WHERE lower(external_id) = ?", hash); err != nil {
		t.Fatal(err)
	}
	if polled() {
		t.Fatal("an imported torrent that finished seeding must not be handed to import again")
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("an imported torrent that finished seeding must have its staging files deleted")
	}
	if _, err := svc.BuiltInTorrent(ctx).Get(hash); !errors.Is(err, torrent.ErrNotFound) {
		t.Fatalf("an imported torrent that finished seeding must leave the engine, got %v", err)
	}
}

func TestBuiltInTorrentExternalIDValidation(t *testing.T) {
	if err := downloads.ValidateExternalID(downloads.ClientKindVibarrTorrent, strings.Repeat("a", 40)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Repeat("a", 64), "all", "a|b", strings.Repeat("g", 40)} {
		if downloads.ValidateExternalID(downloads.ClientKindVibarrTorrent, bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if downloads.ProtocolForKind(downloads.ClientKindVibarrTorrent) != "torrent" {
		t.Fatal("the built-in torrent client must route torrents")
	}
}
