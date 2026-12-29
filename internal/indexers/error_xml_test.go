package indexers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestIndexerErrorXMLAndSecretRedaction(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error code="100" description="Incorrect user credentials"/>`))
	}))
	defer srv.Close()

	svc := NewService(dbm, nil)
	svc.client = srv.Client()

	ix, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "BadKeyFeed",
		Protocol: "newznab",
		BaseURL:  srv.URL,
		APIKey:   "SECRET_INDEXER_KEY_999",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	// Duplicate URL should be rejected
	if _, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "DupFeed",
		Protocol: "newznab",
		BaseURL:  srv.URL + "/",
		APIKey:   "other",
	}); err == nil {
		t.Fatal("expected duplicate base_url to be rejected")
	}

	// HTTP 200 with <error code="100"/> must mark indexer degraded (NOT healthy) and never leak key
	tested, err := svc.Test(context.Background(), ix.ID)
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if tested.HealthStatus == "healthy" {
		t.Fatalf("expected degraded status on XML error 100, got %q", tested.HealthStatus)
	}
	if strings.Contains(tested.LastError, "SECRET_INDEXER_KEY_999") {
		t.Fatalf("secret leaked in last_error: %q", tested.LastError)
	}

	// Search must also treat <error code="100"/> as failure rather than 0-result success
	results, _, err := svc.SearchAll(context.Background(), "Dune", "2160p-dv-remux")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("expected 0 results on error XML, got %d", len(results))
	}
	after, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if after.ConsecutiveFailures < 2 {
		t.Fatalf("expected consecutive failures to increment on search XML error, got %d", after.ConsecutiveFailures)
	}
}

func TestIndexerURLNormalizationAttrSizesAndRateLimit(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "429" {
			w.Header().Set("Retry-After", "300")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Dune.Part.Two.2024.2160p.WEB-DL.H265-GRP</title>
      <link>https://tracker.example/details/123</link>
      <enclosure url="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" length="0" type="application/x-bittorrent"/>
      <torznab:attr name="size" value="21474836480"/>
    </item>
  </channel>
</rss>`))
	}))
	defer srv.Close()

	svc := NewService(dbm, nil)
	svc.client = srv.Client()

	// 1. Pasting a full Prowlarr URL with ?t=caps&apikey=... strips query from base_url and extracts apikey!
	ix, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "ProwlarrPaste",
		Protocol: "torznab",
		BaseURL:  srv.URL + "/1/api?t=caps&apikey=EXTRACTED_KEY_777",
	})
	if err != nil {
		t.Fatalf("Add pasted URL: %v", err)
	}
	if strings.Contains(ix.BaseURL, "EXTRACTED_KEY_777") || strings.Contains(ix.BaseURL, "?") {
		t.Fatalf("API key or query string leaked into stored base_url: %q", ix.BaseURL)
	}
	if !ix.HasAPIKey {
		t.Fatal("expected apikey to be auto-extracted from pasted URL")
	}

	// 2. Torznab attr size (20 GiB) & magnet enclosure extracted accurately even when enclosure length="0"
	results, _, err := svc.SearchAll(context.Background(), "Dune", "4k-web-compact")
	if err != nil || len(results) != 1 {
		t.Fatalf("expected 1 search result, got %d (err=%v)", len(results), err)
	}
	if results[0].SizeGB < 19.9 || results[0].SizeGB > 20.1 {
		t.Fatalf("expected ~20.0 GB from torznab:attr size, got %.2f GB", results[0].SizeGB)
	}
	if !strings.HasPrefix(results[0].Link, "magnet:?") {
		t.Fatalf("expected magnet enclosure URL, got %q", results[0].Link)
	}

	// 3. HTTP 429 triggers immediate cooldown honoring Retry-After
	mode = "429"
	_, _, _ = svc.SearchAll(context.Background(), "Dune", "4k-web-compact")
	after, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if after.HealthStatus != "cooldown" || after.CooldownUntil == nil {
		t.Fatalf("expected immediate cooldown on HTTP 429, got status=%q cd=%v", after.HealthStatus, after.CooldownUntil)
	}

	// 4. Patching API key resets cooldown cleanly
	newKey := "ROTATED_KEY"
	patched, err := svc.Patch(context.Background(), ix.ID, PatchIndexerInput{APIKey: &newKey})
	if err != nil {
		t.Fatalf("Patch: %v", err)
	}
	if patched.HealthStatus != "unknown" || patched.CooldownUntil != nil {
		t.Fatalf("expected Patch credential change to reset cooldown, got %+v", patched)
	}

	// 5. Trailing /api deduplication: adding /1 when /1/api was already added must return ErrDuplicateIndexer.
	if _, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "ProwlarrDup",
		Protocol: "torznab",
		BaseURL:  srv.URL + "/1",
		APIKey:   "another",
	}); !errors.Is(err, ErrDuplicateIndexer) {
		t.Fatalf("expected ErrDuplicateIndexer for /1 vs /1/api, got %v", err)
	}

	// 6. TestFeed MUST strip embedded apikey from returned BaseURL and NEVER leak it in connection errors.
	tfRes, tfErr := svc.TestFeed(context.Background(), "newznab", "http://127.0.0.1:1/api?t=caps&apikey=SUPER_SECRET_KEY+123", "")
	if tfErr != nil {
		t.Fatalf("TestFeed error: %v", tfErr)
	}
	if strings.Contains(tfRes.BaseURL, "SUPER_SECRET_KEY") || strings.Contains(tfRes.Detail, "SUPER_SECRET_KEY") {
		t.Fatalf("TestFeed leaked embedded API key: base=%q detail=%q", tfRes.BaseURL, tfRes.Detail)
	}

	// 7. Bare Prowlarr port 9696 URL without indexer ID gives clear actionable guidance.
	prRes, _ := svc.TestFeed(context.Background(), "torznab", "http://127.0.0.1:9696/", "key")
	if prRes.OK || !prRes.Prowlarr || !strings.Contains(prRes.Detail, "9696/1") {
		t.Fatalf("expected Prowlarr missing-ID hint, got %+v", prRes)
	}

	// 8. Newznab XML quota error code 500 triggers 1-hour cooldown (not 2-minute thrash).
	quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><error code="500" description="Request limit reached"/>`))
	}))
	defer quotaSrv.Close()
	qix, err := svc.Add(context.Background(), AddIndexerInput{Name: "QuotaFeed", Protocol: "newznab", BaseURL: quotaSrv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = svc.SearchAll(context.Background(), "Dune", "1080p-direct")
	qAfter, _, _ := svc.getWithKey(context.Background(), qix.ID)
	if qAfter.HealthStatus != "cooldown" || qAfter.CooldownUntil == nil {
		t.Fatalf("expected immediate cooldown on Newznab code 500 quota error, got %+v", qAfter)
	}
}
