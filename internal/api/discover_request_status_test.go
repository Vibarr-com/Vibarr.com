package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/metadata"
)

func TestFilterBlacklistedAnnotatesOpenRequestStatus(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "viewer1",
		Password: "ViewerPassword123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		rows := []struct {
			uid    int64
			by     string
			mt     string
			tmdbID int64
			title  string
			status string
		}{
			{owner.ID, owner.Username, "tv", 259909, "Dexter: Resurrection", "pending"},
			{owner.ID, owner.Username, "movie", 603, "The Matrix", "approved"},
			{owner.ID, owner.Username, "movie", 550, "Fight Club", "denied"},
		}
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, 2025, ?, '', ?, ?)",
				r.uid, r.by, r.mt, r.tmdbID, r.title, r.status, now, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	input := []metadata.MovieSearchHit{
		{TMDBID: 259909, MediaType: "tv", Title: "Dexter: Resurrection"},
		{TMDBID: 603, MediaType: "movie", Title: "The Matrix"},
		{TMDBID: 550, MediaType: "movie", Title: "Fight Club"},
		{TMDBID: 680, MediaType: "movie", Title: "Pulp Fiction"},
	}

	// Verify a non-owner member sees open request statuses (pending/approved) while denied/unrequested stay empty.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/discover/smart-hunt", nil)
	req = req.WithContext(auth.WithUser(ctx, &auth.User{ID: member.ID, Username: member.Username, Role: member.Role}))
	got := srv.filterBlacklisted(req, input)

	byKey := map[int64]string{}
	for _, h := range got {
		byKey[h.TMDBID] = h.RequestStatus
	}
	if byKey[259909] != "pending" {
		t.Fatalf("Dexter request_status = %q, want pending", byKey[259909])
	}
	if byKey[603] != "approved" {
		t.Fatalf("Matrix request_status = %q, want approved", byKey[603])
	}
	if byKey[550] != "" {
		t.Fatalf("denied Fight Club request_status = %q, want empty", byKey[550])
	}
	if byKey[680] != "" {
		t.Fatalf("unrequested Pulp Fiction request_status = %q, want empty", byKey[680])
	}
}
