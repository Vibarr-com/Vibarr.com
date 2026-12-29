package webhooks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNormalizeWebhookURL(t *testing.T) {
	good := []struct {
		raw  string
		want string
	}{
		{"https://discord.com/api/webhooks/123/abc", "https://discord.com/api/webhooks/123/abc"},
		{"http://192.168.1.20:8123/api/webhook/vibarr", "http://192.168.1.20:8123/api/webhook/vibarr"},
		{"192.168.1.20:8123/api/webhook/vibarr", "http://192.168.1.20:8123/api/webhook/vibarr"},
		{"localhost:8080/message?token=abc", "http://localhost:8080/message?token=abc"},
		{"gotify:80/message?token=abc", "http://gotify:80/message?token=abc"},
		{"homeassistant.local:8123/api/webhook/vibarr", "http://homeassistant.local:8123/api/webhook/vibarr"},
		{"[::1]:8123/api/webhook/vibarr", "http://[::1]:8123/api/webhook/vibarr"},
		{"ntfy.sh/my-vibarr-alerts", "https://ntfy.sh/my-vibarr-alerts"},
		{"  discord.com/api/webhooks/123/abc  ", "https://discord.com/api/webhooks/123/abc"},
	}
	for _, tc := range good {
		got := NormalizeWebhookURL(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeWebhookURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if _, err := ValidateURL(got); err != nil {
			t.Errorf("ValidateURL(NormalizeWebhookURL(%q)) = %v", tc.raw, err)
		}
	}

	bad := []string{
		"",
		"   ",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.com/hook",
		"//example.com/hook",
		"/api/webhook/test",
		"ntfy.sh/my alerts",
	}
	for _, raw := range bad {
		norm := NormalizeWebhookURL(raw)
		if _, err := ValidateURL(norm); err == nil {
			t.Errorf("ValidateURL(NormalizeWebhookURL(%q) -> %q) succeeded, want error", raw, norm)
		}
	}
}

func TestAddPatchAndTestDraftNormalizeBareHostURL(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewService(dbm, nil)
	svc.client = srv.Client()
	ctx := context.Background()

	bareAddr := strings.TrimPrefix(srv.URL, "http://")

	// TestDraft accepts bare host:port for local server
	res, err := svc.TestDraft(ctx, "gotify", bareAddr+"/message?token=secret123")
	if err != nil || !res.OK {
		t.Fatalf("TestDraft bare host failed: res=%+v err=%v", res, err)
	}

	// Add persists canonical normalized URL
	hk, err := svc.Add(ctx, AddInput{
		Name:   "LAN Gotify",
		Kind:   "gotify",
		URL:    bareAddr + "/message?token=secret123",
		Events: []string{"*"},
	})
	if err != nil {
		t.Fatalf("Add bare host failed: %v", err)
	}
	if hk.URL != "http://"+bareAddr+"/message?token=secret123" {
		t.Fatalf("Add stored URL = %q, want http://%s/message?token=secret123", hk.URL, bareAddr)
	}

	// Patch accepts bare public domain and normalizes to https://
	nextURL := "ntfy.sh/vibarr-alerts"
	nextKind := "ntfy"
	updated, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: &nextKind, URL: &nextURL})
	if err != nil {
		t.Fatalf("Patch bare host failed: %v", err)
	}
	if updated.URL != "https://ntfy.sh/vibarr-alerts" {
		t.Fatalf("Patch stored URL = %q, want https://ntfy.sh/vibarr-alerts", updated.URL)
	}
}
