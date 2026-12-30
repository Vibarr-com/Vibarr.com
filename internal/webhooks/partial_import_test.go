package webhooks

import (
	"strings"
	"testing"
)

func TestPartiallyImportedEventCatalogAndSummary(t *testing.T) {
	if !IsDispatchable("download.partially_imported") {
		t.Fatalf("expected download.partially_imported to be dispatchable in EventCatalog")
	}
	title, body, hi := summarizeEvent("download.partially_imported", map[string]any{
		"final_path":  "TV/Show/Season 01/Show - S01E01.mkv",
		"left_behind": 2,
		"note":        "2 video file(s) of this download were not imported and were left in the download folder.",
	})
	if !strings.Contains(strings.ToLower(title), "partially imported") {
		t.Fatalf("unexpected title %q", title)
	}
	if !strings.Contains(body, "2") || !strings.Contains(body, "download folder") {
		t.Fatalf("unexpected body %q", body)
	}
	if hi {
		t.Fatalf("expected non-high-priority notification for partial import")
	}
}
