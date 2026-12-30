package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/requests"
)

func TestAppsQueueCorrelationAndRequestProgress(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()

	// A held built-in Usenet job stands in for the live download Sonarr is tracking.
	HoldBuiltInUsenetForTest(t, srv.downloads, "Test Usenet")
	extID := QueueHeldNZBForTest(t, srv.downloads, "Justice.League.S02E01.1080p", downloads.DownloadTarget{})

	var sonarrHits atomic.Int32
	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sonarrHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/queue" {
			_, _ = w.Write([]byte(`{"totalRecords":1,"records":[{"id":55,"downloadId":"` + extID + `","title":"Justice.League.S02E01.1080p","protocol":"usenet","downloadClient":"Vibarr","status":"downloading","trackedDownloadStatus":"ok","trackedDownloadState":"downloading","size":1048576000,"sizeleft":524288000,"seasonNumber":2,"series":{"title":"Justice League"},"episode":{"seasonNumber":2,"episodeNumber":1}}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer sonarrSrv.Close()

	if _, err := srv.apps.Create(ctx, apps.CreateInput{AppType: "sonarr", Name: "Test Sonarr", BaseURL: sonarrSrv.URL, APIKey: "sk"}); err != nil {
		t.Fatal(err)
	}

	owner, err := srv.auth.CreateOwner(ctx, "admin", "SuperSecret123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := srv.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "alice", Password: "MemberPass123!", Role: "member", WeeklyQuota: 5})
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, _ := srv.auth.CreateSession(ctx, owner.ID)
	memberTok, _ := srv.auth.CreateSession(ctx, member.ID)

	// Create and approve a request for Justice League (alice) and another for an ungrabbed movie (admin).
	rq1, err := srv.requests.Create(ctx, "alice", requests.CreateInput{MediaType: "tv", Title: "Justice League", Year: 2001})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq1.ID); err != nil {
		t.Fatal(err)
	}
	rq2, err := srv.requests.Create(ctx, "admin", requests.CreateInput{MediaType: "movie", Title: "Arrival", Year: 2016})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq2.ID); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/apps/queue correlates the Sonarr downloadId with the built-in job.
	reqQ := httptest.NewRequest(http.MethodGet, "/api/v1/apps/queue", nil)
	reqQ.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	recQ := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recQ, reqQ)
	if recQ.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/apps/queue = %d: %s", recQ.Code, recQ.Body.String())
	}
	var qBody struct {
		AppItems []apps.AppQueueItem `json:"app_items"`
		Summary  map[string]int      `json:"summary"`
	}
	_ = json.Unmarshal(recQ.Body.Bytes(), &qBody)
	if qBody.Summary["matched_count"] != 1 || len(qBody.AppItems) != 1 || !qBody.AppItems[0].DownloaderMatched ||
		qBody.AppItems[0].DownloaderClient != "Test Usenet" || qBody.AppItems[0].DownloaderState != "paused" {
		t.Fatalf("expected 1 Sonarr item matched to the held built-in job, got %+v", qBody)
	}

	// 2. GET /api/v1/requests/progress (owner) returns the live downloader state for rq1 and searching for rq2.
	reqP := httptest.NewRequest(http.MethodGet, "/api/v1/requests/progress", nil)
	reqP.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	recP := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recP, reqP)
	if recP.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/requests/progress = %d: %s", recP.Code, recP.Body.String())
	}
	var pBody struct {
		Progress map[int64]RequestProgress `json:"progress"`
	}
	_ = json.Unmarshal(recP.Body.Bytes(), &pBody)
	p1 := pBody.Progress[rq1.ID]
	if p1.Stage != "paused" || p1.Source != "Test Sonarr · Test Usenet" || !strings.Contains(p1.Detail, "Paused in Test Usenet") {
		t.Fatalf("unexpected live progress for Justice League: %+v", p1)
	}
	p2 := pBody.Progress[rq2.ID]
	if p2.Stage != "searching" {
		t.Fatalf("expected Arrival stage=searching, got %+v", p2)
	}

	// 3. Non-owner (alice) only sees her own request progress (never admin's rq2).
	reqM := httptest.NewRequest(http.MethodGet, "/api/v1/requests/progress", nil)
	reqM.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: memberTok})
	recM := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recM, reqM)
	if recM.Code != http.StatusOK {
		t.Fatalf("member GET /api/v1/requests/progress = %d", recM.Code)
	}
	var mBody struct {
		Progress map[int64]RequestProgress `json:"progress"`
	}
	_ = json.Unmarshal(recM.Body.Bytes(), &mBody)
	if _, ok := mBody.Progress[rq1.ID]; !ok {
		t.Fatalf("member missing her own request progress: %+v", mBody.Progress)
	}
	if _, leaked := mBody.Progress[rq2.ID]; leaked {
		t.Fatalf("member must NOT see owner's request progress: %+v", mBody.Progress)
	}

	// 4. Coalescing and the 4-second cache: 10 concurrent polls across both endpoints reach Sonarr once.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			path := "/api/v1/requests/progress"
			if idx%2 == 0 {
				path = "/api/v1/apps/queue"
			}
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent poll %d returned %d", idx, rec.Code)
			}
		}(i)
	}
	wg.Wait()
	if sonarrHits.Load() != 1 {
		t.Fatalf("expected 1 coalesced/cached upstream poll across 13 requests, got sonarrHits=%d", sonarrHits.Load())
	}
}
