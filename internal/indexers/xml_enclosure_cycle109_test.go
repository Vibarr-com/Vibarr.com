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

func TestSearchHandlesControlCharsHTMLEntitiesOpaqueEnclosuresAndRelativeURLs(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()

	// Feed mimics real-world Newznab/Prowlarr quirks:
	// 1. UTF-8 BOM + illegal XML 1.0 control bytes (\x0b, \x04) in description/title
	// 2. HTML entities (&nbsp;, &mdash;, &eacute;) in XML
	// 3. <link> points to HTML details page while <enclosure> has type="application/octet-stream" or blank type
	// 4. Relative download URL in <enclosure url="/getnzb/42?apikey=test">
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		body := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
  <channel>
    <item>
      <title>Am&eacute;lie.2001.1080p.BluRay.x265-GRP`+"\x0b"+`</title>
      <description>Great&nbsp;release&mdash;verified`+"\x04"+`</description>
      <link>`+srvURL+`/details/42</link>
      <enclosure url="/getnzb/42?r=abc" length="4294967296" type="application/octet-stream"/>
    </item>
    <item>
      <title>Dune.2021.2160p.WEB-DL.HEVC-GRP</title>
      <link>`+srvURL+`/details/99</link>
      <enclosure url="https://dl.example.invalid/99.nzb" length="10737418240" type=""/>
    </item>
  </channel>
</rss>`)...)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	srvURL = srv.URL

	if _, err := svc.Add(ctx, indexers.AddIndexerInput{
		Name: "QuirkyNZB", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k1",
	}); err != nil {
		t.Fatalf("Add indexer: %v", err)
	}

	results, _, err := svc.SearchAll(ctx, "Amelie", "1080p-direct")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 parsed results despite control chars & HTML entities, got %d", len(results))
	}
	if !strings.Contains(results[0].Title, "Amélie.2001") {
		t.Fatalf("expected decoded HTML entity in title, got %q", results[0].Title)
	}
	wantRel := srv.URL + "/getnzb/42?r=abc"
	if results[0].Link != wantRel {
		t.Fatalf("expected resolved relative enclosure link %q (not HTML details <link>), got %q", wantRel, results[0].Link)
	}
	if results[1].Link != "https://dl.example.invalid/99.nzb" {
		t.Fatalf("expected blank-type enclosure URL preferred over details <link>, got %q", results[1].Link)
	}
}

func TestTestFeedSurfacesHTTP429RetryAfter(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := indexers.NewService(dbm, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	res, err := svc.TestFeed(context.Background(), "newznab", srv.URL, "k1")
	if err != nil {
		t.Fatalf("TestFeed: %v", err)
	}
	if res.OK || !strings.Contains(res.Detail, "429") || !strings.Contains(res.Detail, "120") {
		t.Fatalf("expected HTTP 429 with Retry-After detail, got %+v", res)
	}
}
