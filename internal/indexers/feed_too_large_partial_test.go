package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOversizedFeedStillGivesTheReleasesInItsFirstPart(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel>`)
	pad := strings.Repeat("x", 64<<10)
	for i := 0; i < 70; i++ {
		fmt.Fprintf(&b, `<item><title>Big.Feed.Release.%02d.1080p</title><link>http://example.test/%d.nzb</link><description>%s</description></item>`, i, i, pad)
	}
	b.WriteString(`</channel></rss>`)
	body := b.String()
	if len(body) <= maxFeedBytes {
		t.Fatalf("test feed is %d bytes, must be over %d", len(body), maxFeedBytes)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	if _, err := svc.Add(ctx, AddIndexerInput{Name: "BigFeed", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	report := &SearchReport{}
	results, _, err := svc.SearchAll(WithSearchReport(ctx, report), "anything", "")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) < 60 || len(results) >= 70 {
		t.Fatalf("got %d releases from the first 4 MB of a 70-release feed, want 60 to 69", len(results))
	}
	if results[0].Title != "Big.Feed.Release.00.1080p" || results[len(results)-1].Link == "" {
		t.Fatalf("releases read wrong: first=%+v last=%+v", results[0], results[len(results)-1])
	}
	if failed, why := report.AllFailed(); failed {
		t.Fatalf("search counted as failed (%s) although releases were read", why)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List: %v %+v", err, list)
	}
	if list[0].ConsecutiveFailures != 0 || !strings.Contains(list[0].LastError, "larger than 4 MB") {
		t.Fatalf("failures=%d last_error=%q, want 0 and a feed-size note", list[0].ConsecutiveFailures, list[0].LastError)
	}
}
