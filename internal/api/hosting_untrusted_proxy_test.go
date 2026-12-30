package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

type hostingProxyNotice struct {
	DetectedIP     string `json:"detected_ip"`
	TrustedPeer    bool   `json:"trusted_peer"`
	UntrustedProxy bool   `json:"untrusted_proxy"`
	ProxyPeer      string `json:"proxy_peer"`
}

func getHostingNotice(t *testing.T, h http.Handler, remoteAddr string, cookie *http.Cookie, hdr map[string]string) hostingProxyNotice {
	t.Helper()
	rec := doAs(h, http.MethodGet, "/api/v1/system/hosting", "", remoteAddr, cookie, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET hosting from %s: %d %s", remoteAddr, rec.Code, rec.Body.String())
	}
	var got hostingProxyNotice
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// A reverse proxy that is not in the trusted list yet is named, so the owner can trust it with
// one step; until then its headers decide nothing.
func TestHostingReportsProxyThatIsNotTrustedYet(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	forwarded := map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Forwarded-Proto": "https"}

	got := getHostingNotice(t, h, "172.18.0.5:40000", ownerC, forwarded)
	if !got.UntrustedProxy || got.ProxyPeer != "172.18.0.5" {
		t.Errorf("private proxy not trusted yet: untrusted_proxy=%v proxy_peer=%q, want true and 172.18.0.5", got.UntrustedProxy, got.ProxyPeer)
	}
	if got.DetectedIP != "172.18.0.5" || got.TrustedPeer {
		t.Errorf("headers from an untrusted proxy were believed: detected_ip=%q trusted_peer=%v", got.DetectedIP, got.TrustedPeer)
	}

	// A sender on the public internet is reported, but never offered for trusting.
	got = getHostingNotice(t, h, "198.51.100.7:40000", ownerC, forwarded)
	if !got.UntrustedProxy || got.ProxyPeer != "" {
		t.Errorf("public sender: untrusted_proxy=%v proxy_peer=%q, want true and no address", got.UntrustedProxy, got.ProxyPeer)
	}

	// No proxy headers: nothing to report.
	got = getHostingNotice(t, h, "172.18.0.5:40000", ownerC, nil)
	if got.UntrustedProxy || got.ProxyPeer != "" {
		t.Errorf("direct request: untrusted_proxy=%v proxy_peer=%q, want neither", got.UntrustedProxy, got.ProxyPeer)
	}

	// Once the proxy is trusted the notice goes away and its headers count.
	if rec := doAs(h, http.MethodPatch, "/api/v1/system/hosting", `{"trusted_proxies":["127.0.0.1/32","172.18.0.5/32"]}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("trusting the proxy: %d %s", rec.Code, rec.Body.String())
	}
	got = getHostingNotice(t, h, "172.18.0.5:40000", ownerC, forwarded)
	if got.UntrustedProxy || got.ProxyPeer != "" || !got.TrustedPeer || got.DetectedIP != "203.0.113.9" {
		t.Errorf("trusted proxy: %+v, want no notice, trusted_peer and the visitor address", got)
	}
}
