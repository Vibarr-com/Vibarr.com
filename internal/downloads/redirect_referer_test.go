package downloads

import (
	"net/http"
	"net/url"
	"testing"
)

func TestCheckReleaseRedirectStripsRefererOnCrossHost(t *testing.T) {
	origURL, _ := url.Parse("https://indexer.example.com/getnzb/123?apikey=SUPERSECRET")
	nextURL, _ := url.Parse("https://cdn.other-host.example/file.nzb?passkey=SUPERSECRET&sig=1")

	origReq := &http.Request{URL: origURL, Header: http.Header{}}
	nextReq := &http.Request{
		URL: nextURL,
		Header: http.Header{
			"Referer":       []string{origURL.String()},
			"X-Api-Key":     []string{"SUPERSECRET"},
			"Authorization": []string{"Bearer tok"},
			"Cookie":        []string{"sid=1"},
		},
	}

	if err := releaseFetchCheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("releaseFetchCheckRedirect: %v", err)
	}
	for _, h := range []string{"Referer", "X-Api-Key", "Authorization", "Cookie"} {
		if got := nextReq.Header.Get(h); got != "" {
			t.Errorf("expected %s header stripped on cross-host redirect, got %q", h, got)
		}
	}
	if got := nextReq.URL.RawQuery; got != "sig=1" {
		t.Errorf("expected the first host's key stripped and the rest kept on cross-host redirect, got %q", got)
	}
}
