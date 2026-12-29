package iptv

import (
	"errors"
	"strings"
	"testing"
)

// Providers answer a wrong login or an expired plan with a short message or JSON instead of a
// playlist. That is reported as such, not as a playlist without channels.
func TestParseM3URejectsProviderMessages(t *testing.T) {
	for name, body := range map[string]string{
		"json login error": `{"user_info":{"auth":0}}`,
		"json list":        `[]`,
		"plain text":       "Your account has expired. Please renew.\nContact support.\n",
	} {
		if _, err := ParseM3U(strings.NewReader(body)); !errors.Is(err, ErrProviderMessage) {
			t.Errorf("%s: got %v, want ErrProviderMessage", name, err)
		}
	}
	// A bare list of links without a header is still a playlist.
	chans, err := ParseM3U(strings.NewReader("http://tv.example/one.ts\nhttp://tv.example/two.ts\n"))
	if err != nil || len(chans) != 2 {
		t.Fatalf("bare link list: %v %d", err, len(chans))
	}
}
