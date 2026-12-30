package api

import "testing"

func TestIsPlainHostPortAcceptsOnlyBareHosts(t *testing.T) {
	for host, want := range map[string]bool{
		"media.example.com":      true,
		"media.example.com:9705": true,
		"localhost:9705":         true,
		"192.0.2.10:9705":        true,
		"[2001:db8::1]:9705":     true,
		"[2001:db8::1]":          true,
		"":                       false,
		"evil.example/path":      false,
		"user@evil.example":      false,
		"evil.example:99999":     false,
		"evil.example:abc":       false,
		"a b.example":            false,
		`evil.example"><script>`: false,
		"evil.example#frag":      false,
		"evil.example?x=1":       false,
		"..example.com":          false,
		"-example.com":           false,
		"[not-an-ip]:80":         false,
	} {
		if got := isPlainHostPort(host); got != want {
			t.Errorf("isPlainHostPort(%q) = %v, want %v", host, got, want)
		}
	}
}
