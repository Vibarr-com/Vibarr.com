package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestAppDialSSRFBlocksMetadataAllowsLoopback(t *testing.T) {
	for _, bad := range []string{
		"169.254.169.254:80",
		"168.63.129.16:80",
		"[::ffff:169.254.169.254]:80",
		"[::ffff:168.63.129.16]:80",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[64:ff9b::168.63.129.16]:80",
		"[64:ff9b:1::1]:80",
		"[2002:a9fe:a9fe::1]:80",
		"[2002:a83f:8110::1]:80",
		"[fe80::1]:80",
		"0.0.0.0:7878",
	} {
		if err := checkAppDialAddress(bad); err == nil {
			t.Errorf("expected checkAppDialAddress(%q) to fail", bad)
		}
	}
	for _, ok := range []string{
		"127.0.0.1:7878",
		"[::1]:8989",
		"10.255.0.1:7878",
		"192.168.1.20:8989",
		"172.18.0.4:9696",
	} {
		if err := checkAppDialAddress(ok); err != nil {
			t.Errorf("expected checkAppDialAddress(%q) to allow LAN/loopback, got %v", ok, err)
		}
	}

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	ctx := context.Background()

	// Metadata endpoint must be blocked at dial time.
	metaApp, err := svc.Create(ctx, CreateInput{
		AppType: "radarr",
		Name:    "Meta Test",
		BaseURL: "http://169.254.169.254:80",
		APIKey:  "k1",
	})
	if err != nil {
		t.Fatalf("Create metaApp: %v", err)
	}
	tested, err := svc.TestConnection(ctx, metaApp.ID)
	if err != nil {
		t.Fatalf("TestConnection returned unexpected error: %v", err)
	}
	if tested.Status == "connected" || !strings.Contains(tested.LastError, "dial blocked") {
		t.Fatalf("expected metadata connection to be blocked at dial time, got status=%q last_error=%q", tested.Status, tested.LastError)
	}

	// Loopback mock Radarr must continue working cleanly.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.10.0"}`))
	}))
	defer srv.Close()

	localApp, err := svc.Create(ctx, CreateInput{
		AppType: "radarr",
		Name:    "Local Radarr",
		BaseURL: srv.URL,
		APIKey:  "k2",
	})
	if err != nil {
		t.Fatalf("Create localApp: %v", err)
	}
	okApp, err := svc.TestConnection(ctx, localApp.ID)
	if err != nil {
		t.Fatalf("TestConnection localApp: %v", err)
	}
	if okApp.Status != "connected" || okApp.VersionDetected != "5.10.0" {
		t.Fatalf("expected local Radarr connected 5.10.0, got status=%q version=%q err=%q", okApp.Status, okApp.VersionDetected, okApp.LastError)
	}

	// Base URL with query or fragment (including empty trailing ? or #) must be rejected.
	for _, rawURL := range []string{srv.URL + "?foo=bar", srv.URL + "#frag", srv.URL + "/?", srv.URL + "/#"} {
		if _, err := svc.Create(ctx, CreateInput{
			AppType: "radarr",
			Name:    "Bad URL",
			BaseURL: rawURL,
			APIKey:  "k3",
		}); err == nil {
			t.Fatalf("expected Create(%q) to fail", rawURL)
		}
	}

	// Delete must clear any recorded poll backoff for the deleted app ID.
	svc.recordPollFailure(localApp.ID, "temporary error")
	if _, _, cooling := svc.checkBackoff(localApp.ID); !cooling {
		t.Fatalf("expected backoff to be active before Delete")
	}
	if err := svc.Delete(ctx, localApp.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, cooling := svc.checkBackoff(localApp.ID); cooling {
		t.Fatalf("expected Delete to clear poll backoff")
	}
}
