package webhooks

import (
	"strings"
	"testing"
)

func TestRedactedURLMasksLongQueryValuesWhateverTheirName(t *testing.T) {
	const secret = "S3CRETtokenVALUE99"
	for _, raw := range []string{
		"https://hooks.example/in?id=" + secret,
		"https://hooks.example/in?access=" + secret + "&room=7",
		"https://hooks.example/in?" + secret,
		"https://hooks.example/in?room=7&" + secret + "=",
	} {
		if red := RedactedURL("webhook", raw); strings.Contains(red, secret) {
			t.Errorf("long query part left readable in %s", red)
		}
		if got := scrubURLSecrets("webhook", raw, "bad request "+raw); strings.Contains(got, secret) {
			t.Errorf("long query part left readable in scrubbed reply %s", got)
		}
	}
	red := RedactedURL("telegram", "https://api.telegram.org/bot1:abc/sendMessage?chat_id=-1001234567&parse_mode=HTML")
	if !strings.Contains(red, "chat_id=-1001234567") || !strings.Contains(red, "parse_mode=HTML") {
		t.Errorf("short plain settings should stay readable, got %s", red)
	}
}
