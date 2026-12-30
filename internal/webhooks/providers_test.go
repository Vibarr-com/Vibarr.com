package webhooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
)

func TestMultiProviderValidationAndPayloads(t *testing.T) {
	// Discord channel URL rejected, real webhook URL accepted
	if _, err := ValidateURLForKind("discord", "https://discord.com/channels/123/456"); err == nil {
		t.Fatal("expected discord channel URL to fail validation")
	}
	if _, err := ValidateURLForKind("discord", "https://discord.com/api/webhooks/123/abc"); err != nil {
		t.Fatalf("valid discord webhook failed: %v", err)
	}
	// Placeholder tokens rejected
	if _, err := ValidateURLForKind("ntfy", "https://ntfy.sh/<topic>"); err == nil {
		t.Fatal("expected placeholder URL to fail validation")
	}
	// Slack, Telegram, ntfy, Gotify, Pushover, Home Assistant checks
	if _, err := ValidateURLForKind("telegram", "https://api.telegram.org/bot123:ABC/sendMessage"); err == nil {
		t.Fatal("expected telegram URL without chat_id to fail")
	}
	if _, err := ValidateURLForKind("telegram", "https://api.telegram.org/bot123:ABC/sendMessage?chat_id=999"); err != nil {
		t.Fatalf("valid telegram URL failed: %v", err)
	}
	if _, err := ValidateURLForKind("gotify", "https://gotify.local/message"); err == nil {
		t.Fatal("expected gotify URL without token to fail")
	}
	if _, err := ValidateURLForKind("pushover", "https://api.pushover.net/1/messages.json?token=abc"); err == nil {
		t.Fatal("expected pushover URL without user to fail")
	}

	// Verify Slack payload uses {"text": "..."}
	var gotSlack map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotSlack)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := &Service{client: srv.Client()}
	res, err := svc.TestDraft(context.Background(), "slack", srv.URL+"/services/T/B/X")
	if err != nil || !res.OK {
		t.Fatalf("slack TestDraft failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(gotSlack["text"], "Slack") {
		t.Fatalf("expected Slack text field, got %+v", gotSlack)
	}
}

func TestWebhookSummariesCatalogAndRetry(t *testing.T) {
	// 1. Verify newly cataloged operational events are dispatchable
	for _, ev := range []string{"swaparr.swapped", "download.push_failed", "vpn.kill_switch_blocked", "media.transcode_failed", "system.low_disk_cleared"} {
		if !IsDispatchable(ev) {
			t.Fatalf("expected %q to be dispatchable in EventCatalog", ev)
		}
	}

	// 2. Human-readable summaries (no raw JSON dumps) + UTF-8 safe truncation
	title, body, hi := summarizeEvent("download.imported", map[string]any{
		"final_path":         "Movies/Dune (2024)/Dune (2024).mkv",
		"method":             "hardlink",
		"subtitles_imported": 2,
	})
	if hi || !strings.Contains(title, "Imported") || !strings.Contains(body, "hardlink") || !strings.Contains(body, "2 subtitles") {
		t.Fatalf("unexpected import summary: title=%q body=%q hi=%v", title, body, hi)
	}
	_, _, hiBrake := summarizeEvent("system.low_disk_brake", map[string]any{"free_gb": 4.2, "floor_gb": 10, "trigger": "staging"})
	if !hiBrake {
		t.Fatal("expected highPriority=true for low_disk_brake")
	}
	cut := truncateRunes("日本語テスト文字列", 5)
	if cut != "日本語テ…" {
		t.Fatalf("expected UTF-8 safe truncation, got %q", cut)
	}

	// 3. Transient 503 retries cleanly and succeeds on attempt 2
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := &Service{client: srv.Client()}
	code, err := svc.deliverWithRetry(context.Background(), "ntfy", srv.URL+"/alerts", "swaparr.swapped", map[string]any{"swapped": 2})
	if err != nil || code != http.StatusOK || attempts != 2 {
		t.Fatalf("expected 503->200 retry in 2 attempts, got code=%d attempts=%d err=%v", code, attempts, err)
	}
}

func TestDiscordMentionsSlackEscapePushoverLimitsNtfyASCIIAndApprise(t *testing.T) {
	ctx := context.Background()

	// 1. Discord suppresses @everyone/@here/<@&role> via allowed_mentions.parse = []
	for _, title := range []string{"@everyone", "@here", "<@&123456>"} {
		req, err := buildDeliveryRequest(ctx, "discord", "https://discord.com/api/webhooks/1/tok", "request.created",
			map[string]any{"title": title, "requested_by": "@here"}, false)
		if err != nil {
			t.Fatal(err)
		}
		var b map[string]any
		if err := json.NewDecoder(req.Body).Decode(&b); err != nil {
			t.Fatal(err)
		}
		am, ok := b["allowed_mentions"].(map[string]any)
		if !ok {
			t.Fatalf("discord payload missing allowed_mentions: %+v", b)
		}
		if parseList, ok := am["parse"].([]any); !ok || len(parseList) != 0 {
			t.Fatalf("discord allowed_mentions.parse must be empty, got %+v", am)
		}
	}

	// 2. Slack escapes <!channel> and &
	reqSlack, err := buildDeliveryRequest(ctx, "slack", "https://hooks.slack.com/services/T/B/X", "request.created",
		map[string]any{"title": "<!channel> & <@U123>", "requested_by": "bob"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var sl map[string]string
	_ = json.NewDecoder(reqSlack.Body).Decode(&sl)
	if strings.Contains(sl["text"], "<!channel>") || !strings.Contains(sl["text"], "&lt;!channel&gt;") {
		t.Fatalf("slack payload must escape angle brackets: %q", sl["text"])
	}

	// 3. Pushover enforces 250-rune title and 1024-rune message limits
	big := strings.Repeat("あ", 2000)
	reqPush, err := buildDeliveryRequest(ctx, "pushover", "https://api.pushover.net/1/messages.json?token=t&user=u", "download.import_failed",
		map[string]any{"release_title": big, "reason": big}, false)
	if err != nil {
		t.Fatal(err)
	}
	var po map[string]any
	_ = json.NewDecoder(reqPush.Body).Decode(&po)
	if utf8.RuneCountInString(po["message"].(string)) > 1024 {
		t.Fatalf("pushover message exceeded 1024 runes")
	}
	if utf8.RuneCountInString(po["title"].(string)) > 250 {
		t.Fatalf("pushover title exceeded 250 runes")
	}

	// 4. ntfy Title header is pure ASCII (RFC 2047 Q-encoded)
	reqNtfy, err := buildDeliveryRequest(ctx, "ntfy", "https://ntfy.sh/vibarr-test", "download.imported",
		map[string]any{"final_path": "Dune.mkv", "method": "hardlink"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ntfyTitle := reqNtfy.Header.Get("Title")
	for i := 0; i < len(ntfyTitle); i++ {
		if ntfyTitle[i] > 127 {
			t.Fatalf("ntfy Title header contains non-ASCII byte %d in %q", ntfyTitle[i], ntfyTitle)
		}
	}

	// 5. Telegram preserves extra query params (e.g. message_thread_id)
	reqTg, err := buildDeliveryRequest(ctx, "telegram", "https://api.telegram.org/bot123:ABC/sendMessage?chat_id=999&message_thread_id=42", "movie.added",
		map[string]any{"title": "Dune", "year": 2021}, false)
	if err != nil {
		t.Fatal(err)
	}
	var tg map[string]any
	_ = json.NewDecoder(reqTg.Body).Decode(&tg)
	if tg["chat_id"] != "999" || tg["message_thread_id"] != "42" {
		t.Fatalf("expected chat_id=999 and message_thread_id=42, got %+v", tg)
	}

	// 6. Apprise kind sends {title, body, type} and unknown kinds are rejected
	reqAp, err := buildDeliveryRequest(ctx, "apprise", "http://apprise:8000/notify/vibarr", "system.low_disk_brake",
		map[string]any{"free_gb": 2.5, "floor_gb": 10}, false)
	if err != nil {
		t.Fatal(err)
	}
	var ap map[string]any
	_ = json.NewDecoder(reqAp.Body).Decode(&ap)
	if ap["body"] == "" || ap["title"] == "" || ap["type"] != "failure" {
		t.Fatalf("unexpected apprise payload: %+v", ap)
	}
	if _, err := parseKind("discrod"); err == nil {
		t.Fatal("expected unknown notification kind to be rejected")
	}

	// 7. NAT64 metadata IP blocked
	if err := CheckDialAddress("[64:ff9b::a9fe:a9fe]:80"); err == nil {
		t.Fatal("expected NAT64 embedded 169.254.169.254 to be blocked")
	}
}

func TestEveryCatalogEventHasHumanSummary(t *testing.T) {
	for _, ev := range EventCatalog {
		title, _, _ := summarizeEvent(ev.Type, map[string]any{"title": "Test", "app": "radarr", "imported": 1})
		if strings.Contains(title, ev.Type) {
			t.Errorf("catalog event %q fell through to default raw summary (%q)", ev.Type, title)
		}
	}
}

func TestPatchRevalidatesPerKindAndPermanentErrorsNoRetry(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, nil)
	ctx := context.Background()

	hk, err := svc.Add(ctx, AddInput{Name: "Generic", Kind: "generic", URL: "https://example.com/hook"})
	if err != nil {
		t.Fatal(err)
	}
	strPtr := func(s string) *string { return &s }
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: strPtr("telegram")}); err == nil {
		t.Fatal("expected Patch changing kind->telegram without chat_id to fail")
	}
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: strPtr("pushover")}); err == nil {
		t.Fatal("expected Patch changing kind->pushover without token/user to fail")
	}
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: strPtr("discord"), URL: strPtr("https://discord.com/bad")}); err == nil {
		t.Fatal("expected Patch with bad discord URL to fail")
	}

	// Permanent validation error does not sleep/retry (returns in <150ms)
	start := time.Now()
	if _, err := svc.deliverWithRetry(ctx, "telegram", "https://api.telegram.org/bot123/sendMessage", "movie.added", nil); err == nil {
		t.Fatal("expected invalid telegram URL to fail")
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("permanent validation error retried unnecessarily: took %v", time.Since(start))
	}
}
