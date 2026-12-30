package downloads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCheckReleaseDialAddressBracketedIPv6(t *testing.T) {
	for _, bad := range []string{
		"169.254.169.254:80",
		"100.100.100.200:80",
		"[fd00:ec2::254]",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[fe80::1]:8080",
		"0.0.0.0:8080",
		"[::]:8080",
	} {
		if err := checkReleaseDialAddress(bad); err == nil {
			t.Errorf("expected checkReleaseDialAddress(%q) to block", bad)
		}
	}
	for _, ok := range []string{
		"127.0.0.1:8080",
		"[::1]",
		"[::1]:8080",
		"10.255.0.1:8080",
		"192.168.1.10:9091",
		"172.18.0.5:6789",
	} {
		if err := checkReleaseDialAddress(ok); err != nil {
			t.Errorf("expected checkReleaseDialAddress(%q) to allow, got %v", ok, err)
		}
	}
}

func TestFetchReleasePayloadStripsAPIKeyOnCrossHostRedirect(t *testing.T) {
	var seenQuery string
	var seenAuth string
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="test"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="100" number="1">id@example</segment></segments></file></nzb>`))
	}))
	defer dest.Close()

	destURL, _ := url.Parse(dest.URL)
	diffHost := "http://localhost:" + destURL.Port() + "/download.nzb?apikey=LEAK_ME&user=LEAK_ME&sig=ok"

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, diffHost, http.StatusFound)
	}))
	defer origin.Close()

	fp, err := fetchReleasePayload(context.Background(), "usenet", origin.URL+"/get?apikey=LEAK_ME")
	if err != nil {
		t.Fatalf("fetchReleasePayload failed: %v", err)
	}
	if len(fp.Bytes) == 0 {
		t.Fatalf("expected NZB bytes to be fetched")
	}
	if strings.Contains(seenQuery, "LEAK_ME") || strings.Contains(strings.ToLower(seenQuery), "apikey") {
		t.Fatalf("expected the original API key stripped on cross-host redirect, got %q", seenQuery)
	}
	if !strings.Contains(seenQuery, "sig=ok") {
		t.Fatalf("expected legitimate CDN sig parameter preserved, got %q", seenQuery)
	}
	if seenAuth != "" {
		t.Fatalf("expected empty Authorization header, got %q", seenAuth)
	}
}

func TestFetchReleasePayloadKeepsRedirectTargetOwnKey(t *testing.T) {
	const nzb = `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="test"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="100" number="1">id@example</segment></segments></file></nzb>`
	var seenQuery string
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		q := r.URL.Query()
		if q.Get("apikey") != "DEST_OWN_KEY" || q.Get("token") != "DEST_SIGNED" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = w.Write([]byte(nzb))
	}))
	defer dest.Close()

	destURL, _ := url.Parse(dest.URL)
	diffHost := "http://localhost:" + destURL.Port() + "/download.nzb?apikey=DEST_OWN_KEY&token=DEST_SIGNED&id=7"

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, diffHost, http.StatusFound)
	}))
	defer origin.Close()

	fp, err := fetchReleasePayload(context.Background(), "usenet", origin.URL+"/get?apikey=ORIGIN_KEY")
	if err != nil {
		t.Fatalf("download through a redirect that carries the target's own key failed: %v (target saw %q)", err, seenQuery)
	}
	if len(fp.Bytes) == 0 {
		t.Fatal("expected NZB bytes to be fetched")
	}
	if strings.Contains(seenQuery, "ORIGIN_KEY") {
		t.Fatalf("the original host's key reached the redirect target: %q", seenQuery)
	}
}
