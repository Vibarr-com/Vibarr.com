package webhooks_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/webhooks"
)

func TestEventCatalogUniqueAndCategorized(t *testing.T) {
	allowedCats := map[string]bool{
		"requests": true, "library": true, "downloads": true, "automation": true, "system": true,
	}
	seen := map[string]bool{}
	if len(webhooks.EventCatalog) != 31 {
		t.Fatalf("expected 31 catalog events, got %d", len(webhooks.EventCatalog))
	}
	for _, want := range []string{"download.grabbed", "download.imported", "download.partially_imported", "download.import_failed", "title.monitored", "title.pinned", "movie.slot_deleted", "system.db_recovered"} {
		if !webhooks.IsDispatchable(want) {
			t.Fatalf("expected %q to be dispatchable", want)
		}
	}
	for _, ev := range webhooks.EventCatalog {
		if seen[ev.Type] {
			t.Fatalf("duplicate catalog event type: %q", ev.Type)
		}
		seen[ev.Type] = true
		if !allowedCats[ev.Category] {
			t.Fatalf("unexpected category %q for %q", ev.Category, ev.Type)
		}
		if ev.Label == "" || ev.Description == "" {
			t.Fatalf("empty label or description for %q", ev.Type)
		}
		if !webhooks.IsDispatchable(ev.Type) {
			t.Fatalf("catalog event %q not dispatchable", ev.Type)
		}
	}
	// Secrets-adjacent internal events must NEVER be dispatchable
	for _, internal := range []string{"settings.updated", "auth.owner_created", "auth.api_key_revoked"} {
		if webhooks.IsDispatchable(internal) {
			t.Fatalf("internal event %q should not be dispatchable", internal)
		}
	}
}

func TestNormalizeEvents(t *testing.T) {
	got, err := webhooks.NormalizeEvents([]string{"all"})
	if err != nil || len(got) != 1 || got[0] != "*" {
		t.Fatalf("all -> %v err=%v", got, err)
	}
	got, err = webhooks.NormalizeEvents([]string{"*", "movie.added"})
	if err != nil || len(got) != 1 || got[0] != "*" {
		t.Fatalf("* + movie.added -> %v err=%v", got, err)
	}
	got, err = webhooks.NormalizeEvents(nil)
	if err != nil || len(got) != 1 || got[0] != "*" {
		t.Fatalf("nil -> %v err=%v", got, err)
	}
	got, err = webhooks.NormalizeEvents([]string{" tv.added ", "movie.added", "tv.added"})
	if err != nil || len(got) != 2 || got[0] != "movie.added" || got[1] != "tv.added" {
		t.Fatalf("dedupe/sort -> %v err=%v", got, err)
	}
	if _, err := webhooks.NormalizeEvents([]string{"bogus.event"}); err == nil {
		t.Fatalf("expected error on unknown event type")
	}
}
