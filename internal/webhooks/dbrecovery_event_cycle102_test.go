package webhooks

import (
	"strings"
	"testing"
)

func TestSystemDBRecoveredIsDispatchableHighPriorityWebhookEvent(t *testing.T) {
	if !IsDispatchable("system.db_recovered") {
		t.Fatal("system.db_recovered must be in EventCatalog and dispatchable")
	}
	evs, err := NormalizeEvents([]string{"system.db_recovered"})
	if err != nil || len(evs) != 1 || evs[0] != "system.db_recovered" {
		t.Fatalf("NormalizeEvents rejected system.db_recovered: evs=%v err=%v", evs, err)
	}
	title, body, high := summarizeEvent("system.db_recovered", map[string]any{
		"main_recovered":     true,
		"main_restored_from": "vibarr_auto_20261212_033000_abcd.db",
	})
	if !high {
		t.Fatal("system.db_recovered must be high priority")
	}
	if !strings.Contains(title, "Database Auto-Recovered") || !strings.Contains(body, "vibarr_auto_20261212_033000_abcd.db") {
		t.Fatalf("unexpected summary: title=%q body=%q", title, body)
	}
}
