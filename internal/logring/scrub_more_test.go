package logring

import (
	"strings"
	"testing"
)

func TestScrubStringHeadersAndStreamPaths(t *testing.T) {
	cases := map[string]string{
		"Authorization: Basic dXNlcjpwYXNzd29yZDEyMw==":         "dXNlcjpwYXNzd29yZDEyMw",
		"Cookie: session=cookie-secret-91; other=1":             "cookie-secret-91",
		"GET http://iptv.example/live/someuser/xtpass77/123.ts": "xtpass77",
		"http://iptv.example/movie/someuser/xtpass78/9.mkv":     "xtpass78",
		"> AUTHINFO PASS nntp-secret-42":                        "nntp-secret-42",
	}
	for in, secret := range cases {
		if out := ScrubString(in); strings.Contains(out, secret) {
			t.Errorf("ScrubString(%q) = %q leaks %q", in, out, secret)
		}
	}
	if out := ScrubString("Basic settings saved"); out != "Basic settings saved" {
		t.Errorf("plain text changed: %q", out)
	}
	if out := ScrubString("/library/movie/Some Film (2020)/file.mkv"); out != "/library/movie/Some Film (2020)/file.mkv" {
		t.Errorf("plain library path changed: %q", out)
	}
}
