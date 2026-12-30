package downloads_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestResumeTorrentBlockedWhenVPNDown(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "both")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	usenet, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.com:563", Username: "u", Secret: "p"})
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("cd", 20)
	if _, _, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Gate.Show.S01E01", Link: "magnet:?xt=urn:btih:" + hash, Protocol: "torrent"}); err != nil {
		t.Fatal(err)
	}
	var torrentID int64
	clients, _ := svc.ListClients(ctx)
	for _, c := range clients {
		if c.Kind == downloads.ClientKindVibarrTorrent {
			torrentID = c.ID
		}
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: torrentID, ExternalID: hash, Action: "pause"}); err != nil {
		t.Fatalf("pause must never be blocked: %v", err)
	}

	gate := &blockingGate{}
	svc.SetTorrentGate(gate)
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: torrentID, ExternalID: hash, Action: "resume"}); !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("resume of a torrent must fail while the VPN check fails, got %v", err)
	}
	if _, err := svc.ControlBulk(ctx, torrentID, "resume_all"); err == nil {
		t.Fatal("resume_all on the torrent client must fail while the VPN check fails")
	}
	if _, err := svc.ControlBulk(ctx, 0, "resume_all"); err != nil {
		t.Fatalf("resume_all across clients must still resume Usenet: %v", err)
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: usenet.ID, ExternalID: "vibarr_nzb_abc123", Action: "resume"}); errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("Usenet resume must not be blocked by the VPN check: %v", err)
	}
	items, _ := svc.PollLiveQueues(ctx)
	if q, ok := findQueueItem(items, hash); !ok || !q.Paused {
		t.Fatalf("the torrent must stay paused while the VPN check fails: %+v", q)
	}
}
