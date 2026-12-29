package webhooks

import (
	"strings"
	"testing"
)

func TestRedactedURLMasksTokenBehindOddProviderPaths(t *testing.T) {
	const secret = "S3CRETtokenVALUE99"
	cases := []struct{ kind, url string }{
		{"discord", "https://discord.com/api/webhooks//123/" + secret},
		{"discord", "https://proxy.example/webhooks/x/y/api/webhooks/123/" + secret},
		{"slack", "https://hooks.slack.com/services//T0/B0/" + secret},
		{"slack", "https://proxy.example/services/a/b/c/services/T0/B0/" + secret},
		{"homeassistant", "http://ha.example:8123/api/webhook//" + secret},
		{"homeassistant", "http://ha.example:8123/webhook/x/api/webhook/" + secret},
		{"apprise", "http://apprise.example:8000/notify//" + secret},
		{"apprise", "http://apprise.example:8000/apprise/notify/a/" + secret},
		{"telegram", "https://tg.example/botapi/bot123456:" + secret + "/sendMessage?chat_id=1"},
	}
	for _, c := range cases {
		if red := RedactedURL(c.kind, c.url); strings.Contains(red, secret) {
			t.Errorf("%s: token left readable in %s", c.kind, red)
		}
		reply := "no route for " + c.url
		if got := scrubURLSecrets(c.kind, c.url, reply); strings.Contains(got, secret) {
			t.Errorf("%s: token left readable in scrubbed reply %s", c.kind, got)
		}
	}
}

func TestRedactedURLKeepsPublicProviderParts(t *testing.T) {
	cases := []struct{ kind, url, want string }{
		{"discord", "https://discord.com/api/webhooks/123/tok", "https://discord.com/api/webhooks/123/"},
		{"slack", "https://hooks.slack.com/services/T0/B0/tok", "https://hooks.slack.com/services/T0/B0/"},
	}
	for _, c := range cases {
		if red := RedactedURL(c.kind, c.url); !strings.HasPrefix(red, c.want) || strings.Contains(red, "tok") {
			t.Errorf("%s: got %s", c.kind, red)
		}
	}
}
