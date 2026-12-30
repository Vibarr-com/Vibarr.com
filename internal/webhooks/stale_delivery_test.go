package webhooks

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRecordDeliverySkipsStaleStatusAfterURLPatch(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	hk, err := svc.Add(ctx, AddInput{
		Name:   "alerts",
		Kind:   "generic",
		URL:    "https://hooks.example.com/old",
		Events: []string{"*"},
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	oldStoredURL := hk.storedURL

	// Owner updates the webhook URL while an older dispatch is still in flight.
	newURL := "https://hooks.example.com/new"
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{URL: &newURL}); err != nil {
		t.Fatalf("Patch: %v", err)
	}

	// Stale delivery for oldStoredURL must not overwrite the cleared status/error.
	if updated := svc.recordDelivery(ctx, hk.ID, oldStoredURL, "generic", 502, errors.New("old endpoint down")); updated {
		t.Fatal("expected stale recordDelivery to return updated=false after URL patch")
	}

	got, err := svc.Get(ctx, hk.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastStatus != 0 || got.LastError != "" {
		t.Fatalf("stale delivery overwrote patched hook: status=%d err=%q", got.LastStatus, got.LastError)
	}

	// Kind + URL patch must also reject stale deliveries for the previous kind.
	newKind := "ntfy"
	ntfyURL := "https://ntfy.sh/vibarr-alerts"
	if _, err := svc.Patch(ctx, hk.ID, PatchInput{Kind: &newKind, URL: &ntfyURL}); err != nil {
		t.Fatalf("Patch kind: %v", err)
	}
	got2, err := svc.Get(ctx, hk.ID)
	if err != nil {
		t.Fatalf("Get after kind patch: %v", err)
	}
	if updated := svc.recordDelivery(ctx, hk.ID, got2.storedURL, "generic", 400, errors.New("old kind rejected")); updated {
		t.Fatal("expected stale recordDelivery to return updated=false when kind no longer matches")
	}
	got3, err := svc.Get(ctx, hk.ID)
	if err != nil {
		t.Fatalf("Get after stale kind delivery: %v", err)
	}
	if got3.LastStatus != 0 || got3.LastError != "" {
		t.Fatalf("stale delivery overwrote kind-patched hook: status=%d err=%q", got3.LastStatus, got3.LastError)
	}
}
