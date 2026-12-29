package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCycle128MCPLibrarySummaryForwardingAndAppsQueue(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	radarrPosted := 0
	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"path":"/movies","accessible":true}]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1,"name":"HD-1080p"}]`))
		case "/api/v3/movie/lookup/tmdb":
			_, _ = w.Write([]byte(`{"tmdbId":693134,"title":"Dune: Part Two","year":2024,"titleSlug":"dune-part-two-693134"}`))
		case "/api/v3/movie":
			radarrPosted++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":77,"title":"Dune: Part Two"}`))
		case "/api/v3/queue":
			_, _ = w.Write([]byte(`{
				"totalRecords": 1,
				"records": [{
					"id": 9,
					"downloadId": "SABnzbd_nzo_mcp1",
					"title": "Dune.Part.Two.2024.2160p.WEB-DL",
					"protocol": "usenet",
					"downloadClient": "SABnzbd",
					"status": "downloading",
					"trackedDownloadStatus": "ok",
					"trackedDownloadState": "downloading",
					"size": 1000000000,
					"sizeleft": 250000000,
					"movie": {"title": "Dune: Part Two", "year": 2024, "tmdbId": 693134}
				}]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer radarrSrv.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	reqSvc := requests.NewService(dbm, movSvc, tvSvc)
	appSvc := apps.NewService(dbm)
	if _, err := appSvc.Create(ctx, apps.CreateInput{AppType: "radarr", Name: "Radarr", BaseURL: radarrSrv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}

	// Seed a multi-season TV series so library_list proves compact summary mode (no huge episodes array).
	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID:         95396,
		Title:          "Severance",
		Year:           2022,
		InitialSeasons: 2,
		EpsPerSeason:   10,
	}); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(Deps{
		DB:       dbm,
		Movies:   movSvc,
		TV:       tvSvc,
		Requests: reqSvc,
		Apps:     appSvc,
	})

	owner := &auth.User{ID: 1, Username: "admin", Role: "owner", Scopes: []string{auth.ScopeAdmin}}
	member := &auth.User{ID: 2, Username: "alice", Role: "member", Scopes: []string{auth.ScopeRead, auth.ScopeMCPWrite}}

	// 1. library_list returns SQL-aggregated season summaries (not all 20 full episode rows) + total_tv.
	listOut := callTool(t, h, owner, "library_list", `{"media_type":"tv","limit":10}`)
	listRes, _ := listOut["result"].(map[string]any)
	scBytes, _ := json.Marshal(listRes["structuredContent"])
	var listPayload struct {
		TotalTV int `json:"total_tv"`
		TV      []struct {
			Title        any                `json:"title"`
			EpisodeCount int                `json:"episode_count"`
			Episodes     []any              `json:"episodes"`
			Seasons      []tv.SeasonSummary `json:"seasons"`
		} `json:"tv"`
	}
	if err := json.Unmarshal(scBytes, &listPayload); err != nil {
		t.Fatal(err)
	}
	if listPayload.TotalTV != 1 || len(listPayload.TV) != 1 {
		t.Fatalf("expected total_tv=1, got %+v", listPayload)
	}
	if len(listPayload.TV[0].Episodes) != 0 || len(listPayload.TV[0].Seasons) != 2 || listPayload.TV[0].EpisodeCount != 20 {
		t.Fatalf("expected compact seasons (2 seasons, 20 episode_count, 0 inline episodes), got %+v", listPayload.TV[0])
	}

	// 2. Owner requests_create auto-approves AND forwards to connected Radarr.
	reqOut := callTool(t, h, owner, "requests_create", `{"title":"Dune: Part Two","media_type":"movie","year":2024,"tmdb_id":693134}`)
	reqRes, _ := reqOut["result"].(map[string]any)
	if isErr, _ := reqRes["isError"].(bool); isErr {
		t.Fatalf("requests_create failed: %+v", reqRes)
	}
	reqBytes, _ := json.Marshal(reqRes["structuredContent"])
	var reqPayload struct {
		AutoApproved bool `json:"auto_approved"`
		Forwarded    []struct {
			Status string         `json:"status"`
			Detail map[string]any `json:"detail"`
		} `json:"forwarded"`
	}
	if err := json.Unmarshal(reqBytes, &reqPayload); err != nil {
		t.Fatal(err)
	}
	if !reqPayload.AutoApproved || len(reqPayload.Forwarded) != 1 || reqPayload.Forwarded[0].Status != "added" || radarrPosted != 1 {
		t.Fatalf("expected auto-approved request forwarded to Radarr, got %+v posted=%d", reqPayload, radarrPosted)
	}

	// 3. apps_queue works for owner and is denied for non-owner member.
	qOut := callTool(t, h, owner, "apps_queue", `{}`)
	qRes, _ := qOut["result"].(map[string]any)
	if isErr, _ := qRes["isError"].(bool); isErr {
		t.Fatalf("apps_queue failed: %+v", qRes)
	}
	qBytes, _ := json.Marshal(qRes["structuredContent"])
	var qPayload struct {
		Count int `json:"count"`
		Items []struct {
			TMDBID     int64          `json:"tmdb_id"`
			MediaTitle map[string]any `json:"media_title"`
		} `json:"items"`
	}
	if err := json.Unmarshal(qBytes, &qPayload); err != nil {
		t.Fatal(err)
	}
	if qPayload.Count != 1 || qPayload.Items[0].TMDBID != 693134 {
		t.Fatalf("expected 1 Radarr queue item with TMDBID=693134, got %+v", qPayload)
	}

	memQ := callTool(t, h, member, "apps_queue", `{}`)
	if memQ["error"] == nil {
		t.Fatalf("expected non-owner member to be denied owner-only apps_queue, got %+v", memQ)
	}
}
