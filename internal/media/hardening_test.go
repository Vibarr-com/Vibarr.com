package media

import (
	"context"
	"strings"
	"testing"
)

func TestInspectLoopbackHTTPRejectsUserinfoBypass(t *testing.T) {
	badURLs := []string{
		"http://127.0.0.1:1@evil.example/s/abc",
		"http://127.0.0.1:99999/s/abc",
		"http://127.0.0.1:0/s/abc",
		"https://127.0.0.1:8080/s/abc",
		"http://127.0.0.1:8080/s/abc\r\n",
		"http://[::1]:8080/s/abc",
	}
	for _, u := range badURLs {
		if _, err := InspectLoopbackHTTP(context.Background(), u, "clip.mkv", 1024); err == nil {
			t.Errorf("InspectLoopbackHTTP(%q) succeeded, expected rejection", u)
		}
	}
	if !isValidLoopbackHTTPURL("http://127.0.0.1:41234/s/abc123") {
		t.Fatal("expected valid 127.0.0.1 loopback HTTP URL to pass")
	}
}

func TestTailBufBoundsOutputSize(t *testing.T) {
	tb := &tailBuf{max: 16}
	_, _ = tb.Write([]byte(strings.Repeat("a", 100)))
	_, _ = tb.Write([]byte("TAIL"))
	got := tb.String()
	if len(got) > 16 || !strings.HasSuffix(got, "TAIL") {
		t.Fatalf("tailBuf output = %q (len=%d), want <=16 bytes ending in TAIL", got, len(got))
	}
}
