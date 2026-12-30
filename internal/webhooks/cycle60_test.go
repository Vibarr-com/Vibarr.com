package webhooks

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCycle60TelegramParseModeEscaping(t *testing.T) {
	ctx := context.Background()
	data := map[string]any{"final_path": "/data/media/tv/Tom & Jerry <1940>/S01_E02 (v2).mkv", "method": "hardlink"}
	cases := []struct {
		mode    string
		want    string
		notWant string
	}{
		{"HTML", "Tom &amp; Jerry &lt;1940&gt;", "Tom & Jerry"},
		{"MarkdownV2", `S01\_E02 \(v2\)\.mkv`, "S01_E02 (v2)"},
		{"Markdown", `S01\_E02`, "S01_E02"},
		{"", "Tom & Jerry <1940>/S01_E02 (v2).mkv", `\_`},
	}
	for _, tc := range cases {
		u := "https://api.telegram.org/bot123:ABC/sendMessage?chat_id=42"
		if tc.mode != "" {
			u += "&parse_mode=" + tc.mode
		}
		req, err := buildDeliveryRequest(ctx, "telegram", u, "download.imported", data, false)
		if err != nil {
			t.Fatal(err)
		}
		if req.URL.RawQuery != "" {
			t.Fatalf("telegram query (incl. bot params) must move into the JSON body, got %q", req.URL.RawQuery)
		}
		b, _ := io.ReadAll(req.Body)
		var payload map[string]any
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Fatal(err)
		}
		text, _ := payload["text"].(string)
		if !strings.Contains(text, tc.want) || strings.Contains(text, tc.notWant) {
			t.Fatalf("mode %q: text %q must contain %q and not %q", tc.mode, text, tc.want, tc.notWant)
		}
		if tc.mode != "" && payload["parse_mode"] != tc.mode {
			t.Fatalf("parse_mode must be passed through, got %v", payload["parse_mode"])
		}
	}
}

func TestCycle60NtfyBodyCappedUnderAttachmentLimit(t *testing.T) {
	long := strings.Repeat("é", 5000) // 10 000 bytes, 2-byte runes
	req, err := buildDeliveryRequest(context.Background(), "ntfy", "https://ntfy.sh/vibarr", "download.import_failed",
		map[string]any{"release_title": "Rel", "reason": long}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	if len(b) > 4096 || len(b) > maxNtfyBodyBytes {
		t.Fatalf("ntfy body must stay under 4096 bytes, got %d", len(b))
	}
	if !utf8.Valid(b) || !strings.HasSuffix(string(b), "…") {
		t.Fatalf("ntfy body must be valid UTF-8 with an ellipsis after truncation")
	}
	if got := truncateBytesUTF8("short", 10); got != "short" {
		t.Fatalf("short strings must pass through, got %q", got)
	}
}
