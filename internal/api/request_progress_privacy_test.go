package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRequestsProgressIsolatesDeletedUserAndRedactsClientDetailsForNonOwners(t *testing.T) {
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
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// A held built-in Usenet job with a recognizable internal provider name.
	api.HoldBuiltInUsenetForTest(t, srv.Downloads(), "PrivateUsenet-Lab99")
	api.QueueHeldNZBForTest(t, srv.Downloads(), "Dune.Part.Two.2024.1080p", downloads.DownloadTarget{})

	// 1. Old user "alice" submits a request and is later deleted; a NEW user "alice" registers.
	oldAlice, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "OldAlicePass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	reqSvc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	oldReq, err := reqSvc.Create(ctx, oldAlice.Username, requests.CreateInput{
		UserID:    oldAlice.ID,
		MediaType: "movie",
		TMDBID:    550,
		Title:     "Old Alice Secret",
		Year:      1999,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := authSvc.DeleteHouseholdUser(ctx, oldAlice.ID); err != nil {
		t.Fatal(err)
	}

	newAlice, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "NewAlicePass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	newReq, err := reqSvc.Create(ctx, newAlice.Username, requests.CreateInput{
		UserID:    newAlice.ID,
		MediaType: "movie",
		TMDBID:    693134,
		Title:     "Dune: Part Two",
		Year:      2024,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reqSvc.ApproveWith(ctx, newReq.ID, requests.Options{AutoAddOnApprove: false}); err != nil {
		t.Fatal(err)
	}
	newAliceTok, err := authSvc.CreateSession(ctx, newAlice.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Member polling /api/v1/requests/progress must NOT see deleted oldAlice's request AND must NOT see internal client name.
	reqM, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/requests/progress", nil)
	reqM.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: newAliceTok})
	resM, err := ts.Client().Do(reqM)
	if err != nil {
		t.Fatal(err)
	}
	defer resM.Body.Close()
	if resM.StatusCode != http.StatusOK {
		t.Fatalf("member GET /api/v1/requests/progress status=%d", resM.StatusCode)
	}
	var bodyM struct {
		Progress map[int64]api.RequestProgress `json:"progress"`
	}
	if err := json.NewDecoder(resM.Body).Decode(&bodyM); err != nil {
		t.Fatal(err)
	}
	if _, leaked := bodyM.Progress[oldReq.ID]; leaked {
		t.Fatalf("new user with reused username saw deleted user's request %d in progress: %+v", oldReq.ID, bodyM.Progress)
	}
	mine, ok := bodyM.Progress[newReq.ID]
	if !ok {
		t.Fatalf("expected member's own approved request %d in progress, got %+v", newReq.ID, bodyM.Progress)
	}
	if mine.Stage != "paused" {
		t.Fatalf("expected stage=paused, got %+v", mine)
	}
	if strings.Contains(mine.Source, "PrivateUsenet-Lab99") || strings.Contains(mine.Detail, "PrivateUsenet-Lab99") {
		t.Fatalf("non-owner progress leaked internal download client name: %+v", mine)
	}

	// Owner polling /api/v1/requests/progress still sees full source and detail.
	reqO, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/requests/progress", nil)
	reqO.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	resO, err := ts.Client().Do(reqO)
	if err != nil {
		t.Fatal(err)
	}
	defer resO.Body.Close()
	var bodyO struct {
		Progress map[int64]api.RequestProgress `json:"progress"`
	}
	if err := json.NewDecoder(resO.Body).Decode(&bodyO); err != nil {
		t.Fatal(err)
	}
	ownerView := bodyO.Progress[newReq.ID]
	if !strings.Contains(ownerView.Source, "PrivateUsenet-Lab99") {
		t.Fatalf("expected owner progress to retain client source, got %+v", ownerView)
	}
}
