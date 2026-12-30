package webhooks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestWebhookCheckDialAddressBlocksExtraReservedAndIMDS(t *testing.T) {
	blocked := []string{
		"100.100.100.200:80",
		"[64:ff9b:1::169.254.169.254]:80",
		"[64:ff9b::100.100.100.200]:80",
		"240.0.0.1:443",
		"255.255.255.255:443",
		"192.0.0.1:443",
		"[2002::1]:443",
	}
	for _, addr := range blocked {
		if err := CheckDialAddress(addr); err == nil {
			t.Errorf("CheckDialAddress(%q) succeeded, want error", addr)
		}
	}
}

func TestWebhookRedactionTrailingSlashMaskRejectAndHeaderControlStrip(t *testing.T) {
	// Trailing slash path token must still be masked.
	got := RedactedURL("generic", "https://hooks.example.com/catch/12345/secretTokenValue123456/")
	if strings.Contains(got, "secretTokenValue123456") || (!strings.Contains(got, "••••••••") && !strings.Contains(strings.ToUpper(got), "%E2%80%A2")) {
		t.Fatalf("trailing-slash token was not masked: %q", got)
	}

	// Extra query secret keys must be masked.
	qGot := RedactedURL("generic", "https://hooks.example.com/notify?access_token=tok123&sig=sig456&code=c789&chat_id=42")
	if strings.Contains(qGot, "tok123") || strings.Contains(qGot, "sig456") || strings.Contains(qGot, "c789") {
		t.Fatalf("sensitive query params leaked: %q", qGot)
	}
	if !strings.Contains(qGot, "chat_id=42") {
		t.Fatalf("non-secret chat_id should remain visible: %q", qGot)
	}

	// URL-encoded CRLF in ntfy/gotify token must be stripped from headers.
	req, err := buildDeliveryRequest(context.Background(), "ntfy", "https://ntfy.example/topic?token=abc%0d%0aX-Injected:1&tags=a%0db", "download.grabbed", map[string]any{"release_title": "Movie"}, false)
	if err != nil {
		t.Fatalf("buildDeliveryRequest ntfy: %v", err)
	}
	if strings.ContainsAny(req.Header.Get("Authorization"), "\r\n") {
		t.Fatalf("Authorization header contained CRLF: %q", req.Header.Get("Authorization"))
	}
	if strings.ContainsAny(req.Header.Get("Tags"), "\r\n") {
		t.Fatalf("Tags header contained CRLF: %q", req.Header.Get("Tags"))
	}

	// Patch must reject a modified URL that still contains the redacted placeholder bullets.
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, nil)
	ctx := context.Background()
	hk, err := svc.Add(ctx, AddInput{
		Name:   "Discord",
		Kind:   "discord",
		URL:    "https://discord.com/api/webhooks/123456/realSecretToken999",
		Events: []string{"*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	badURL := "https://discord.com/api/webhooks/999999/••••••••"
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{URL: &badURL}); err == nil {
		t.Fatalf("expected Patch to reject modified URL containing masked placeholder bullets")
	}
}

func TestWebhookCircuitBreakerSkipsDeadHook(t *testing.T) {
	var deadHits, goodHits atomic.Int32
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadHits.Add(1)
		w.WriteHeader(http.StatusBadRequest) // non-retryable 400 so test runs fast
	}))
	defer deadSrv.Close()

	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer goodSrv.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, nil)
	svc.client = goodSrv.Client()
	ctx := context.Background()

	deadHook, err := svc.Add(ctx, AddInput{Name: "Dead", Kind: "generic", URL: deadSrv.URL + "/hook", Events: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Add(ctx, AddInput{Name: "Good", Kind: "generic", URL: goodSrv.URL + "/hook", Events: []string{"*"}}); err != nil {
		t.Fatal(err)
	}

	// 3 consecutive failures open the circuit for Dead while Good receives every event.
	for i := 0; i < hookCircuitFailThreshold; i++ {
		svc.DispatchEvent(ctx, "download.grabbed", map[string]any{"release_title": "Test"})
	}
	if deadHits.Load() != int32(hookCircuitFailThreshold) {
		t.Fatalf("expected %d initial attempts on dead hook, got %d", hookCircuitFailThreshold, deadHits.Load())
	}

	// Next dispatch must skip deadHook completely while still delivering to goodHook.
	sent := svc.DispatchEvent(ctx, "download.grabbed", map[string]any{"release_title": "Test"})
	if sent != 1 {
		t.Fatalf("expected 1 successful delivery (good hook), got %d", sent)
	}
	if deadHits.Load() != int32(hookCircuitFailThreshold) {
		t.Fatalf("dead hook should have been skipped while circuit is open; hits=%d", deadHits.Load())
	}
	if goodHits.Load() != int32(hookCircuitFailThreshold+1) {
		t.Fatalf("good hook hits = %d, want %d", goodHits.Load(), hookCircuitFailThreshold+1)
	}

	// Updating the dead hook URL resets the circuit cleanly.
	fixedURL := goodSrv.URL + "/recovered"
	if _, err := svc.Patch(ctx, deadHook.ID, PatchInput{URL: &fixedURL}); err != nil {
		t.Fatal(err)
	}
	if open, _ := svc.isHookCircuitOpen(deadHook.ID); open {
		t.Fatalf("expected circuit to reset after Patch changed URL")
	}
}

func TestPatchKindChangeRequiresFullURL(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	secretURL := "https://discord.com/api/webhooks/123456789/SUPER_SECRET_TOKEN_XYZ"
	hk, err := svc.Add(ctx, AddInput{
		Name:   "Discord Alerts",
		Kind:   "discord",
		URL:    secretURL,
		Events: []string{"*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Switching kind without providing a new URL must fail so the saved token cannot be re-redacted under a looser kind.
	apprise := "apprise"
	if got, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: &apprise}); err == nil {
		t.Fatalf("expected kind change without new URL to fail, got URL=%q", got.URL)
	}
	// Switching kind WITH a replacement URL still succeeds.
	newURL := "https://apprise.example.com/notify/newkey"
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: &apprise, URL: &newURL}); err != nil {
		t.Fatalf("expected kind change with replacement URL to succeed, got %v", err)
	}
}
