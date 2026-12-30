package downloads_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

// Only downloaders that can take a download right now count as set up: a client kind Vibarr no
// longer talks to, a switched-off provider or a torrent client while torrents are off must not.
func TestReadinessCountsOnlyDownloadersThatCanTakeDownloads(t *testing.T) {
	svc, dbm, _ := builtInTorrentService(t, "usenet")
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var sabID int64
	if err := dbm.Main.QueryRow("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', '', '', 'vibarr', 1, ?, ?) RETURNING id", now, now).Scan(&sabID); err != nil {
		t.Fatal(err)
	}
	off, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Off", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p"})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, err := svc.PatchClient(ctx, off.ID, downloads.PatchClientInput{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}

	got := svc.Readiness(ctx)
	if got.ReadyUsenet != 0 || got.ReadyTorrent != 0 || got.Retired != 1 {
		t.Fatalf("readiness with only an old client and a switched-off provider = %+v, want 0 ready and 1 retired", got)
	}

	if _, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "On", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news2.example.invalid:563", Username: "u", Secret: "p"}); err != nil {
		t.Fatal(err)
	}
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
	got = svc.Readiness(ctx)
	if got.ReadyUsenet != 1 || got.ReadyTorrent != 0 {
		t.Fatalf("readiness in Usenet-only mode = %+v, want 1 Usenet and 0 torrent", got)
	}
	svc.SetProtocolPolicy(nil)
	if _, err := dbm.Main.Exec("UPDATE settings SET value_json = '\"both\"' WHERE namespace = 'general' AND key = 'download_mode'"); err != nil {
		t.Fatal(err)
	}
	if got = svc.Readiness(ctx); got.ReadyTorrent != 1 {
		t.Fatalf("readiness with torrents on and the engine switched on = %+v, want 1 torrent", got)
	}

	clients, err := svc.ListClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if (c.ID == sabID) != c.Retired {
			t.Fatalf("client %q retired = %v", c.Name, c.Retired)
		}
	}
}

// Testing a client left over from an older version says what it is and what to do, instead of
// "client not found".
func TestTestingARetiredClientExplainsIt(t *testing.T) {
	svc, dbm, _ := builtInTorrentService(t, "usenet")
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var sabID int64
	if err := dbm.Main.QueryRow("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', '', 'sab-secret', 'vibarr', 0, ?, ?) RETURNING id", now, now).Scan(&sabID); err != nil {
		t.Fatal(err)
	}
	res, err := svc.TestClient(ctx, sabID)
	if err != nil {
		t.Fatalf("testing a retired client returned an error instead of an explanation: %v", err)
	}
	if res.OK || !strings.Contains(res.Detail, "Home SAB") || !strings.Contains(strings.ToLower(res.Detail), "remove") {
		t.Fatalf("retired client test = ok %v %q, want not ok, naming the client and saying to remove it", res.OK, res.Detail)
	}
	if strings.Contains(res.Detail, "sab-secret") || strings.Contains(res.Detail, "example.invalid") {
		t.Fatalf("retired client test leaks its address or secret: %q", res.Detail)
	}
	if err := svc.DeleteClient(ctx, sabID); err != nil {
		t.Fatalf("removing a retired client: %v", err)
	}
}
