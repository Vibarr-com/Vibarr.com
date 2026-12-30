package downloads

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchReleasePayloadFailsFastOnIndexer410Gone(t *testing.T) {
	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer idxSrv.Close()

	_, err := fetchReleasePayload(context.Background(), "usenet", idxSrv.URL+"/getnzb/99?apikey=SECRET")
	if err == nil || !errors.Is(err, errPolicyRejected) || !strings.Contains(err.Error(), "HTTP 410") {
		t.Fatalf("HTTP 410: expected errPolicyRejected with HTTP 410, got %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks the indexer key: %v", err)
	}
}

func TestFetchReleasePayloadDetectsHTMLPagesForUsenetAndTorrent(t *testing.T) {
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>Cloudflare challenge</body></html>`)
	}))
	defer htmlSrv.Close()

	for _, tc := range []struct {
		proto string
		want  string
	}{
		{"usenet", "returned HTML page instead of .nzb"},
		{"torrent", "returned HTML page instead of .torrent"},
	} {
		_, err := fetchReleasePayload(context.Background(), tc.proto, htmlSrv.URL+"/dl")
		if err == nil || !errors.Is(err, errPolicyRejected) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s HTML response: expected %q, got %v", tc.proto, tc.want, err)
		}
	}

	// Valid NZB containing "<html>" in subject must NOT be falsely rejected as HTML.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="Intro &lt;html&gt; Guide"><segments><segment bytes="10" number="1">a</segment></segments></file></nzb>`)
	}))
	defer okSrv.Close()
	if got, err := fetchReleasePayload(context.Background(), "usenet", okSrv.URL+"/nzb"); err != nil || len(got.Bytes) == 0 {
		t.Fatalf("valid NZB should pass: err=%v", err)
	}
}

func TestCheckReleaseDialAddressBlocksNAT64Metadata(t *testing.T) {
	blocked := []string{
		"169.254.169.254:80",
		"[fe80::1]:443",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[64:ff9b::a9fe:a9fe]:443",
		"[64:ff9b::0.0.0.0]:80",
		"[64:ff9b::224.0.0.1]:80",
	}
	for _, addr := range blocked {
		if err := checkReleaseDialAddress(addr); err == nil || !errors.Is(err, errPolicyRejected) {
			t.Fatalf("expected %s to be blocked with errPolicyRejected, got %v", addr, err)
		}
	}
	allowed := []string{
		"127.0.0.1:9696",
		"192.168.1.50:9696",
		"10.0.0.5:8080",
		"[::1]:9696",
		"[64:ff9b::1.1.1.1]:443",
	}
	for _, addr := range allowed {
		if err := checkReleaseDialAddress(addr); err != nil {
			t.Fatalf("expected %s to be allowed, got %v", addr, err)
		}
	}
}
