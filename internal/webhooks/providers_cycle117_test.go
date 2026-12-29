package webhooks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNtfyBearerGotifyHeaderFloatRetryAfterAndProviderErrors_Cycle117(t *testing.T) {
	ctx := context.Background()

	// 1. ntfy ?token=tk_secret moves to Authorization: Bearer header and strips token from query string;
	// custom ?tags= and ?priority= override defaults cleanly.
	reqNtfy, err := buildDeliveryRequest(ctx, "ntfy", "https://ntfy.example/vibarr?token=tk_secret123&tags=bell&priority=urgent", "movie.added",
		map[string]any{"title": "Dune", "year": 2021}, false)
	if err != nil {
		t.Fatal(err)
	}
	if reqNtfy.Header.Get("Authorization") != "Bearer tk_secret123" {
		t.Fatalf("expected Bearer auth header, got %q", reqNtfy.Header.Get("Authorization"))
	}
	if strings.Contains(reqNtfy.URL.RawQuery, "tk_secret123") {
		t.Fatalf("ntfy token leaked into outbound query string: %s", reqNtfy.URL.String())
	}
	if reqNtfy.Header.Get("Tags") != "bell" || reqNtfy.Header.Get("Priority") != "urgent" {
		t.Fatalf("expected custom tags/priority, got tags=%q priority=%q", reqNtfy.Header.Get("Tags"), reqNtfy.Header.Get("Priority"))
	}

	// 2. Gotify ?token=AppTok moves to X-Gotify-Key header and strips token from outbound query string.
	reqGotify, err := buildDeliveryRequest(ctx, "gotify", "https://gotify.example/message?token=AppTok999", "movie.added",
		map[string]any{"title": "Dune", "year": 2021}, false)
	if err != nil {
		t.Fatal(err)
	}
	if reqGotify.Header.Get("X-Gotify-Key") != "AppTok999" {
		t.Fatalf("expected X-Gotify-Key header, got %q", reqGotify.Header.Get("X-Gotify-Key"))
	}
	if strings.Contains(reqGotify.URL.RawQuery, "AppTok999") {
		t.Fatalf("gotify token leaked into outbound query string: %s", reqGotify.URL.String())
	}

	// 3. Fractional Retry-After (e.g. Discord "1.5" / "0.25") parses cleanly and caps at 10s.
	if d := parseRetryAfter("1.5"); d != 1500*time.Millisecond {
		t.Fatalf("parseRetryAfter('1.5') = %v, want 1.5s", d)
	}
	if d := parseRetryAfter("0.25"); d != 250*time.Millisecond {
		t.Fatalf("parseRetryAfter('0.25') = %v, want 250ms", d)
	}
	if d := parseRetryAfter("99.9"); d != 10*time.Second {
		t.Fatalf("parseRetryAfter('99.9') = %v, want 10s cap", d)
	}

	// 4. Provider JSON error detail surfaces in deliver() error message (e.g. Telegram chat not found).
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
	}))
	defer tgSrv.Close()

	svc := &Service{client: tgSrv.Client()}
	res, err := svc.TestDraft(ctx, "telegram", tgSrv.URL+"/bot123:ABC/sendMessage?chat_id=999")
	if err == nil || res.OK {
		t.Fatalf("expected Telegram 400 failure, got res=%+v err=%v", res, err)
	}
	if !strings.Contains(res.Detail, "chat not found") {
		t.Fatalf("expected provider error detail in TestResult, got %q", res.Detail)
	}

	// 5. Delete() evicts per-hook rate-limit bucket from memory.
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	dbSvc := NewService(dbm, nil)
	hk, err := dbSvc.Add(ctx, AddInput{Name: "Temp", Kind: "generic", URL: "https://example.com/hook"})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbSvc.waitHookRateLimit(ctx, hk.ID); err != nil {
		t.Fatal(err)
	}
	if err := dbSvc.Delete(ctx, hk.ID); err != nil {
		t.Fatal(err)
	}
	dbSvc.rateMu.Lock()
	_, exists := dbSvc.buckets[hk.ID]
	dbSvc.rateMu.Unlock()
	if exists {
		t.Fatalf("expected rate-limit bucket evicted on Delete for hook %d", hk.ID)
	}
}
