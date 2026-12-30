package requests

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateRejectsControlCharsAndSkipsAutoApproveWithoutTMDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil, nil)
	if _, err := svc.Create(ctx, "member", CreateInput{
		Title:     "Bad\r\nSubject: Injected",
		MediaType: "movie",
	}); err == nil {
		t.Fatal("expected Create to reject title containing CR/LF control characters")
	}

	// Non-owner manual request without TMDB ID must never auto-approve even if user has AutoApprove.
	res, err := svc.SubmitWorkflow(ctx, Requester{
		UserID:      2,
		Username:    "member",
		Role:        "member",
		AutoApprove: true,
	}, CreateInput{
		TMDBID:    0,
		Title:     "Manual Unlinked Title",
		MediaType: "movie",
	}, Gates{})
	if err != nil {
		t.Fatalf("SubmitWorkflow failed: %v", err)
	}
	if res.AutoApproved || res.Request.Status == "approved" {
		t.Fatalf("expected tmdb_id=0 member request not to auto-approve, got auto=%v status=%q", res.AutoApproved, res.Request.Status)
	}
}
