package iptv

import (
	"strings"
	"testing"
)

// Panels that take credentials as path segments after a script name (get.php/<user>/<pass>/...) must be
// masked like the extension-less /get/<user>/<pass> form.
func TestRedactURLMasksCredentialsAfterScriptName(t *testing.T) {
	for _, raw := range []string{
		"http://tv.example:8080/epg.php/alice/s3cretpw/guide.xml",
		"http://tv.example:8080/get.php/alice/s3cretpw/m3u_plus",
		"https://tv.example/xmltv.php/alice/s3cretpw",
		"http://tv.example/playlist.m3u8/alice/s3cretpw/all",
	} {
		got := RedactURL(raw)
		if strings.Contains(got, "alice") || strings.Contains(got, "s3cretpw") {
			t.Errorf("RedactURL(%q) = %q leaks path credentials", raw, got)
		}
		if !strings.Contains(got, "tv.example") {
			t.Errorf("RedactURL(%q) = %q should keep the host", raw, got)
		}
	}
	// Ordinary file paths under a keyword-like script are left readable.
	if got := RedactURL("http://tv.example/get.php"); got != "http://tv.example/get.php" {
		t.Errorf("plain script URL changed: %q", got)
	}
}
