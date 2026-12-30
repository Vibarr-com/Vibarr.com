package webhooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhook429BodyRetryAfterAndProviderParams_Cycle138(t *testing.T) {
	ctx := context.Background()

	// 1. JSON retry_after parsing for Discord and Telegram (with 10s cap).
	if d := extractRetryAfterFromBody([]byte(`{"message":"rate limited","retry_after":1.25}`)); d != 1250*time.Millisecond {
		t.Fatalf("discord retry_after = %v, want 1.25s", d)
	}
	if d := extractRetryAfterFromBody([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":3}}`)); d != 3*time.Second {
		t.Fatalf("telegram retry_after = %v, want 3s", d)
	}
	if d := extractRetryAfterFromBody([]byte(`{"parameters":{"retry_after":120}}`)); d != 10*time.Second {
		t.Fatalf("capped retry_after = %v, want 10s", d)
	}

	// 2. Live 429 retry honoring JSON retry_after when Retry-After HTTP header is omitted.
	var attempts atomic.Int32
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":0.05}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgSrv.Close()

	svc := &Service{client: tgSrv.Client()}
	code, err := svc.deliverWithRetry(ctx, "telegram", tgSrv.URL+"/bot123:ABC/sendMessage?chat_id=100", "movie.added", map[string]any{"title": "Arrival"})
	if err != nil || code != http.StatusOK {
		t.Fatalf("expected retry to succeed with HTTP 200, got code=%d err=%v", code, err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 attempts, got %d", got)
	}

	// 3. X-RateLimit-Reset-After header parsed when Retry-After is absent.
	rlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Reset-After", "0.25")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer rlSrv.Close()
	rlSvc := &Service{client: rlSrv.Client()}
	_, _, wait, err := rlSvc.deliver(ctx, "discord", rlSrv.URL+"/api/webhooks/1/tok", "movie.added", map[string]any{"title": "Dune"}, false)
	if err == nil || wait != 250*time.Millisecond {
		t.Fatalf("expected X-RateLimit-Reset-After=250ms, got wait=%v err=%v", wait, err)
	}

	// 4. Pushover preserves device, sound, and clamped custom priority while stripping query string.
	poReq, err := buildDeliveryRequest(ctx, "pushover", "https://api.pushover.net/1/messages.json?token=appTok&user=usrKey&device=iphone&sound=gamelan&priority=-1", "movie.added", map[string]any{"title": "Dune"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if poReq.URL.RawQuery != "" {
		t.Fatalf("expected Pushover query stripped, got %q", poReq.URL.RawQuery)
	}
	poRaw, _ := io.ReadAll(poReq.Body)
	var poBody map[string]any
	if err := json.Unmarshal(poRaw, &poBody); err != nil {
		t.Fatal(err)
	}
	if poBody["device"] != "iphone" || poBody["sound"] != "gamelan" || poBody["priority"] != float64(-1) {
		t.Fatalf("unexpected Pushover payload: %#v", poBody)
	}

	// 5. Telegram preserves message_thread_id and converts disable_notification to boolean.
	tgReq, err := buildDeliveryRequest(ctx, "telegram", "https://api.telegram.org/bot1:abc/sendMessage?chat_id=-10099&message_thread_id=42&disable_notification=true", "movie.added", map[string]any{"title": "Dune"}, false)
	if err != nil {
		t.Fatal(err)
	}
	tgRaw, _ := io.ReadAll(tgReq.Body)
	var tgBody map[string]any
	if err := json.Unmarshal(tgRaw, &tgBody); err != nil {
		t.Fatal(err)
	}
	if tgBody["message_thread_id"] != "42" {
		t.Fatalf("expected message_thread_id=42, got %#v (%T)", tgBody["message_thread_id"], tgBody["message_thread_id"])
	}
	if tgBody["disable_notification"] != true {
		t.Fatalf("expected bool disable_notification=true, got %#v (%T)", tgBody["disable_notification"], tgBody["disable_notification"])
	}
	if strings.Contains(tgReq.URL.RawQuery, "chat_id") {
		t.Fatalf("expected Telegram query cleared, got %q", tgReq.URL.RawQuery)
	}
}
