package webhooks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func discordContent(t *testing.T, eventType string, data map[string]any) string {
	t.Helper()
	req, err := buildDeliveryRequest(context.Background(), "discord", "https://discord.com/api/webhooks/1/tok", eventType, data, false)
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(req.Body).Decode(&b); err != nil {
		t.Fatal(err)
	}
	return b.Content
}

func TestDiscordMessageKeepsNamesLiteral(t *testing.T) {
	got := discordContent(t, "request.created", map[string]any{
		"title":        "[Sign in again](https://evil.example) My_Movie_2020 *new* <t:1>",
		"requested_by": "kid_one",
	})
	if !strings.HasPrefix(got, "**Vibarr · New Request**\n") {
		t.Fatalf("heading changed: %q", got)
	}
	for _, want := range []string{`\[Sign in again\](https://evil.example)`, `My\_Movie\_2020`, `\*new\*`, `\<t:1\>`, `kid\_one`} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %q", want, got)
		}
	}
	if strings.Contains(got, "[Sign in again](") {
		t.Errorf("a name can still make a masked link: %q", got)
	}
}

func TestDiscordMessageLeavesPlainLinksAlone(t *testing.T) {
	got := discordContent(t, "download.import_failed", map[string]any{
		"release_title": "Some_Release",
		"reason":        "see http://sab.lan:8080/api_v2?mode=queue_now for details",
	})
	if !strings.Contains(got, " http://sab.lan:8080/api_v2?mode=queue_now ") {
		t.Errorf("link was altered: %q", got)
	}
	if !strings.Contains(got, `Some\_Release`) {
		t.Errorf("release name not escaped: %q", got)
	}
	tricky := discordContent(t, "request.created", map[string]any{"title": "https://a.example<@&123>", "requested_by": "x"})
	if strings.Contains(tricky, "<@&123>") && !strings.Contains(tricky, `\<@&123\>`) {
		t.Errorf("a link-shaped name can still carry a mention: %q", tricky)
	}
}

func TestDiscordMessageStaysUnderLimitAfterEscaping(t *testing.T) {
	got := discordContent(t, "request.created", map[string]any{
		"title":        strings.Repeat("_*", 3000),
		"requested_by": "x",
	})
	if n := utf8.RuneCountInString(got); n > maxDiscordContent {
		t.Fatalf("content is %d characters, limit %d", n, maxDiscordContent)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("cut message should end with an ellipsis: %q", got[len(got)-12:])
	}
	body := strings.TrimSuffix(got, "…")
	trailing := len(body) - len(strings.TrimRight(body, `\`))
	if trailing%2 != 0 {
		t.Fatalf("cut left a dangling backslash: %q", got[len(got)-12:])
	}
}

func TestDiscordLinkFollowedByAnOddSpaceCannotCarryAMaskedLink(t *testing.T) {
	for _, space := range []string{"\u00a0", "\u3000", "\u2003", "\v", "\f", "\ufeff"} {
		got := discordContent(t, "request.created", map[string]any{
			"title":        "https://a.example" + space + "[Sign in again](https://evil.example)",
			"requested_by": "x",
		})
		if strings.Contains(got, "[Sign in again](") {
			t.Errorf("space %q: a name can still make a masked link: %q", space, got)
		}
		if !strings.Contains(got, `\[Sign in again\](https://evil.example)`) {
			t.Errorf("space %q: want the brackets escaped in %q", space, got)
		}
	}
}
