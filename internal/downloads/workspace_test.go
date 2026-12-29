package downloads_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func seedIndexer(t *testing.T, dbm *db.Manager, name, proto string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec(
		"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES (?, ?, 'http://idx.invalid', 'x', 1, ?, ?)",
		name, proto, now, now); err != nil {
		t.Fatalf("seed indexer: %v", err)
	}
}

func saveGeneral(t *testing.T, dbm *db.Manager, key, jsonVal string) {
	t.Helper()
	if _, err := dbm.Main.Exec(
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, 'now') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
		key, jsonVal); err != nil {
		t.Fatalf("save setting: %v", err)
	}
}

func enabledCount(t *testing.T, dbm *db.Manager, query string) int {
	t.Helper()
	var n int
	if err := dbm.Main.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func seedLocalDownload(t *testing.T, dbm *db.Manager, title, proto, state string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec("INSERT INTO downloads (release_title, protocol, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?)", title, proto, state, now, now); err != nil {
		t.Fatalf("seed download: %v", err)
	}
}

// workspaceService returns both built-in downloaders with one tracked job each (the Usenet engine
// is held so its job never contacts the provider) and one indexer per protocol.
func workspaceService(t *testing.T) (*downloads.Service, *db.Manager) {
	t.Helper()
	svc, dbm, _, provider := builtInPair(t)
	ctx := context.Background()
	if _, err := svc.ControlBulk(ctx, provider.ID, "pause_all"); err != nil {
		t.Fatal(err)
	}
	grabHeldUsenet(t, svc, "Running.Nzb.1080p")
	if _, _, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Running.Torrent.1080p", Link: "magnet:?xt=urn:btih:" + strings.Repeat("12", 20), Protocol: "torrent"}); err != nil {
		t.Fatal(err)
	}
	seedIndexer(t, dbm, "tz", "torznab")
	seedIndexer(t, dbm, "nz", "newznab")
	return svc, dbm
}

func TestNormalizeStackModeUpgradesLegacyValues(t *testing.T) {
	cases := map[string]string{
		"standalone": "vibarr", "Vibarr": "vibarr", "bridge": "mixed", "mixed": "mixed",
		" companion ": "apps_only", "apps_only": "apps_only",
	}
	for in, want := range cases {
		got, err := downloads.NormalizeStackMode(in)
		if err != nil || got != want {
			t.Errorf("NormalizeStackMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := downloads.NormalizeStackMode("cluster"); err == nil {
		t.Fatal("expected error for unknown stack mode")
	}
}

func TestDisabledByWorkspaceSwitch(t *testing.T) {
	check := func(pm, ps, nm, ns string, want ...string) {
		t.Helper()
		got := downloads.DisabledByWorkspaceSwitch(pm, ps, nm, ns)
		if len(got) != len(want) {
			t.Fatalf("%s/%s -> %s/%s: got %v want %v", pm, ps, nm, ns, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s/%s -> %s/%s: got %v want %v", pm, ps, nm, ns, got, want)
			}
		}
	}
	check("both", "vibarr", "usenet", "vibarr", "torrent")
	check("torrent", "vibarr", "usenet", "mixed", "torrent")
	check("both", "vibarr", "torrent", "vibarr", "usenet")
	check("both", "mixed", "both", "apps_only", "torrent", "usenet")
	check("usenet", "vibarr", "both", "vibarr")
	check("usenet", "apps_only", "torrent", "vibarr")
}

func TestCountActiveCountsBuiltInAndLocalJobsOnce(t *testing.T) {
	svc, dbm := workspaceService(t)
	ctx := context.Background()
	seedLocalDownload(t, dbm, "Local.Torrent.Grab", "torrent", "grabbed")
	seedLocalDownload(t, dbm, "Local.Nzb.Grab", "usenet", "downloading")
	seedLocalDownload(t, dbm, "Done.Torrent", "torrent", "imported")

	if imp := svc.CountActiveForProtocols(ctx, []string{"torrent"}); imp.TorrentActive != 2 || imp.UsenetActive != 0 || imp.ActiveCount != 2 || len(imp.ClientErrors) != 0 {
		t.Fatalf("torrent impact = %+v", imp)
	}
	if imp := svc.CountActiveForProtocols(ctx, []string{"usenet"}); imp.UsenetActive != 2 || imp.TorrentActive != 0 {
		t.Fatalf("usenet impact = %+v", imp)
	}
	if imp := svc.CountActiveForProtocols(ctx, nil); imp.ActiveCount != 0 {
		t.Fatalf("no protocol turned off must report zero, got %+v", imp)
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM download_clients WHERE enabled = 1"); n != 2 {
		t.Fatalf("an impact preview must not change any downloader, %d enabled", n)
	}
}

func TestUsenetOnlyCutoffDisablesTorrentsAndBlocksTorrentGrabs(t *testing.T) {
	svc, dbm := workspaceService(t)
	ctx := context.Background()

	res, err := svc.CutoffProtocols(ctx, []string{"torrent"})
	if err != nil {
		t.Fatalf("cutoff: %v", err)
	}
	if res.PausedClients != 1 || res.DisabledClients != 1 || res.DisabledIndexers != 1 || res.StoppedDownloads != 1 {
		t.Fatalf("unexpected cutoff result %+v", res)
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM download_clients WHERE enabled = 1 AND kind = 'vibarr_torrent'"); n != 0 {
		t.Fatal("built-in torrent client still enabled")
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM indexers WHERE enabled = 1 AND protocol = 'torznab'"); n != 0 {
		t.Fatal("torznab indexer still enabled")
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM download_clients WHERE enabled = 1 AND kind = 'vibarr_usenet'"); n != 1 {
		t.Fatal("the Usenet provider must stay enabled")
	}

	saveGeneral(t, dbm, "download_mode", `"usenet"`)
	_, _, err = svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Blocked.Torrent.1080p", Link: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Protocol: "torrent"})
	if !errors.Is(err, downloads.ErrProtocolDisabled) {
		t.Fatalf("expected torrent grab rejected in usenet-only mode, got %v", err)
	}
}

func TestTorrentOnlyCutoffDisablesUsenetAndBlocksNZBGrabs(t *testing.T) {
	svc, dbm := workspaceService(t)
	ctx := context.Background()
	seedLocalDownload(t, dbm, "Running.Local.Nzb", "usenet", "downloading")

	res, err := svc.CutoffProtocols(ctx, []string{"usenet"})
	if err != nil {
		t.Fatalf("cutoff: %v", err)
	}
	if res.PausedClients != 1 || res.DisabledClients != 1 || res.DisabledIndexers != 1 || res.StoppedDownloads != 2 {
		t.Fatalf("unexpected cutoff result %+v", res)
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM indexers WHERE enabled = 1 AND protocol = 'newznab'"); n != 0 {
		t.Fatal("newznab indexer still enabled")
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM download_clients WHERE enabled = 1 AND kind = 'vibarr_torrent'"); n != 1 {
		t.Fatal("built-in torrent client must stay enabled")
	}

	saveGeneral(t, dbm, "download_mode", `"torrent"`)
	_, _, err = svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Blocked.Nzb.1080p", Link: "https://idx.local/get?id=9", Protocol: "usenet"})
	if !errors.Is(err, downloads.ErrProtocolDisabled) {
		t.Fatalf("expected NZB grab rejected in torrent-only mode, got %v", err)
	}
}

func TestAppsOnlyStackBlocksNativeGrabs(t *testing.T) {
	dbm, svc := openDLTestService(t)
	saveGeneral(t, dbm, "stack_mode", `"companion"`) // legacy value upgrades to apps_only
	for _, proto := range []string{"usenet", "torrent"} {
		if err := svc.ProtocolAllowed(context.Background(), proto); !errors.Is(err, downloads.ErrProtocolDisabled) {
			t.Fatalf("apps_only must block native %s, got %v", proto, err)
		}
	}
	if got := downloads.EffectiveStackMode(context.Background(), dbm); got != downloads.StackModeAppsOnly {
		t.Fatalf("EffectiveStackMode = %q", got)
	}
}

func torrentClientEnabled(t *testing.T, dbm *db.Manager) bool {
	t.Helper()
	return enabledCount(t, dbm, "SELECT COUNT(*) FROM download_clients WHERE kind = 'vibarr_torrent' AND enabled = 1") == 1
}

func TestSavingTorrentSettingsTurnsTheClientBackOn(t *testing.T) {
	svc, dbm := workspaceService(t)
	ctx := context.Background()
	if _, err := svc.CutoffProtocols(ctx, []string{"torrent"}); err != nil {
		t.Fatal(err)
	}
	if torrentClientEnabled(t, dbm) {
		t.Fatal("the cutoff left the torrent client on")
	}
	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = true

	saveGeneral(t, dbm, "download_mode", `"usenet"`)
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if torrentClientEnabled(t, dbm) {
		t.Fatal("the torrent client was turned on in Usenet Only")
	}

	saveGeneral(t, dbm, "download_mode", `"both"`)
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if !torrentClientEnabled(t, dbm) {
		t.Fatal("the torrent client stays off after torrents were turned on again")
	}
}
