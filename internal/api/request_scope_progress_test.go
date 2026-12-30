package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

func TestSeasonRequestIsMeasuredByWhatWasAskedFor(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	exec := func(query string, args ...any) { t.Helper(); forwardTestExec(t, h.s, query, args...) }
	exec(`INSERT INTO titles (id, media_type, tmdb_id, title, year, created_at, updated_at) VALUES (700, 'tv', 9200, 'Long Show', 2020, '', '')`)
	for season, status := range map[int]string{1: "available", 2: "missing"} {
		for ep := 1; ep <= 2; ep++ {
			exec(`INSERT INTO episodes (title_id, season_number, episode_number, name, status, air_date, monitored, created_at, updated_at) VALUES (700, ?, ?, 'E', ?, '2020-01-01', 1, '', '')`, season, ep, status)
		}
	}
	exec(`INSERT INTO episodes (title_id, season_number, episode_number, name, status, air_date, monitored, created_at, updated_at) VALUES (700, 3, 1, 'E', 'missing', '2099-01-01', 1, '', '')`)
	exec(`INSERT INTO episodes (title_id, season_number, episode_number, name, status, air_date, monitored, created_at, updated_at) VALUES (700, 4, 1, 'E', 'available', '2020-01-01', 1, '', '')`)

	approved := func(targets ...requests.RequestTarget) int64 {
		t.Helper()
		rq, err := h.s.requests.Create(ctx, h.member1.Username, requests.CreateInput{
			UserID: h.member1.ID, MediaType: "tv", TMDBID: 9200, Title: "Long Show", Year: 2020, Targets: targets,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.requests.ApproveWith(ctx, rq.ID, requests.Options{}); err != nil {
			t.Fatal(err)
		}
		return rq.ID
	}
	season2 := approved(requests.RequestTarget{Scope: "season", SeasonNumber: 2})
	oneEpisode := approved(requests.RequestTarget{Scope: "episode", SeasonNumber: 1, EpisodeNumber: 2})
	mixed := approved(requests.RequestTarget{Scope: "episode", SeasonNumber: 1, EpisodeNumber: 1}, requests.RequestTarget{Scope: "season", SeasonNumber: 3})
	unlisted := approved(requests.RequestTarget{Scope: "season", SeasonNumber: 4}, requests.RequestTarget{Scope: "season", SeasonNumber: 5})
	for _, id := range []int64{season2, oneEpisode, mixed, unlisted} {
		if rec := h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", id), ""); rec.Code != http.StatusOK {
			t.Fatalf("vote = %d %s", rec.Code, rec.Body.String())
		}
	}

	// The voter's list carries no seasons, so it has to come out the same as the requester's.
	for who, token := range map[string]string{"requester": h.mem1Token, "voter": h.mem2Token} {
		var cards []EnrichedMediaRequest
		if err := json.Unmarshal(h.do(token, http.MethodGet, "/api/v1/requests", "").Body.Bytes(), &cards); err != nil {
			t.Fatal(err)
		}
		reasons := map[int64]string{}
		for _, c := range cards {
			reasons[c.ID] = c.StatusReason
		}
		for id, want := range map[int64]string{
			season2:    "Searching indexers for matching release",
			oneEpisode: "Ready to Watch",
			mixed:      "Ready to Watch — 1 of 2 episodes available",
			unlisted:   "Ready to Watch — 1 of 2 episodes available",
		} {
			if reasons[id] != want {
				t.Errorf("%s card for request %d = %q, want %q", who, id, reasons[id], want)
			}
		}
	}

	var progress struct {
		Progress map[int64]RequestProgress `json:"progress"`
	}
	if err := json.Unmarshal(h.do(h.mem1Token, http.MethodGet, "/api/v1/requests/progress", "").Body.Bytes(), &progress); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{season2: "searching", oneEpisode: "available", mixed: "partial", unlisted: "partial"} {
		if got := progress.Progress[id]; got.Stage != want {
			t.Errorf("progress for request %d = %+v, want stage %q", id, got, want)
		}
	}

	ready := func() string {
		return strings.TrimSpace(h.do(h.mem2Token, http.MethodGet, "/api/v1/requests/ready", "").Body.String())
	}
	dismiss := func() int {
		return h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/ready/dismiss", season2), "").Code
	}
	if got := ready(); got != "[]" {
		t.Errorf("voter told too early: %s", got)
	}
	if code := dismiss(); code != http.StatusNotFound {
		t.Errorf("dismiss before it is ready = %d, want 404", code)
	}
	exec(`UPDATE requests SET status = 'fulfilled' WHERE id = ?`, season2)
	if got := ready(); !strings.Contains(got, "Long Show") {
		t.Errorf("voter not told once it is ready: %s", got)
	}
	if code := dismiss(); code != http.StatusOK || ready() != "[]" {
		t.Errorf("dismiss = %d, notices left %s", code, ready())
	}
}
