package requests_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

func TestOwnerListKeepsOldPendingRequests(t *testing.T) {
	svc, _, _ := openRequestsWithLibrary(t)
	ctx := context.Background()
	add := func(tmdbID int64) int64 {
		t.Helper()
		r, err := svc.Create(ctx, "sam", requests.CreateInput{MediaType: "movie", TMDBID: tmdbID, Title: "Film", Year: 2026, UserID: 2})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	oldest := add(1)
	for i := int64(2); i <= 106; i++ {
		if _, err := svc.Deny(ctx, add(i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(200); i < 320; i++ {
		add(i)
	}
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending, done := 0, 0
	for i, r := range list {
		if i > 0 && r.ID >= list[i-1].ID {
			t.Fatalf("list is not newest first at %d", i)
		}
		if r.Status == "pending" {
			pending++
		} else {
			done++
		}
	}
	if pending != 121 || list[len(list)-1].ID != oldest {
		t.Fatalf("listed %d of 121 pending requests, last id %d, want %d", pending, list[len(list)-1].ID, oldest)
	}
	if done != 100 {
		t.Fatalf("listed %d finished requests, want the newest 100", done)
	}
}
