package api_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

// library_add_series (member path) must honor the household 'auto_approve_members' option exactly
// like requests_create does: pending when off, auto-approved when on. (The member's weekly quota
// of 3 is used up by the three calls below.)
func TestMCPCycle60LibraryAddSeriesHonorsAutoApproveMembers(t *testing.T) {
	srv, _, dbm, _, memberCookie, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	ctx := context.Background()
	member := &mcpSim{t: t, url: ts.URL, cookie: memberCookie}

	// Default: auto_approve_members=false -> pending request.
	off := member.mustCall("library_add_series", map[string]any{"title": "Slow Horses", "year": 2022, "tmdb_id": 95480})
	if off["mode"] != "request" || off["auto_approved"] != false || off["request"].(map[string]any)["status"] != "pending" {
		t.Fatalf("with auto_approve_members off the series request must stay pending: %+v", off)
	}

	on := true
	if _, err := requests.NewService(dbm, nil, nil).SaveOptions(ctx, requests.OptionsPatch{AutoApproveMembers: &on}); err != nil {
		t.Fatal(err)
	}

	series := member.mustCall("library_add_series", map[string]any{"title": "Shōgun", "year": 2024, "tmdb_id": 126308})
	if series["mode"] != "request" || series["auto_approved"] != true {
		t.Fatalf("library_add_series must auto-approve for members when the option is on: %+v", series)
	}
	if st := series["request"].(map[string]any)["status"]; st == "pending" {
		t.Fatalf("auto-approved series request must not be pending: %+v", series)
	}

	// Parity: requests_create gives the same answer for the same member and option.
	viaCreate := member.mustCall("requests_create", map[string]any{"title": "Andor", "media_type": "tv", "tmdb_id": 83867, "year": 2022})
	if viaCreate["auto_approved"] != true {
		t.Fatalf("requests_create parity broken: %+v", viaCreate)
	}
}
