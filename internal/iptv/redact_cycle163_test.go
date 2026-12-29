package iptv

import (
	"strings"
	"testing"
)

func TestCycle163RedactURLMasksIPTVAndEPGPathCredentials(t *testing.T) {
	cases := []struct {
		raw   string
		leaks []string
	}{
		{
			raw:   "https://epg.example.test/ipt/1234567/SecretToken99/Default",
			leaks: []string{"1234567", "SecretToken99"},
		},
		{
			raw:   "https://tv.example.test/iptv/9876543/MyPassWord42/Default",
			leaks: []string{"9876543", "MyPassWord42"},
		},
	}
	for _, tc := range cases {
		got := RedactURL(tc.raw)
		for _, leak := range tc.leaks {
			if strings.Contains(got, leak) {
				t.Fatalf("RedactURL(%q) leaked %q in %q", tc.raw, leak, got)
			}
		}
		if !strings.Contains(got, "/Default") {
			t.Fatalf("RedactURL(%q) lost trailing path segment in %q", tc.raw, got)
		}
	}
}
