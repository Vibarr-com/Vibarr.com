package downloads

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestRedactErrorScrubsSecretsURLsAndControlChars(t *testing.T) {
	ue := &url.Error{
		Op:  "Post",
		URL: "http://sab.local:8080/api?mode=addurl&apikey=SUPER_SECRET_123&name=https%3A%2F%2Fidx.local%2Fdl%3Fapikey%3DIDX_999",
		Err: errors.New("dial tcp: refused\r\nmagnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"),
	}
	got := RedactError(ue, "SUPER_SECRET_123", "IDX_999")
	for _, bad := range []string{"SUPER_SECRET_123", "IDX_999", "0123456789abcdef", "\r", "\n"} {
		if strings.Contains(got, bad) {
			t.Fatalf("redacted error still contains %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "magnet:[redacted]") {
		t.Fatalf("expected magnet redacted, got %q", got)
	}

	longMsg := RedactString(strings.Repeat("x", 500))
	if len(longMsg) > 310 {
		t.Fatalf("expected truncated string <= 310 bytes, got %d", len(longMsg))
	}

	pathLeak := RedactError(&url.Error{
		Op:  "Get",
		URL: "https://tracker.local/announce/PASSKEY_PATH_SECRET_42/download.torrent",
		Err: errors.New("connection reset"),
	})
	if strings.Contains(pathLeak, "PASSKEY_PATH_SECRET_42") {
		t.Fatalf("URL path secret leaked in redacted error: %q", pathLeak)
	}
}
