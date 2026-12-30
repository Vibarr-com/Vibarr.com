package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// A first-run setup that turns torrents on must switch the already-started engine on too,
// without waiting for a restart or a settings save.
func TestSetupWithTorrentsOnEnablesBuiltInEngine(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Downloads().ShutdownBuiltInTorrent(context.Background()) })

	// Startup applies the saved settings while the workspace is still Usenet only.
	srv.Downloads().RestoreBuiltInTorrents(context.Background())
	if srv.Downloads().BuiltInTorrent(context.Background()).Stats().Enabled {
		t.Fatal("engine must start turned off on a fresh install")
	}

	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup: status %d", resp.StatusCode)
	}
	code, body := doOwner(t, ts, resp.Cookies(), "GET", "/api/v1/downloads/torrent/settings", "")
	if code != http.StatusOK {
		t.Fatalf("torrent settings: status %d", code)
	}
	stats, _ := body["stats"].(map[string]any)
	if stats["enabled"] != true {
		t.Fatalf("engine stayed off after setup turned torrents on: %v", stats)
	}
}
