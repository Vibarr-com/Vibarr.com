package downloads_test

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestPauseTorrentClientsStopsOnlyTorrents(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "both")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.com:563"}); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("ef", 20)
	if _, _, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Pause.Show.S01E01", Link: "magnet:?xt=urn:btih:" + hash, Protocol: "torrent"}); err != nil {
		t.Fatal(err)
	}

	if err := svc.PauseTorrentClients(ctx); err != nil {
		t.Fatalf("pause torrent clients: %v", err)
	}
	items, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("poll errors: %v", errs)
	}
	if q, ok := findQueueItem(items, hash); !ok || !q.Paused {
		t.Fatalf("the torrent must be paused: %+v", q)
	}
	for _, it := range items {
		if it.Protocol == "usenet" && it.Paused {
			t.Fatalf("a Usenet download was paused: %+v", it)
		}
	}
}

// A VPN drop never pauses the built-in engine: it holds its own traffic and carries on by itself
// once the tunnel is back, while a pause would outlast the outage.
func TestPauseExternalTorrentClientsLeavesBuiltInEngineRunning(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "torrent")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("ab", 20)
	if _, _, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Blip.Show.S01E01", Link: "magnet:?xt=urn:btih:" + hash, Protocol: "torrent"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.PauseExternalTorrentClients(ctx); err != nil {
		t.Fatalf("pause external torrent clients: %v", err)
	}
	items, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("poll errors: %v", errs)
	}
	if q, ok := findQueueItem(items, hash); !ok || q.Paused {
		t.Fatalf("the built-in torrent must not be paused: %+v", q)
	}
	if !svc.BuiltInTorrentActive() {
		t.Fatal("the built-in engine should report a running torrent")
	}
}
