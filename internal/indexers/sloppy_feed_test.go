package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func searchSloppyFeed(t *testing.T, contentType, body string) ([]SearchResult, Indexer) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "Sloppy", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	results, _, err := svc.SearchAll(ctx, "anything", "")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 || list[0].ID != ix.ID {
		t.Fatalf("List: %v %+v", err, list)
	}
	return results, list[0]
}

func TestSearchReadsAFeedWithABareAmpersandInATitle(t *testing.T) {
	results, ix := searchSloppyFeed(t, "application/rss+xml", `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item><title>Fast & Furious 2001 1080p BluRay</title><link>http://example.test/get?id=1&x=2</link></item>
  <item><title>Law.and.Order.S01E01.720p</title><link>http://example.test/2.nzb</link></item>
</channel></rss>`)
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2 (last_error=%q)", len(results), ix.LastError)
	}
	if results[0].Title != "Fast & Furious 2001 1080p BluRay" || results[0].Link != "http://example.test/get?id=1&x=2" {
		t.Fatalf("first result read wrong: %+v", results[0])
	}
	if ix.HealthStatus != "healthy" {
		t.Fatalf("indexer marked %q (%q) for a readable feed", ix.HealthStatus, ix.LastError)
	}
}

func TestSearchKeepsTheReleasesReadBeforeAnAnswerWasCutOff(t *testing.T) {
	results, ix := searchSloppyFeed(t, "application/rss+xml", `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item><title>Whole.One.1080p</title><link>http://example.test/1.nzb</link></item>
  <item><title>Whole.Two.1080p</title><link>http://example.test/2.nzb</link></item>
  <item><title>Cut.Off.Thr`)
	if len(results) != 2 || results[0].Title != "Whole.One.1080p" || results[1].Title != "Whole.Two.1080p" {
		t.Fatalf("got %+v, want the two whole releases (last_error=%q)", results, ix.LastError)
	}
}

func TestSearchStillRejectsAnswersThatAreNotAFeed(t *testing.T) {
	for name, body := range map[string]string{
		"cut off before any release": `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Cut.Off`,
		"plain text":                 `Service temporarily & unexpectedly unavailable`,
		"other xml with items":       `<listing><channel><item><title>Not.A.Feed & more</title></item></channel></listing`,
		"html page with an item tag": `<html><body><channel><item><title>Login & continue</title></item></channel><br></body></html>`,
	} {
		results, ix := searchSloppyFeed(t, "text/plain", body)
		if len(results) != 0 || ix.HealthStatus == "healthy" || strings.TrimSpace(ix.LastError) == "" {
			t.Errorf("%s: results=%d status=%q last_error=%q", name, len(results), ix.HealthStatus, ix.LastError)
		}
	}
}
