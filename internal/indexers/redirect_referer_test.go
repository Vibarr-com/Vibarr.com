package indexers

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIndexerClientDisablesProxyAndStripsRefererOnCrossHostRedirect(t *testing.T) {
	c := newIndexerHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport")
	}
	if tr.Proxy != nil {
		t.Fatalf("expected indexer transport Proxy=nil so environment proxies cannot bypass SSRF checks")
	}

	origReq, _ := http.NewRequest(http.MethodGet, "https://indexer.example.com/api?t=search&apikey=SECRET123", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "https://other.example.net/get?apikey=SECRET123", nil)
	nextReq.Header.Set("Referer", origReq.URL.String())
	nextReq.Header.Set("X-Api-Key", "SECRET123")
	nextReq.Header.Set("Authorization", "Bearer SECRET123")
	nextReq.Header.Set("Cookie", "sid=SECRET123")

	// Simulate two public IPs so CheckRedirect reaches header/query stripping without external DNS.
	origIPReq, _ := http.NewRequest(http.MethodGet, "https://93.184.216.34/api?t=search&apikey=SECRET123", nil)
	nextIPReq, _ := http.NewRequest(http.MethodGet, "https://93.184.216.35/get?apikey=SECRET123", nil)
	nextIPReq.Header.Set("Referer", origIPReq.URL.String())
	nextIPReq.Header.Set("X-Api-Key", "SECRET123")
	nextIPReq.Header.Set("Authorization", "Bearer SECRET123")
	nextIPReq.Header.Set("Cookie", "sid=SECRET123")

	if err := c.CheckRedirect(nextIPReq, []*http.Request{origIPReq}); err != nil {
		t.Fatalf("unexpected redirect error: %v", err)
	}
	if got := nextIPReq.Header.Get("Referer"); got != "" {
		t.Fatalf("expected Referer stripped on cross-host redirect, got %q", got)
	}
	if strings.Contains(nextIPReq.URL.RawQuery, "SECRET123") {
		t.Fatalf("expected apikey query param stripped, got %q", nextIPReq.URL.RawQuery)
	}
	if nextIPReq.Header.Get("X-Api-Key") != "" || nextIPReq.Header.Get("Authorization") != "" || nextIPReq.Header.Get("Cookie") != "" {
		t.Fatalf("expected sensitive headers stripped on cross-host redirect")
	}
}

func TestResolveFeedLinkDoesNotInheritAPIKeyQuery(t *testing.T) {
	base, err := url.Parse("https://indexer.example.com/api?t=search&q=test&apikey=SECRET999")
	if err != nil {
		t.Fatal(err)
	}
	got := resolveFeedLink(base, "#item1")
	if strings.Contains(got, "SECRET999") || strings.Contains(got, "apikey") {
		t.Fatalf("relative fragment link must not inherit base apikey query: %q", got)
	}
	gotPath := resolveFeedLink(base, "/getnzb/42")
	if gotPath != "https://indexer.example.com/getnzb/42" {
		t.Fatalf("expected clean absolute path link, got %q", gotPath)
	}
}

func TestTruncateIndexerErrPreservesUTF8(t *testing.T) {
	in := strings.Repeat("é", 300)
	out := truncateIndexerErr(in, 240)
	if !utf8.ValidString(out) {
		t.Fatalf("truncated error is not valid UTF-8")
	}
	if len([]rune(out)) != 240 || !strings.HasSuffix(out, "...") {
		t.Fatalf("expected 240 runes ending with ..., got %d runes", len([]rune(out)))
	}
}

func TestRedirectDialScopeBlocksDNSRebindingAtConnectTime(t *testing.T) {
	if err := checkRedirectDialAddress("127.0.0.1:9705", indexerDialScope{blockPrivate: true, blockLoopback: true}); err == nil {
		t.Fatalf("expected loopback dial blocked under public redirect scope")
	}
	if err := checkRedirectDialAddress("192.168.1.50:8080", indexerDialScope{blockPrivate: true, blockLoopback: true}); err == nil {
		t.Fatalf("expected RFC1918 dial blocked under public redirect scope")
	}
	if err := checkRedirectDialAddress("93.184.216.34:443", indexerDialScope{blockPrivate: true, blockLoopback: true}); err != nil {
		t.Fatalf("expected public IP dial allowed under public redirect scope, got %v", err)
	}
}
