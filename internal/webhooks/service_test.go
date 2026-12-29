package webhooks_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/webhooks"
)

func openTestWebhooks(t *testing.T) *webhooks.Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return webhooks.NewService(dbm, nil)
}

func TestAddRejectsBadSchemesUserinfoAndFragments(t *testing.T) {
	svc := openTestWebhooks(t)
	ctx := context.Background()
	badURLs := []string{
		"file:///etc/passwd",
		"gopher://127.0.0.1:70/",
		"javascript:alert(1)",
		"https://user:pass@discord.com/api/webhooks/1/2",
		"http://127.0.0.1:8123/hook#frag",
		"http://127.0.0.1:8123/bad space",
	}
	for _, u := range badURLs {
		if _, err := svc.Add(ctx, webhooks.AddInput{Name: "bad", Kind: "generic", URL: u}); err == nil {
			t.Fatalf("expected Add to reject %q", u)
		}
	}
}

func TestDialerBlocksLinkLocalAndAllowsLAN(t *testing.T) {
	blocked := []string{
		"169.254.169.254:80",
		"0.0.0.0:80",
		"[fe80::1]:443",
		"[fd00:ec2::254]:80",
		"224.0.0.1:5353",
	}
	for _, addr := range blocked {
		if err := webhooks.CheckDialAddress(addr); err == nil {
			t.Fatalf("expected CheckDialAddress(%q) to block", addr)
		}
	}
	allowed := []string{
		"127.0.0.1:8123",
		"192.168.1.10:8123",
		"10.0.0.5:443",
		"[::1]:8080",
	}
	for _, addr := range allowed {
		if err := webhooks.CheckDialAddress(addr); err != nil {
			t.Fatalf("expected CheckDialAddress(%q) to allow LAN/loopback, got %v", addr, err)
		}
	}
}

func TestRedirectNotFollowedAndResponseBodyCapped(t *testing.T) {
	svc := openTestWebhooks(t)
	ctx := context.Background()

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()

	hk, err := svc.Add(ctx, webhooks.AddInput{Name: "redir", Kind: "generic", URL: redir.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Test(ctx, hk.ID); err == nil {
		t.Fatalf("expected redirect webhook test to fail")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target should never be hit! hits=%d", targetHits.Load())
	}

	// Large response body (2 MB) is drained up to cap and closes cleanly
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("A", 2*1024*1024)))
	}))
	defer big.Close()
	hkBig, err := svc.Add(ctx, webhooks.AddInput{Name: "big", Kind: "generic", URL: big.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Test(ctx, hkBig.ID); err != nil {
		t.Fatalf("capped body webhook failed: %v", err)
	}
}

func TestDispatchConcurrentBoundedAndDiscordTruncation(t *testing.T) {
	svc := openTestWebhooks(t)
	ctx := context.Background()

	var discordLen atomic.Int64
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(raw, &m) == nil && m.Content != "" {
			discordLen.Store(int64(len(m.Content)))
		}
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()

	// Add 6 hooks (concurrency=4 -> 2 waves of 250ms ≈ 500ms, well under 1.2s; sequential would be 1.5s)
	for i := 0; i < 6; i++ {
		kind := "generic"
		if i == 0 {
			kind = "discord"
		}
		if _, err := svc.Add(ctx, webhooks.AddInput{Name: "h", Kind: kind, URL: slow.URL}); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	sent := svc.DispatchEvent(ctx, "movie.added", map[string]any{"huge": strings.Repeat("Z", 5000)})
	elapsed := time.Since(start)
	if sent != 6 {
		t.Fatalf("expected 6 hooks delivered, got %d", sent)
	}
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("expected bounded concurrent dispatch (<1.2s), took %v", elapsed)
	}
	if dl := discordLen.Load(); dl == 0 || dl > 1900 {
		t.Fatalf("expected truncated Discord message (1..1900 chars), got %d", dl)
	}
}

func strP(s string) *string { return &s }
func boolP(b bool) *bool    { return &b }

func TestPatchDeliveryStatusAndSecretScrubbing(t *testing.T) {
	svc := openTestWebhooks(t)
	ctx := context.Background()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer okSrv.Close()

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	hk, err := svc.Add(ctx, webhooks.AddInput{Name: "Discord", Kind: "discord", URL: okSrv.URL})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Test success records last_status=204, last_error='', last_sent_at set
	if err := svc.Test(ctx, hk.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, hk.ID)
	if got.LastStatus != 204 || got.LastError != "" || got.LastSentAt == "" {
		t.Fatalf("expected 204 delivery recorded, got %+v", got)
	}

	// 2. Patch URL resets delivery status; invalid URLs rejected and row unchanged
	for _, bad := range []string{"ftp://x", "http://u:p@h/", "http://h/#f", ""} {
		if _, err := svc.Patch(ctx, hk.ID, webhooks.PatchInput{URL: strP(bad)}); err == nil {
			t.Fatalf("expected Patch to reject URL %q", bad)
		}
	}
	if _, err := svc.Patch(ctx, hk.ID, webhooks.PatchInput{}); !errors.Is(err, webhooks.ErrEmptyPatch) {
		t.Fatalf("expected ErrEmptyPatch, got %v", err)
	}
	if _, err := svc.Patch(ctx, 99999, webhooks.PatchInput{Enabled: boolP(false)}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows, got %v", err)
	}

	updated, err := svc.Patch(ctx, hk.ID, webhooks.PatchInput{URL: strP(failSrv.URL)})
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastStatus != 0 || updated.LastSentAt != "" {
		t.Fatalf("URL change should reset delivery status, got %+v", updated)
	}

	// 3. Test failure records last_status=500 and last_error
	if err := svc.Test(ctx, hk.ID); err == nil {
		t.Fatalf("expected 500 error")
	}
	gotFail, _ := svc.Get(ctx, hk.ID)
	if gotFail.LastStatus != 500 || !strings.Contains(gotFail.LastError, "HTTP 500") {
		t.Fatalf("expected 500 delivery recorded, got %+v", gotFail)
	}

	// 4. Secret token in URL path MUST NEVER leak into last_error (F1)!
	secretHook, err := svc.Add(ctx, webhooks.AddInput{
		Name: "SecretDiscord", Kind: "discord",
		URL: "http://127.0.0.1:1/api/webhooks/12345/SUPER_SECRET_DISCORD_TOKEN",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.Test(ctx, secretHook.ID)
	gotSec, _ := svc.Get(ctx, secretHook.ID)
	if gotSec.LastStatus != 0 || gotSec.LastError == "" {
		t.Fatalf("expected connection error recorded, got %+v", gotSec)
	}
	if strings.Contains(gotSec.LastError, "SUPER_SECRET_DISCORD_TOKEN") {
		t.Fatalf("SECRET LEAK in last_error: %q", gotSec.LastError)
	}

	// 5. SSRF metadata IP blocked at dial and recorded cleanly
	ssrfHook, err := svc.Add(ctx, webhooks.AddInput{Name: "IMDS", Kind: "generic", URL: "http://169.254.169.254/latest"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Test(ctx, ssrfHook.ID); err == nil {
		t.Fatalf("expected IMDS dial blocked")
	}
	gotSSRF, _ := svc.Get(ctx, ssrfHook.ID)
	if !strings.Contains(gotSSRF.LastError, "forbidden address") {
		t.Fatalf("expected forbidden address in last_error, got %+v", gotSSRF)
	}
}
