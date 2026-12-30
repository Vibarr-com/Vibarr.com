package downloads_test

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

// When torrents are off for the whole install, the torrent client test must say so, not send the
// owner to the engine switch that is already on.
func TestTorrentClientTestNamesTheDownloadModeWhenTorrentsAreOff(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "usenet")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = true
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	svc.SetProtocolPolicy(func(_ context.Context, proto string) error {
		if proto == "torrent" {
			return &downloads.ProtocolDisabledError{Protocol: proto}
		}
		return nil
	})
	res, err := svc.TestClientDraft(ctx, downloads.AddClientInput{Kind: downloads.ClientKindVibarrTorrent, Name: "Torrent"})
	if err != nil {
		t.Fatal(err)
	}
	want := (&downloads.ProtocolDisabledError{Protocol: "torrent"}).Error()
	if res.OK || res.Detail != want {
		t.Fatalf("test result = ok %v %q, want not ok with %q", res.OK, res.Detail, want)
	}
	if strings.Contains(res.Detail, "Built-In Torrent is turned off") {
		t.Fatalf("detail points at the engine switch although it is on: %q", res.Detail)
	}
}

// While the VPN the torrent client needs is down nothing can download, so the test must not pass.
func TestTorrentClientTestFailsWhileWaitingForTheVPN(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "both")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = true
	cfg.RequireVPN = true
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	res, err := svc.TestClientDraft(ctx, downloads.AddClientInput{Kind: downloads.ClientKindVibarrTorrent, Name: "Torrent"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Detail, "VPN") {
		t.Fatalf("test result while the VPN is down = ok %v %q, want not ok and naming the VPN", res.OK, res.Detail)
	}
}
