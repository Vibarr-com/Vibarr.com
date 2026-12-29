package vpn_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/vpn"
)

func openTestGuard(t *testing.T) (*vpn.Guard, *db.Manager, *events.Bus) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	bus := events.NewBus(dbm)
	return vpn.NewGuard(dbm, bus, nil), dbm, bus
}

func boolPtr(b bool) *bool    { return &b }
func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }

func TestGuardKillSwitchLifecycleAndCaching(t *testing.T) {
	ctx := context.Background()
	g, _, bus := openTestGuard(t)

	now := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	g.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	// 1. Disabled by default -> allows torrent
	if err := g.CheckTorrent(ctx, "api", "Movie.2026.1080p"); err != nil {
		t.Fatalf("disabled guard should allow, got %v", err)
	}

	// 2. Enabled with empty control URL -> blocks immediately
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{KillSwitchEnabled: boolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	if err := g.CheckTorrent(ctx, "api", "Movie.2026.1080p"); !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("empty control URL should block with ErrTorrentBlocked, got %v", err)
	}

	// 3. Healthy probe: 10 concurrent calls coalesce into exactly 1 probe and cache for 30s
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{GluetunControlURL: strPtr("http://gluetun:8000")}); err != nil {
		t.Fatal(err)
	}
	var probeCalls atomic.Int32
	var healthy atomic.Bool
	healthy.Store(true)
	var probeErr atomic.Bool
	var authErr atomic.Bool

	g.SetProbe(func(ctx context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		probeCalls.Add(1)
		if authErr.Load() {
			return vpn.GluetunStatus{}, vpn.ErrAuthFailed
		}
		if probeErr.Load() {
			return vpn.GluetunStatus{}, errors.New("connection refused")
		}
		if healthy.Load() {
			return vpn.GluetunStatus{ControlURL: url, Connected: true, PublicIP: "185.159.157.42"}, nil
		}
		return vpn.GluetunStatus{ControlURL: url, Connected: false, Detail: "tunnel down"}, nil
	})

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := g.CheckTorrent(ctx, "api", "Concurrent.Release"); err != nil {
				t.Errorf("healthy check failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if probeCalls.Load() != 1 {
		t.Fatalf("expected 1 coalesced probe call, got %d", probeCalls.Load())
	}

	// Within 10s -> still cached
	advance(8 * time.Second)
	if err := g.CheckTorrent(ctx, "api", "Cached.Release"); err != nil {
		t.Fatal(err)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("expected cache hit at 8s, got %d calls", probeCalls.Load())
	}

	// After 11s -> re-probes; simulate disconnected tunnel -> blocks!
	healthy.Store(false)
	advance(3 * time.Second)
	if err := g.CheckTorrent(ctx, "api", "Down.Release"); !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("disconnected VPN should block, got %v", err)
	}
	if probeCalls.Load() != 2 {
		t.Fatalf("expected 2nd probe after 10s TTL, got %d", probeCalls.Load())
	}

	// Unhealthy result re-probes after 5s (fast recovery)
	healthy.Store(true)
	advance(6 * time.Second)
	if err := g.CheckTorrent(ctx, "api", "Recovered.Release"); err != nil {
		t.Fatalf("recovered VPN after 6s should allow, got %v", err)
	}
	if probeCalls.Load() != 3 {
		t.Fatalf("expected 3rd probe after 5s unhealthy TTL, got %d", probeCalls.Load())
	}

	// Invalidate forces immediate probe
	g.Invalidate()
	probeErr.Store(true)
	if err := g.CheckTorrent(ctx, "api", "Unreachable.Release"); !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("fail-closed unreachable should block, got %v", err)
	}
	if probeCalls.Load() != 4 {
		t.Fatalf("expected 4th probe after Invalidate, got %d", probeCalls.Load())
	}

	// Fail-open allows on network unreachable and publishes bypass warning event
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{FailClosedOnProbeError: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	if err := g.CheckTorrent(ctx, "api", "FailOpen.Release"); err != nil {
		t.Fatalf("fail-open unreachable should allow, got %v", err)
	}

	// Auth failure ALWAYS fails closed even when fail_closed_on_probe_error=false!
	g.Invalidate()
	authErr.Store(true)
	if err := g.CheckTorrent(ctx, "api", "AuthFail.Release"); !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("auth_failed must always block even in fail-open mode, got %v", err)
	}
	var ge *downloads.GateError
	if err := g.CheckTorrent(ctx, "api", "AuthFail2.Release"); !errors.As(err, &ge) || ge.Status != "auth_failed" {
		t.Fatalf("expected GateError status=auth_failed, got %v", err)
	}

	evs, _ := bus.ListRecent(ctx, 0, 20)
	foundBlocked := false
	foundBypass := false
	for _, ev := range evs {
		if ev.Type == "vpn.kill_switch_blocked" {
			foundBlocked = true
		}
		if ev.Type == "vpn.kill_switch_bypassed_fail_open" {
			foundBypass = true
		}
	}
	if !foundBlocked || !foundBypass {
		t.Fatalf("expected both blocked and fail-open events; blocked=%v bypass=%v", foundBlocked, foundBypass)
	}
}

func TestGuardProviderValidationSecretRedactionAndUnsavedProbe(t *testing.T) {
	ctx := context.Background()
	g, _, _ := openTestGuard(t)

	// PIA does not support WireGuard in Gluetun -> rejected
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		Provider: strPtr("pia"),
		VPNType:  strPtr("wireguard"),
	}); err == nil {
		t.Fatalf("expected PIA + wireguard to be rejected")
	}

	// Mullvad forces port_forwarding=false
	cfg, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		Provider:       strPtr("mullvad"),
		VPNType:        strPtr("wireguard"),
		PortForwarding: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("mullvad update failed: %v", err)
	}
	if cfg.PortForwarding {
		t.Fatalf("expected mullvad to force port_forwarding=false")
	}

	// Save URL + API key -> secret never appears in JSON config
	cfg, err = g.UpdateConfig(ctx, vpn.ConfigPatch{
		GluetunControlURL:   strPtr("http://127.0.0.1:18000"),
		GluetunAuth:         strPtr("apikey"),
		GluetunAPIKey:       strPtr("secret-key-never-echo"),
		Provider:            strPtr("airvpn"),
		StaticForwardedPort: intPtr(51413),
	})
	if err != nil {
		t.Fatalf("save secret failed: %v", err)
	}
	if !cfg.HasGluetunAPIKey || cfg.StaticForwardedPort != 51413 {
		t.Fatalf("unexpected saved cfg: %+v", cfg)
	}
	rawJSON, _ := json.Marshal(cfg)
	if strings.Contains(string(rawJSON), "secret-key-never-echo") {
		t.Fatalf("GetConfig JSON leaked gluetun_api_key: %s", rawJSON)
	}

	// Probing an UNSAVED URL does not overwrite last_status and does not forward saved API key
	var seenAuth vpn.ControlAuth
	g.SetProbe(func(ctx context.Context, u string, auth vpn.ControlAuth) (vpn.GluetunStatus, error) {
		seenAuth = auth
		return vpn.GluetunStatus{ControlURL: u, Connected: true, PublicIP: "198.51.100.2"}, nil
	})
	st, err := g.ProbeAndRecord(ctx, "http://127.0.0.1:19999", nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Saved {
		t.Fatalf("expected Saved=false for unsaved URL")
	}
	if seenAuth.Secret != "" {
		t.Fatalf("saved secret was forwarded to unsaved host!")
	}
	if after := g.GetConfig(ctx); after.LastStatus != "unknown" {
		t.Fatalf("unsaved probe mutated last_status to %q", after.LastStatus)
	}

	// Probing SAVED URL forwards saved key and persists last_status
	st, err = g.ProbeAndRecord(ctx, "", nil)
	if err != nil || !st.Saved {
		t.Fatalf("saved probe failed: st=%+v err=%v", st, err)
	}
	if seenAuth.Secret != "secret-key-never-echo" {
		t.Fatalf("expected saved key on saved URL, got %q", seenAuth.Secret)
	}
	if after := g.GetConfig(ctx); after.LastStatus != "connected" || after.LastPublicIP != "198.51.100.2" {
		t.Fatalf("saved probe did not persist status: %+v", after)
	}

	// Changing host clears saved API key
	cfg, err = g.UpdateConfig(ctx, vpn.ConfigPatch{GluetunControlURL: strPtr("http://127.0.0.1:18001")})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HasGluetunAPIKey {
		t.Fatalf("expected changing control URL host to clear saved gluetun_api_key")
	}
}

func TestGluetunProbeRejectsRedirectsAndBadSchemes(t *testing.T) {
	if _, err := vpn.NormalizeControlURL("file:///etc/passwd"); err == nil {
		t.Fatalf("expected file:// scheme rejection")
	}
	if _, err := vpn.NormalizeControlURL("http://user:pass@gluetun:8000"); err == nil {
		t.Fatalf("expected userinfo rejection")
	}
	norm, err := vpn.NormalizeControlURL("http://gluetun:8000/secret/path?foo=1#bar")
	if err != nil || norm != "http://gluetun:8000" {
		t.Fatalf("NormalizeControlURL = (%q, %v), want http://gluetun:8000", norm, err)
	}

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer redir.Close()
	if _, err := vpn.ProbeGluetun(context.Background(), redir.URL, vpn.ControlAuth{}, nil); err == nil {
		t.Fatalf("expected ProbeGluetun to refuse HTTP 302 redirect")
	}
}

func TestGuardOnForwardedPortCallbackTriggersOnChangeOnly(t *testing.T) {
	ctx := context.Background()
	g, _, _ := openTestGuard(t)
	_, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		GluetunControlURL: strPtr("http://127.0.0.1:18000"),
		Provider:          strPtr("protonvpn"),
		PortForwarding:    boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotPorts []int
	done := make(chan int, 4)
	g.SetOnForwardedPort(func(_ context.Context, port int) {
		gotPorts = append(gotPorts, port)
		done <- port
	})

	curPort := 51413
	g.SetProbe(func(_ context.Context, u string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		return vpn.GluetunStatus{ControlURL: u, Connected: true, PublicIP: "198.51.100.9", ForwardedPort: curPort}, nil
	})

	// First probe fires callback with 51413
	if _, err := g.ProbeAndRecord(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-done:
		if p != 51413 {
			t.Fatalf("expected 51413, got %d", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded port callback")
	}

	// Second probe with same port does NOT fire again; changing to 51414 DOES fire.
	if _, err := g.ProbeAndRecord(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	curPort = 51414
	if _, err := g.ProbeAndRecord(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-done:
		if p != 51414 {
			t.Fatalf("expected 51414, got %d", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for changed forwarded port callback")
	}
}
