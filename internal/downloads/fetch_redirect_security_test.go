package downloads

import (
	"net/http"
	"net/url"
	"testing"
)

func TestReleaseFetchRedirectStripsSecretsAndBlocksPrivatePivots(t *testing.T) {
	origReq, _ := http.NewRequest(http.MethodGet, "https://203.0.113.10/getnzb?id=1&apikey=s1&passkey=p2&token=t3&secret=s4", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "https://198.51.100.20/file.nzb?id=1&apikey=s1&passkey=p2&token=t3&secret=s4", nil)
	nextReq.Header.Set("X-Api-Key", "k1")
	nextReq.Header.Set("Authorization", "Bearer a1")
	nextReq.Header.Set("Cookie", "sid=c1")

	if err := releaseFetchCheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("public-to-public redirect should succeed with secrets stripped: %v", err)
	}
	for _, h := range []string{"X-Api-Key", "Authorization", "Cookie"} {
		if got := nextReq.Header.Get(h); got != "" {
			t.Errorf("header %s leaked on cross-host release redirect: %q", h, got)
		}
	}
	q := nextReq.URL.Query()
	for _, k := range []string{"apikey", "passkey", "token", "secret"} {
		if q.Get(k) != "" {
			t.Errorf("query param %s leaked on cross-host release redirect: %q", k, q.Get(k))
		}
	}
	if q.Get("id") != "1" {
		t.Errorf("non-secret param id lost: %q", q.Get("id"))
	}

	blocked := []struct {
		name string
		from string
		to   string
	}{
		{"public to loopback", "https://203.0.113.10/nzb", "https://127.0.0.1:9705/api/v1/settings"},
		{"public to LAN", "https://203.0.113.10/nzb", "https://192.168.1.1/admin"},
		{"LAN to loopback", "http://192.168.1.50:9696/nzb", "http://127.0.0.1:9705/api/v1/settings"},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			u1, _ := url.Parse(tc.from)
			u2, _ := url.Parse(tc.to)
			if err := releaseFetchCheckRedirect(&http.Request{URL: u2, Header: http.Header{}}, []*http.Request{{URL: u1, Header: http.Header{}}}); err == nil {
				t.Fatalf("expected release redirect %s -> %s to be blocked", tc.from, tc.to)
			}
		})
	}
}
