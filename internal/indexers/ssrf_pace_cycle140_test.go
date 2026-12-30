package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCheckDialAddressBlocksMetadataAllowsSelfHostedLAN(t *testing.T) {
	blocked := []string{
		"169.254.169.254:80",
		"169.254.0.1:443",
		"[::ffff:169.254.169.254]:80",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[fe80::1]:80",
		"0.0.0.0:80",
		"[::]:80",
		"224.0.0.1:80",
		"[ff02::1]:80",
	}
	for _, addr := range blocked {
		if err := CheckDialAddress(addr); err == nil {
			t.Errorf("expected CheckDialAddress(%q) to block forbidden address, got nil", addr)
		}
	}

	allowed := []string{
		"127.0.0.1:9696",
		"[::1]:9696",
		"10.255.0.1:9696",
		"172.17.0.2:9696",
		"192.168.1.50:9696",
		"100.64.0.5:9696",
		"93.184.216.34:443",
	}
	for _, addr := range allowed {
		if err := CheckDialAddress(addr); err != nil {
			t.Errorf("expected CheckDialAddress(%q) to allow self-hosted/public address, got %v", addr, err)
		}
	}
}

func TestIndexerClientStripsAPIKeyOnCrossHostRedirectAndBlocksDowngrade(t *testing.T) {
	c := newIndexerHTTPClient()

	// 1. Cross-host redirect must strip apikey & Authorization header.
	var receivedQuery string
	var receivedAuth string
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedQuery = r.URL.RawQuery
		receivedAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<rss><channel><item><title>Test.Release.2025.1080p-GRP</title><link>https://example.invalid/1</link></item></channel></rss>`))
	}))
	defer dest.Close()

	// Point redirect at dest using a different host string (localhost vs 127.0.0.1) so host differs.
	destURL, _ := url.Parse(dest.URL)
	destDiffHost := "http://localhost:" + destURL.Port() + "/api?t=search&q=test&apikey=TOPSECRET123&api_key=ALTSECRET"

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destDiffHost, http.StatusFound)
	}))
	defer origin.Close()

	req, err := http.NewRequest(http.MethodGet, origin.URL+"/api?t=search&apikey=TOPSECRET123", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer SHOULD_STRIP")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("cross-host redirect request failed: %v", err)
	}
	resp.Body.Close()

	if strings.Contains(receivedQuery, "TOPSECRET123") || strings.Contains(receivedQuery, "ALTSECRET") || strings.Contains(strings.ToLower(receivedQuery), "apikey") {
		t.Fatalf("expected apikey to be stripped on cross-host redirect, got query %q", receivedQuery)
	}
	if receivedAuth != "" {
		t.Fatalf("expected Authorization header stripped on cross-host redirect, got %q", receivedAuth)
	}

	// 2. HTTPS -> HTTP downgrade must be refused.
	prevReq, _ := http.NewRequest(http.MethodGet, "https://indexer.example.com/api?t=caps", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "http://indexer.example.com/api?t=caps", nil)
	if err := c.CheckRedirect(nextReq, []*http.Request{prevReq}); err == nil {
		t.Fatalf("expected https->http redirect downgrade to be refused")
	}

	// 3. Metadata dial must be refused before any network packet leaves the host.
	metaReq, _ := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if resp, err := c.Do(metaReq); err == nil {
		resp.Body.Close()
		t.Fatalf("expected dial to 169.254.169.254 to be blocked")
	} else if !strings.Contains(err.Error(), "dial blocked") {
		t.Fatalf("expected dial blocked error, got: %v", err)
	}
}

func TestIndexerPerHostPacingAndDeleteEviction(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, nil)
	svc.minPace = 45 * time.Millisecond

	ctx := context.Background()
	// First call on indexer 7 is immediate.
	t0 := time.Now()
	if err := svc.waitIndexerPace(ctx, 7); err != nil {
		t.Fatalf("first waitIndexerPace: %v", err)
	}
	if d := time.Since(t0); d > 35*time.Millisecond {
		t.Fatalf("expected immediate first call, waited %v", d)
	}

	// Second call on the same indexer waits at least ~minPace.
	t1 := time.Now()
	if err := svc.waitIndexerPace(ctx, 7); err != nil {
		t.Fatalf("second waitIndexerPace: %v", err)
	}
	if d := time.Since(t1); d < 35*time.Millisecond {
		t.Fatalf("expected paced second call >= 35ms, got %v", d)
	}

	// Context cancellation aborts waiting immediately instead of blocking.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := svc.waitIndexerPace(cancelCtx, 7); err == nil {
		t.Fatalf("expected cancelled context to abort waitIndexerPace")
	}

	// Deleting a real indexer evicts its pacing entry so deleted IDs never leak memory.
	ix, err := svc.Add(ctx, AddIndexerInput{
		Name:     "Paced Feed",
		Protocol: "newznab",
		BaseURL:  "http://127.0.0.1:19696/1",
		APIKey:   "k1",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	_ = svc.waitIndexerPace(ctx, ix.ID)
	svc.paceMu.Lock()
	_, existsBefore := svc.nextAllowed[ix.ID]
	svc.paceMu.Unlock()
	if !existsBefore {
		t.Fatalf("expected pacing slot for indexer %d", ix.ID)
	}
	if err := svc.Delete(ctx, ix.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	svc.paceMu.Lock()
	_, existsAfter := svc.nextAllowed[ix.ID]
	svc.paceMu.Unlock()
	if existsAfter {
		t.Fatalf("expected pacing slot for deleted indexer %d to be evicted", ix.ID)
	}
}
