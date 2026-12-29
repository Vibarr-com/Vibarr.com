package vpn_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/vpn"
)

func TestKillSwitchRequiresStatusRouteNotIPOnly(t *testing.T) {
	var serveStatus atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/vpn/status":
			if serveStatus.Load() {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"running"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/v1/publicip/ip":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"public_ip":"185.159.157.42","country":"Switzerland"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	ctx := context.Background()
	g, _, _ := openTestGuard(t)
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		KillSwitchEnabled: boolPtr(true),
		GluetunControlURL: strPtr(mock.URL),
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	// Without /v1/vpn/status, IP-only must NOT pass the kill switch.
	err := g.CheckTorrent(ctx, "hunt", "Test.Release.2026-GRP")
	var ge *downloads.GateError
	if !errors.As(err, &ge) || ge.Status != "unknown" {
		t.Fatalf("CheckTorrent without status route = %v, want GateError{Status:unknown}", err)
	}
	if got := g.Recheck(ctx); got != "unknown" {
		t.Fatalf("Recheck without status route = %q, want %q", got, "unknown")
	}

	// Once /v1/vpn/status reports running, kill switch allows torrents and Recheck reports connected.
	serveStatus.Store(true)
	g.Invalidate()
	if err := g.CheckTorrent(ctx, "hunt", "Test.Release.2026-GRP"); err != nil {
		t.Fatalf("CheckTorrent with status=running returned error: %v", err)
	}
	if got := g.Recheck(ctx); got != "connected" {
		t.Fatalf("Recheck with status=running = %q, want connected", got)
	}
}
