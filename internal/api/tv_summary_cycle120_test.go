package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestTVSummaryAndOnDemandGetSeries_Cycle120(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()

	owner, err := srv.auth.CreateOwner(ctx, "admin", "SuperSecret123!")
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, _ := srv.auth.CreateSession(ctx, owner.ID)

	sr, err := srv.tv.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID: 95396,
		Title:  "Severance",
		Year:   2022,
		Seasons: []tv.SeasonSpec{
			{SeasonNumber: 1, EpisodeCount: 9},
			{SeasonNumber: 2, EpisodeCount: 10},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark 2 episodes available and 1 grabbed in Season 1.
	_, _ = srv.db.Main.ExecContext(ctx, "UPDATE episodes SET status = 'available' WHERE title_id = ? AND season_number = 1 AND episode_number IN (1, 2)", sr.ID)
	_, _ = srv.db.Main.ExecContext(ctx, "UPDATE episodes SET status = 'grabbed' WHERE title_id = ? AND season_number = 1 AND episode_number = 3", sr.ID)

	// 1. GET /api/v1/tv?summary=1 returns aggregated counts & seasons[] with empty episodes[].
	reqSum := httptest.NewRequest(http.MethodGet, "/api/v1/tv?summary=1", nil)
	reqSum.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	recSum := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSum, reqSum)
	if recSum.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/tv?summary=1 = %d: %s", recSum.Code, recSum.Body.String())
	}
	var sumList []tv.Series
	if err := json.Unmarshal(recSum.Body.Bytes(), &sumList); err != nil || len(sumList) != 1 {
		t.Fatalf("unexpected summary list: len=%d err=%v", len(sumList), err)
	}
	got := sumList[0]
	if got.EpisodeCount != 19 || got.AvailableCount != 2 || got.GrabbedCount != 1 || len(got.Episodes) != 0 || len(got.Seasons) != 2 {
		t.Fatalf("unexpected summary stats: %+v", got)
	}
	if got.Seasons[0].Season != 1 || got.Seasons[0].Total != 9 || got.Seasons[0].Have != 2 || got.Seasons[0].Grabbed != 1 {
		t.Fatalf("unexpected season 1 summary: %+v", got.Seasons[0])
	}

	// 2. GET /api/v1/tv/{id} returns full 19 ordered episodes on demand.
	reqOne := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/tv/%d", sr.ID), nil)
	reqOne.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	recOne := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOne, reqOne)
	if recOne.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/tv/%d = %d: %s", sr.ID, recOne.Code, recOne.Body.String())
	}
	var one tv.Series
	if err := json.Unmarshal(recOne.Body.Bytes(), &one); err != nil {
		t.Fatal(err)
	}
	if len(one.Episodes) != 19 || one.AvailableCount != 2 || one.GrabbedCount != 1 {
		t.Fatalf("unexpected GET /api/v1/tv/{id}: eps=%d avail=%d grabbed=%d", len(one.Episodes), one.AvailableCount, one.GrabbedCount)
	}

	// 3. Plain GET /api/v1/tv (backwards compatible) still includes full episodes[].
	reqFull := httptest.NewRequest(http.MethodGet, "/api/v1/tv", nil)
	reqFull.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	recFull := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recFull, reqFull)
	var fullList []tv.Series
	_ = json.Unmarshal(recFull.Body.Bytes(), &fullList)
	if len(fullList) != 1 || len(fullList[0].Episodes) != 19 {
		t.Fatalf("expected full GET /api/v1/tv to include 19 episodes, got %+v", fullList)
	}
}
