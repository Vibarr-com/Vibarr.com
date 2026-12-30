package indexers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
)

func TestCycle123ProwlarrXML429CloudflareAnd503Cooldowns(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()

	// 1. Prowlarr HTTP 200 <error code="429" description="Indexer is disabled till ..."/> triggers immediate cooldown.
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error code="429" description="Indexer is disabled till 2026-12-13 10:00:00Z due to recent failures"/>`))
	}))
	defer srv429.Close()

	ix429, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "ProwlarrRateLimited", Protocol: "torznab", BaseURL: srv429.URL, APIKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	tested429, err := svc.Test(ctx, ix429.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tested429.HealthStatus != "cooldown" || tested429.CooldownUntil == nil {
		t.Fatalf("expected immediate cooldown on XML error 429 during Test, got %+v", tested429)
	}

	// 2. Cloudflare HTTP 403 challenge is distinguished from bad API key in both TestFeed and SearchAll.
	srvCF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.Header().Set("Cf-Mitigated", "challenge")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script src="/cdn-cgi/challenge-platform/h/b"></script></body></html>`))
	}))
	defer srvCF.Close()

	cfRes, err := svc.TestFeed(ctx, "torznab", srvCF.URL, "k2")
	if err != nil {
		t.Fatal(err)
	}
	if cfRes.OK || !strings.Contains(strings.ToLower(cfRes.Detail), "cloudflare") || strings.Contains(strings.ToLower(cfRes.Detail), "check your indexer api key") {
		t.Fatalf("expected Cloudflare guidance (not bad API key), got %+v", cfRes)
	}

	ixCF, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "CFBlocked", Protocol: "torznab", BaseURL: srvCF.URL, APIKey: "k2"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = svc.SearchAll(ctx, "Dune", "1080p-direct")
	list, _ := svc.List(ctx)
	var gotCF indexers.Indexer
	for _, it := range list {
		if it.ID == ixCF.ID {
			gotCF = it
		}
	}
	if gotCF.HealthStatus != "cooldown" || !strings.Contains(strings.ToLower(gotCF.LastError), "cloudflare") {
		t.Fatalf("expected cooldown with Cloudflare message on 403 challenge, got %+v", gotCF)
	}

	// 3. HTTP 503 with Retry-After puts indexer into bounded cooldown cleanly.
	srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "180.5")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv503.Close()

	ix503, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "Maint503", Protocol: "newznab", BaseURL: srv503.URL, APIKey: "k3"})
	if err != nil {
		t.Fatal(err)
	}
	tested503, err := svc.Test(ctx, ix503.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tested503.HealthStatus != "cooldown" || tested503.CooldownUntil == nil {
		t.Fatalf("expected cooldown on HTTP 503 with Retry-After, got %+v", tested503)
	}
}

func TestCycle123TorznabMagnetAttrOverHTMLLinkV2InfoHashLargeCapsAndEmptyBody(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()

	// 1. Torznab feed where <link> is HTML details page and magnet is in <torznab:attr name="magneturl">,
	// plus a second item with a 64-char BitTorrent v2 infohash and text/html enclosure.
	v2Hash := strings.Repeat("ab", 32)
	wantMagnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Severance"
	wantMagnetXML := strings.ReplaceAll(wantMagnet, "&", "&amp;")
	srvFeed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Severance.S02E01.1080p.WEB-DL.H264-GRP</title>
      <link>https://tracker.example/torrent/555123/</link>
      <torznab:attr name="size" value="2147483648"/>
      <torznab:attr name="seeders" value="42"/>
      <torznab:attr name="magneturl" value="` + wantMagnetXML + `"/>
    </item>
    <item>
      <title>Dune.2021.2160p.WEB-DL.HEVC-GRP</title>
      <link>https://tracker.example/torrent/999000/</link>
      <enclosure url="https://tracker.example/torrent/999000/" length="0" type="text/html"/>
      <torznab:attr name="size" value="10737418240"/>
      <torznab:attr name="infohash" value="` + v2Hash + `"/>
    </item>
  </channel>
</rss>`))
	}))
	defer srvFeed.Close()

	if _, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "MagnetAttrs", Protocol: "torznab", BaseURL: srvFeed.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	results, _, err := svc.SearchAll(ctx, "Severance", "1080p-direct")
	if err != nil || len(results) != 2 {
		t.Fatalf("expected 2 results, got %d err=%v", len(results), err)
	}
	if results[0].Link != wantMagnet {
		t.Fatalf("expected torznab:attr magneturl over HTML details <link>, got %q", results[0].Link)
	}
	if !strings.HasPrefix(results[1].Link, "magnet:?xt=urn:btmh:1220"+v2Hash) {
		t.Fatalf("expected BitTorrent v2 magnet from 64-char infohash, got %q", results[1].Link)
	}

	// 2. Large Prowlarr /all <caps> XML (>300 KiB) succeeds without truncation.
	largeCapsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><caps><server title="Prowlarr All"/><categories>`)
		// Emit ~320 KiB of valid category XML (exceeds old 256 KiB cap)
		for i := 0; i < 4500; i++ {
			b.WriteString(`<category id="5000" name="TV Series Standard Definition and High Definition Category"/>`)
		}
		b.WriteString(`</categories></caps>`)
		_, _ = w.Write([]byte(b.String()))
	}))
	defer largeCapsSrv.Close()

	capsRes, err := svc.TestFeed(ctx, "torznab", largeCapsSrv.URL, "k2")
	if err != nil {
		t.Fatal(err)
	}
	if !capsRes.OK || capsRes.ServerTitle != "Prowlarr All" || capsRes.Categories != 4500 {
		t.Fatalf("expected large >300KiB caps XML to succeed, got %+v", capsRes)
	}

	// 3. Empty HTTP 200 body produces a clear error instead of raw XML EOF.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer emptySrv.Close()

	emptyRes, err := svc.TestFeed(ctx, "newznab", emptySrv.URL, "k3")
	if err != nil {
		t.Fatal(err)
	}
	if emptyRes.OK || !strings.Contains(strings.ToLower(emptyRes.Detail), "empty") {
		t.Fatalf("expected clear empty-body detail, got %+v", emptyRes)
	}
}
