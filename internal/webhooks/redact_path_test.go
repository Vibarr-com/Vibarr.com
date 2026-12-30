package webhooks

import (
	"net/url"
	"strings"
	"testing"
)

func TestRedactedURLMasksPathSecretsForEveryKind(t *testing.T) {
	const mask = "••••••••"
	cases := []struct {
		name, kind, raw, wantPath string
	}{
		{"short ntfy topic", "ntfy", "https://ntfy.example/my-alerts", "/" + mask},
		{"long ntfy topic", "ntfy", "https://ntfy.example/my-very-long-private-topic", "/" + mask},
		{"ntfy under a sub-path", "ntfy", "https://home.example/ntfy/my-alerts", "/" + mask + "/" + mask},
		{"telegram saved as generic", "generic", "https://api.telegram.example/bot123456:ABCDEFsecret/sendMessage?chat_id=77", "/" + mask + "/" + mask},
		{"catch hook saved as generic", "generic", "https://hooks.example.com/hooks/catch/1234567/abc12de/", "/hooks/" + mask + "/" + mask + "/" + mask + "/"},
		{"one long generic segment", "generic", "https://hooks.example.com/secretTokenValue123456", "/" + mask},
		{"one short generic segment", "generic", "https://hooks.example.com/webhook", "/webhook"},
		{"slack type on another server", "slack", "https://chat.example.com/hooks/abc123def", "/hooks/" + mask},
		{"slack keeps its ids", "slack", "https://hooks.slack.com/services/T01/B02/abc123", "/services/T01/B02/" + mask},
		{"gotify route", "gotify", "https://home.example/gotify/message?token=abc", "/gotify/message"},
		{"pushover route", "pushover", "https://api.pushover.net/1/messages.json?token=abc&user=def", "/1/messages.json"},
	}
	for _, c := range cases {
		u, err := url.Parse(RedactedURL(c.kind, c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Path != c.wantPath {
			t.Errorf("%s: path = %q, want %q", c.name, u.Path, c.wantPath)
		}
	}
}

func TestScrubMasksTheWholeTokenWhenASegmentIsPartOfIt(t *testing.T) {
	got := scrubURLSecrets("generic", "https://hooks.example.com/hooks/abcd/abcd1234efgh", "no hook abcd1234efgh here")
	if strings.Contains(got, "1234efgh") {
		t.Fatalf("part of the token is still shown: %q", got)
	}
}

func TestProviderErrorKeepsReasonAndMasksSecrets(t *testing.T) {
	raw := "https://hooks.example.com/api/message/abc/123token"
	got := extractProviderError("generic", raw, []byte(`{"message":"quota reached for abc\/123token"}`))
	if !strings.Contains(got, "quota reached") {
		t.Fatalf("the reason was lost: %q", got)
	}
	if strings.Contains(got, "123token") {
		t.Fatalf("the token is still shown: %q", got)
	}
}
