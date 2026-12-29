package downloads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/torrent"
)

// seedlessTorrent grabs a torrent whose tracker answers that nobody has the complete file.
func seedlessTorrent(t *testing.T, cfg SwaparrConfig) (*Service, *db.Manager, string, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	svc := NewService(dbm)
	t.Cleanup(func() { svc.CloseWithTimeout(10 * time.Second) })
	svc.bt.engine = torrent.New(torrent.Options{
		AllowLocal: true, ListenHost: "127.0.0.1",
		DefaultSaveDir: func() string { return filepath.Join(dir, "staging") },
	})
	ctx := context.Background()
	tc := svc.TorrentSettings(ctx)
	tc.Enabled, tc.RequireVPN, tc.ListenPort = true, false, 0
	if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'download_mode', '\"torrent\"', '')"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveTorrentSettings(ctx, tc); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveSwaparrConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("d8:completei0e10:incompletei1e8:intervali1800e5:peers0:e"))
	}))
	t.Cleanup(tracker.Close)
	data, err := torrent.Encode(map[string]any{
		"announce": tracker.URL + "/announce",
		"info": map[string]any{
			"name": "Dead.Movie.2026.mkv", "length": int64(16 << 10), "piece length": int64(16 << 10), "pieces": strings.Repeat("x", 20),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := svc.BuiltInTorrent(ctx).AddTorrentBytes(data, torrent.AddOptions{Title: "Dead.Movie.2026", Category: "vibarr"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO downloads (client_id, release_title, protocol, external_id, state, created_at, updated_at) "+
		"SELECT id, 'Dead.Movie.2026', 'torrent', ?, 'downloading', '', '' FROM download_clients WHERE kind = 'vibarr_torrent'", st.InfoHash); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := svc.BuiltInTorrent(ctx).Get(st.InfoHash)
		if err == nil && got.State == "downloading" && got.TrackerPeers == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tracker never answered: %+v err %v", got, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	now := time.Now().UTC()
	svc.SetClockForTest(func() time.Time { return now })
	return svc, dbm, st.InfoHash, &now
}

func seedlessConfig() SwaparrConfig {
	return SwaparrConfig{
		Enabled: true, MaxStrikes: 3, MaxDownloadMin: 120, IgnoreAboveGB: 25,
		BlocklistOnRemove: true, RemoveFromClient: true, DeleteFilesOnRemove: true,
	}
}

func TestQueueGuardSwapsSeedlessTorrentWithoutASpeedFloor(t *testing.T) {
	svc, dbm, hash, now := seedlessTorrent(t, seedlessConfig())
	ctx := context.Background()

	if rep := svc.RunSwaparrSweep(ctx); rep.Checked != 1 || rep.Stalled != 0 {
		t.Fatalf("a new torrent must get time to find seeds: %+v", rep)
	}
	*now = now.Add(121 * time.Minute)
	for i := range 3 {
		rep := svc.RunSwaparrSweep(ctx)
		if want := i / 2; rep.Stalled != 1 || rep.Swapped != want {
			t.Fatalf("sweep %d: stalled=%d swapped=%d, want 1 and %d", i+1, rep.Stalled, rep.Swapped, want)
		}
		*now = now.Add(41 * time.Minute)
	}
	if _, err := svc.BuiltInTorrent(ctx).Get(hash); err == nil {
		t.Error("the dead torrent is still in the engine")
	}
	var state string
	var blocked int
	if err := dbm.Main.QueryRow("SELECT state, (SELECT COUNT(*) FROM release_blocklist WHERE release_title = 'Dead.Movie.2026') FROM downloads").Scan(&state, &blocked); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || blocked != 1 {
		t.Errorf("download state %q, blocklist rows %d, want failed and 1", state, blocked)
	}
}

func TestQueueGuardDryRunKeepsSeedlessTorrent(t *testing.T) {
	cfg := seedlessConfig()
	cfg.DryRun = true
	svc, _, hash, now := seedlessTorrent(t, cfg)
	ctx := context.Background()
	*now = now.Add(121 * time.Minute)
	for range 4 {
		if rep := svc.RunSwaparrSweep(ctx); rep.Stalled != 1 || rep.Swapped != 0 || rep.RemovedClient != 0 {
			t.Fatalf("dry run must only report: %+v", rep)
		}
		*now = now.Add(41 * time.Minute)
	}
	if _, err := svc.BuiltInTorrent(ctx).Get(hash); err != nil {
		t.Fatalf("dry run removed the torrent: %v", err)
	}
}

func TestQueueGuardKeepsSeedlessTorrentAddedByHand(t *testing.T) {
	svc, dbm, hash, now := seedlessTorrent(t, seedlessConfig())
	ctx := context.Background()
	if _, err := dbm.Main.Exec("DELETE FROM downloads"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(121 * time.Minute)
	for range 4 {
		if rep := svc.RunSwaparrSweep(ctx); rep.Checked != 1 || rep.Stalled != 0 || rep.RemovedClient != 0 {
			t.Fatalf("a torrent added by hand must be left to wait for seeds: %+v", rep)
		}
		*now = now.Add(41 * time.Minute)
	}
	if _, err := svc.BuiltInTorrent(ctx).Get(hash); err != nil {
		t.Fatalf("the torrent added by hand was removed: %v", err)
	}
}

func TestQueueGuardSeedlessTorrentStrikesRestartWhenDataArrives(t *testing.T) {
	cfg := seedlessConfig()
	cfg.MaxStrikes = 1
	svc, _, hash, now := seedlessTorrent(t, cfg)
	ctx := context.Background()
	sweep := func(progress float64) SwaparrSweepReport {
		t.Helper()
		live, _ := svc.PollLiveQueues(ctx)
		st, err := svc.BuiltInTorrent(ctx).Get(hash)
		if err != nil {
			t.Fatal(err)
		}
		st.Progress = progress
		own, err := svc.loadQueueOwnership(ctx)
		if err != nil {
			t.Fatal(err)
		}
		markSeedlessTorrents(live, own, []torrent.TorrentStatus{st}, *now, 2*time.Hour)
		rep := svc.EvaluateStalled(ctx, live, nil)
		*now = now.Add(121 * time.Minute)
		return rep
	}
	*now = now.Add(121 * time.Minute)
	for _, p := range []float64{0.10, 0.20, 0.30} {
		if rep := sweep(p); rep.Stalled != 1 || rep.Swapped != 0 {
			t.Fatalf("a torrent that still gains data was swapped at %.0f%%: %+v", p*100, rep)
		}
	}
	if rep := sweep(0.30); rep.Swapped != 1 {
		t.Fatalf("a torrent that stopped gaining data was kept: %+v", rep)
	}
}

func TestMarkSeedlessTorrents(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	old := now.Add(-3 * time.Hour).Unix()
	dead := torrent.TorrentStatus{InfoHash: "aa", State: "downloading", TotalBytes: 100, DoneBytes: 97, Progress: 0.97, AddedAt: old, TrackerPeers: 1}
	with := func(change func(*torrent.TorrentStatus)) torrent.TorrentStatus {
		st := dead
		change(&st)
		return st
	}
	cases := []struct {
		name string
		st   torrent.TorrentStatus
		want bool
	}{
		{"stopped at 97%", dead, true},
		{"has a seed", with(func(s *torrent.TorrentStatus) { s.Seeds = 1 }), false},
		{"still receiving", with(func(s *torrent.TorrentStatus) { s.DownloadRate = 10 }), false},
		{"paused", with(func(s *torrent.TorrentStatus) { s.State = "paused" }), false},
		{"no metadata yet", with(func(s *torrent.TorrentStatus) { s.State, s.TotalBytes = "metadata", 0 }), false},
		{"waiting for the VPN", with(func(s *torrent.TorrentStatus) { s.VPNBlocked = true }), false},
		{"added recently", with(func(s *torrent.TorrentStatus) { s.AddedAt = now.Add(-time.Hour).Unix() }), false},
		{"internet is down", with(func(s *torrent.TorrentStatus) { s.TrackerError = "no such host" }), false},
		{"tracker down but peers connected", with(func(s *torrent.TorrentStatus) { s.TrackerError, s.Peers = "timeout", 2 }), true},
	}
	for _, c := range cases {
		live := []LiveQueueItem{{ClientID: 1, Kind: ClientKindVibarrTorrent, ExternalID: "AA"}}
		markSeedlessTorrents(live, queueOwnership{tracked: map[string]bool{"1:aa": true}}, []torrent.TorrentStatus{c.st}, now, 2*time.Hour)
		if live[0].Stalled != c.want {
			t.Errorf("%s: stalled = %v, want %v", c.name, live[0].Stalled, c.want)
		}
	}
}

// A torrent without seeds gives its slot to a waiting one now and then. Its strikes must survive
// that, or it would never be replaced.
func TestQueueGuardStrikesSurviveATurnInTheQueue(t *testing.T) {
	svc, dbm, _, now := seedlessTorrent(t, seedlessConfig())
	ctx := context.Background()
	strikes := func() (n int) {
		t.Helper()
		if err := dbm.Main.QueryRow("SELECT COALESCE(MAX(strikes), 0) FROM swaparr_strikes").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	*now = now.Add(121 * time.Minute)
	svc.RunSwaparrSweep(ctx)
	if n := strikes(); n != 1 {
		t.Fatalf("strikes = %d, want 1", n)
	}
	live, _ := svc.PollLiveQueues(ctx)
	for _, state := range []string{"queued", "downloading"} {
		for i := range live {
			live[i].State, live[i].Stalled = state, false
		}
		svc.EvaluateStalled(ctx, live, nil)
		if want := map[string]int{"queued": 1, "downloading": 0}[state]; strikes() != want {
			t.Fatalf("%s: strikes = %d, want %d", state, strikes(), want)
		}
	}
}
