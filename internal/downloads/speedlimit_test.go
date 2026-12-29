package downloads_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// builtInPair returns a service with the built-in torrent client and one Usenet provider enabled,
// its database, its Staging folder and the provider.
func builtInPair(t *testing.T) (*downloads.Service, *db.Manager, string, downloads.ClientConfig) {
	t.Helper()
	svc, dbm, staging := builtInTorrentService(t, "both")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = true
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	provider, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Category: "movies"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, dbm, staging, provider
}

func TestSpeedLimitAppliesToBothBuiltInDownloaders(t *testing.T) {
	svc, _, _, _ := builtInPair(t)
	ctx := context.Background()

	if _, err := svc.ControlSpeedLimit(ctx, downloads.SpeedLimitInput{LimitKBps: -1}); err == nil {
		t.Fatal("expected error for negative limit_kbps")
	}
	res, err := svc.ControlSpeedLimit(ctx, downloads.SpeedLimitInput{LimitKBps: 5000})
	if err != nil || !res.OK || len(res.Clients) != 2 {
		t.Fatalf("ControlSpeedLimit 5000: %+v err %v", res, err)
	}
	for _, cl := range res.Clients {
		if cl.Error != "" || cl.LimitKBps != 5000 {
			t.Fatalf("%s readback = %+v, want 5000 KiB/s", cl.ClientName, cl)
		}
	}
	if got := svc.TorrentSettings(ctx).DownloadLimitKBps; got != 5000 {
		t.Fatalf("torrent settings limit = %d, want 5000", got)
	}
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitKBps != 5000 {
			t.Fatalf("poll %s = %+v, want 5000 KiB/s", cl.ClientName, cl)
		}
	}

	res0, err := svc.ControlSpeedLimit(ctx, downloads.SpeedLimitInput{LimitKBps: 0})
	if err != nil {
		t.Fatalf("ControlSpeedLimit 0: %v", err)
	}
	for _, cl := range res0.Clients {
		if cl.LimitBps != 0 || cl.LimitKBps != 0 {
			t.Fatalf("%s expected unlimited, got %+v", cl.ClientName, cl)
		}
	}
}

func TestForwardedPortSyncTargetsTheBuiltInTorrentEngine(t *testing.T) {
	svc, _, _, _ := builtInPair(t)
	ctx := context.Background()
	if _, err := svc.SyncTorrentPorts(ctx, 0, 80); err == nil {
		t.Fatal("a privileged port must be refused")
	}
	res, err := svc.SyncTorrentPorts(ctx, 0, 51413)
	if err != nil || len(res) != 1 || !res[0].Updated || res[0].Port != 51413 {
		t.Fatalf("SyncTorrentPorts: %+v err %v", res, err)
	}
	if got := svc.TorrentSettings(ctx).ListenPort; got != 51413 {
		t.Fatalf("ListenPort = %d, want 51413", got)
	}
	again, err := svc.SyncTorrentPorts(ctx, res[0].ClientID, 51413)
	if err != nil || again[0].Updated {
		t.Fatalf("the same port twice must be a no-op: %+v err %v", again, err)
	}

	clients, err := svc.ListClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if c.Kind == downloads.ClientKindVibarrUsenet {
			if _, err := svc.SyncTorrentPorts(ctx, c.ID, 51414); err == nil {
				t.Fatal("port sync must refuse a Usenet provider")
			}
		}
	}
}

func TestCategoriesAndPathDiagnosticsNeedNoNetwork(t *testing.T) {
	svc, _, staging, _ := builtInPair(t)
	ctx := context.Background()

	cats := svc.ListClientCategories(ctx)
	found := false
	for _, c := range cats {
		found = found || c == "movies"
	}
	if !found {
		t.Fatalf("categories = %v, want the provider's movies category", cats)
	}

	rep := svc.DiagnoseClientPaths(ctx, staging)
	if !rep.StagingExists || len(rep.Clients) != 2 {
		t.Fatalf("path diagnostics = %+v", rep)
	}
	for _, c := range rep.Clients {
		if c.Status != "ok" || c.Source != "native" || c.MappedDir != staging {
			t.Fatalf("built-in downloader path = %+v", c)
		}
	}
}
