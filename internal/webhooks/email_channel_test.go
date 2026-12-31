package webhooks_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/webhooks"
)

func TestEmailChannelCreateTestAndDispatch(t *testing.T) {
	svc := openTestWebhooks(t)
	ctx := context.Background()

	// Invalid email addresses and control chars are rejected.
	for _, bad := range []string{
		"",
		"not-an-email",
		"https://example.com/hook",
		"alerts@localhost",
		"alerts@example.com\r\nBcc: evil@example.com",
		"alerts with space@example.com",
		"a•••@example.com",
	} {
		if _, err := svc.Add(ctx, webhooks.AddInput{Name: "Bad Email", Kind: "email", URL: bad}); err == nil {
			t.Fatalf("expected Add to reject %q", bad)
		}
	}

	// Create valid email channel (including optional mailto: prefix normalization).
	hk, err := svc.Add(ctx, webhooks.AddInput{
		Name:   "Owner Alerts",
		Kind:   "email",
		URL:    "mailto:Alerts@Example.com",
		Events: []string{"download.imported"},
	})
	if err != nil {
		t.Fatalf("Add email channel: %v", err)
	}
	if hk.Kind != "email" || hk.URL != "alerts@example.com" {
		t.Fatalf("unexpected channel: kind=%q url=%q", hk.Kind, hk.URL)
	}

	// Redaction masks local part while keeping domain readable.
	red := hk.Redacted()
	if red.URL != "a•••@example.com" || !red.HasSecret {
		t.Fatalf("unexpected redacted email: %+v", red)
	}
	if got := webhooks.RedactedURL("email", "x@example.com"); got != "•••@example.com" {
		t.Fatalf("unexpected single-char redaction: %q", got)
	}

	// Patch with echoed redacted value preserves saved recipient; patch with new address updates it.
	echoed := red.URL
	newName := "Updated Owner Alerts"
	patched, err := svc.Patch(ctx, hk.ID, webhooks.PatchInput{Name: &newName, URL: &echoed})
	if err != nil {
		t.Fatalf("Patch with echoed masked email: %v", err)
	}
	if patched.URL != "alerts@example.com" || patched.Name != newName {
		t.Fatalf("unexpected patched channel: %+v", patched)
	}
	nextAddr := "ops@example.org"
	patched, err = svc.Patch(ctx, hk.ID, webhooks.PatchInput{URL: &nextAddr})
	if err != nil {
		t.Fatalf("Patch with new email: %v", err)
	}
	if patched.URL != "ops@example.org" {
		t.Fatalf("expected updated email ops@example.org, got %q", patched.URL)
	}

	// When no email sender is wired, TestDraft and Test return a clear unavailable error.
	if _, err := svc.TestDraft(ctx, "email", "ops@example.org"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("expected unavailable error without emailSender, got %v", err)
	}

	// Wire a mock emailSender and verify TestDraft, TestWithResult, and DispatchEvent.
	type sentMsg struct{ to, subject, body string }
	var mu sync.Mutex
	var sent []sentMsg
	var failErr error
	svc.SetEmailSender(func(ctx context.Context, to, subject, body string) error {
		mu.Lock()
		defer mu.Unlock()
		if failErr != nil {
			return failErr
		}
		sent = append(sent, sentMsg{to: to, subject: subject, body: body})
		return nil
	})

	draftRes, err := svc.TestDraft(ctx, "email", "draft@example.com")
	if err != nil || !draftRes.OK || draftRes.Status != 200 {
		t.Fatalf("TestDraft failed: res=%+v err=%v", draftRes, err)
	}

	testRes, err := svc.TestWithResult(ctx, hk.ID)
	if err != nil || !testRes.OK || testRes.Status != 200 {
		t.Fatalf("TestWithResult failed: res=%+v err=%v", testRes, err)
	}

	count := svc.DispatchEvent(ctx, "download.imported", map[string]any{
		"final_path": "/media/Movies/Dune (2021)/Dune.mkv",
		"method":     "hardlink",
	})
	if count != 1 {
		t.Fatalf("expected 1 dispatched email notification, got %d", count)
	}

	mu.Lock()
	gotSent := append([]sentMsg(nil), sent...)
	mu.Unlock()
	if len(gotSent) != 3 {
		t.Fatalf("expected 3 sent emails (draft, test, dispatch), got %d: %+v", len(gotSent), gotSent)
	}
	if gotSent[0].to != "draft@example.com" || !strings.HasPrefix(gotSent[0].subject, "[Vibarr]") {
		t.Fatalf("unexpected draft email: %+v", gotSent[0])
	}
	if gotSent[2].to != "ops@example.org" || !strings.Contains(gotSent[2].subject, "Media Imported") || !strings.Contains(gotSent[2].body, "Dune.mkv") {
		t.Fatalf("unexpected dispatched email: %+v", gotSent[2])
	}

	// Verify last_status = 200 recorded on success, then error recorded when SMTP is disabled/failing.
	stored, err := svc.Get(ctx, hk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastStatus != 200 || stored.LastError != "" {
		t.Fatalf("expected last_status=200 and empty last_error, got status=%d err=%q", stored.LastStatus, stored.LastError)
	}

	mu.Lock()
	failErr = errors.New("Built-in Email (SMTP) is not enabled yet. Configure and enable it on this page first.")
	mu.Unlock()
	if _, err := svc.TestWithResult(ctx, hk.ID); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("expected disabled SMTP error, got %v", err)
	}
	stored, err = svc.Get(ctx, hk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastStatus != 0 || !strings.Contains(stored.LastError, "not enabled") {
		t.Fatalf("expected recorded last_error, got status=%d err=%q", stored.LastStatus, stored.LastError)
	}
}
