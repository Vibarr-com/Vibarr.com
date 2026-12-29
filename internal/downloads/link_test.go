package downloads

import (
	"strings"
	"testing"
)

func TestValidateReleaseLink(t *testing.T) {
	hexHash := "0123456789abcdef0123456789abcdef01234567"
	// Base32 of 20 zero bytes = 32 'A' chars
	b32Hash := strings.Repeat("A", 32)

	valid := []struct {
		proto string
		link  string
	}{
		{"usenet", "https://nzbgeek.info/api?t=get&id=123&apikey=abc"},
		{"usenet", "http://192.168.1.5:9696/1/download?apikey=xyz"},
		{"usenet", "http://localhost:9696/download"},
		{"torrent", "https://tracker.local/dl/123.torrent"},
		{"torrent", "magnet:?xt=urn:btih:" + hexHash + "&dn=Dune"},
		{"torrent", "magnet:?xt=urn:btih:" + b32Hash + "&dn=Dune"},
	}
	for _, tc := range valid {
		if err := ValidateReleaseLink(tc.proto, tc.link); err != nil {
			t.Errorf("expected valid (%s, %q), got err=%v", tc.proto, tc.link, err)
		}
	}

	invalid := []struct {
		proto string
		link  string
	}{
		{"usenet", "magnet:?xt=urn:btih:" + hexHash},
		{"torrent", "file:///etc/passwd"},
		{"usenet", "javascript:alert(1)"},
		{"usenet", "data:text/plain;base64,QQ=="},
		{"usenet", "ftp://example.com/file.nzb"},
		{"usenet", ""},
		{"usenet", "   "},
		{"usenet", "http://a.local/\r\nX-Injected: 1"},
		{"usenet", "http://user:pw@host.local/dl"},
		{"usenet", "http://169.254.169.254/latest/meta-data"},
		{"usenet", "http://[fe80::1]/secret"},
		{"usenet", "http://metadata.google.internal/computeMetadata/v1/"},
		{"usenet", "http://0.0.0.0/"},
		{"torrent", "magnet:?dn=NoInfoHash"},
		{"torrent", "magnet:?xt=urn:btih:short"},
		{"usenet", "https://example.com/" + strings.Repeat("a", 8200)},
	}
	for _, tc := range invalid {
		if err := ValidateReleaseLink(tc.proto, tc.link); err == nil {
			t.Errorf("expected invalid (%s, %q) to be rejected", tc.proto, tc.link)
		}
	}

	if got := ExtractBTIHHex("magnet:?xt=urn:btih:" + hexHash); got != hexHash {
		t.Fatalf("ExtractBTIHHex hex=%q want %q", got, hexHash)
	}
	if got := ExtractBTIHHex("magnet:?xt=urn:btih:" + b32Hash); got != strings.Repeat("0", 40) {
		t.Fatalf("ExtractBTIHHex base32=%q want 40 zeros", got)
	}
}
