package mcp

import (
	"reflect"
	"testing"
)

func TestRegisteredToolOrderIsStable(t *testing.T) {
	want := []string{
		"system_status", "vibarr_status",
		"library_list", "vibarr_list_movies",
		"library_search",
		"library_continue_watching",
		"sports_events_list",
		"creator_channels_list",
		"downloads_queue",
		"downloads_live_status",
		"vibarr_explain_releases",
		"schedules_list",
		"transcodes_list",
		"cleanup_rules_list",
		"cleanup_preview",
		"vibarr_list_indexers",
		"vibarr_search_indexers",
		"vibarr_network_ledger",
		"vibarr_list_jobs",
		"system_doctor",
		"library_add_movie", "vibarr_add_movie",
		"sports_event_create",
		"scanner_scan",
		"schedule_run_now",
		"backup_create",
		"discover_search",
		"calendar_upcoming",
		"requests_list",
		"requests_create",
		"requests_approve",
		"requests_deny",
		"library_add_series",
		"apps_queue",
	}
	got := NewHandler(Deps{}).RegisteredToolNames()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool order changed:\n got %v\nwant %v", got, want)
	}
}
