package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
)

type localFeaturesHarness struct {
	t          *testing.T
	s          *Server
	mux        *http.ServeMux
	owner      *auth.User
	member1    auth.HouseholdUser
	member2    auth.HouseholdUser
	kid        auth.HouseholdUser
	ownerToken string
	mem1Token  string
	mem2Token  string
	kidToken   string
}

// newLocalFeaturesHarness mounts our new handlers onto an isolated local ServeMux wrapped with
// s.auth.Require so s.mux is never mutated and tests run without touching server.go.
func newLocalFeaturesHarness(t *testing.T) *localFeaturesHarness {
	t.Helper()
	s := newInternalTestServer(t)
	ctx := context.Background()

	owner, err := s.auth.CreateOwner(ctx, "owner_main", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	mem1, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "member_one",
		Password:    "MemberPass123!",
		Role:        "member",
		WeeklyQuota: 5,
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser member1: %v", err)
	}
	mem2, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "member_two",
		Password:    "MemberPass123!",
		Role:        "member",
		WeeklyQuota: 5,
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser member2: %v", err)
	}
	kid, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "kid_one",
		Password:    "KidProfile123!",
		Role:        "kid",
		MaxRating:   "PG",
		WeeklyQuota: 3,
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser kid: %v", err)
	}

	mustTok := func(uid int64) string {
		tok, serr := s.auth.CreateSession(ctx, uid)
		if serr != nil {
			t.Fatalf("CreateSession(%d): %v", uid, serr)
		}
		return tok
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/discover/recommendations", s.auth.Require(s.handleDiscoverRecommendations))
	mux.HandleFunc("GET /api/v1/watchlist", s.auth.Require(s.handleListWatchlist))
	mux.HandleFunc("POST /api/v1/watchlist", s.auth.Require(s.handleAddWatchlist))
	mux.HandleFunc("DELETE /api/v1/watchlist/{mediaType}/{tmdbId}", s.auth.Require(s.handleRemoveWatchlist))
	mux.HandleFunc("GET /api/v1/discover/person/{id}", s.auth.Require(s.handleGetPersonFilmography))
	mux.HandleFunc("GET /api/v1/player/shuffle-tv", s.auth.Require(s.handleGetShuffleTV))
	mux.HandleFunc("GET /api/v1/player/pick-tonight", s.auth.Require(s.handlePickTonight))
	mux.HandleFunc("GET /api/v1/requests", s.auth.Require(s.handleListRequests))
	mux.HandleFunc("POST /api/v1/requests", s.auth.Require(s.handleCreateRequest))
	mux.HandleFunc("POST /api/v1/requests/{id}/vote", s.auth.Require(s.handleVoteRequest))
	mux.HandleFunc("GET /api/v1/requests/progress", s.auth.Require(s.handleRequestsProgress))
	mux.HandleFunc("GET /api/v1/requests/ready", s.auth.Require(s.handleRequestsReady))
	mux.HandleFunc("POST /api/v1/requests/{id}/ready/dismiss", s.auth.Require(s.handleDismissRequestReady))

	return &localFeaturesHarness{
		t:          t,
		s:          s,
		mux:        mux,
		owner:      owner,
		member1:    mem1,
		member2:    mem2,
		kid:        kid,
		ownerToken: mustTok(owner.ID),
		mem1Token:  mustTok(mem1.ID),
		mem2Token:  mustTok(mem2.ID),
		kidToken:   mustTok(kid.ID),
	}
}

func (h *localFeaturesHarness) do(token, method, path, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *localFeaturesHarness) seedTMDBCache(cacheKey, kind string, payload any) {
	h.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatalf("marshal cache payload: %v", err)
	}
	now := time.Now().UTC().Unix()
	if _, err := h.s.db.Cache.Exec(
		"INSERT OR REPLACE INTO tmdb_cache (cache_key, kind, payload_json, expires_at, updated_at) VALUES (?, ?, ?, ?, ?)",
		cacheKey, kind, string(raw), now+3600, now,
	); err != nil {
		h.t.Fatalf("seed tmdb_cache %s: %v", cacheKey, err)
	}
}

func TestRecommendationsNewEpisodesRailsFallbackAndKidIsolation(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	// 1. Anonymous caller is rejected.
	if rec := h.do("", http.MethodGet, "/api/v1/discover/recommendations", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET recommendations = %d, want 401", rec.Code)
	}

	// Seed library titles:
	// - Adult sci-fi series (TMDB 1100) with S01E01, S01E02, S01E03 available
	// - Kid-approved animated series (TMDB 2200) with S01E01, S01E02 available
	// - Available movie in library (TMDB 3300) + completed movie (TMDB 3301) + blacklisted movie (TMDB 3302)
	var adultTVID, kidTVID, libMovieID, completedMovieID int64
	var adultEp1ID, adultEp2ID, kidEp1ID, kidEp2ID int64

	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, created_at, updated_at) VALUES ('tv', 1100, 'Dark Orbit', 2024, 'https://image.tmdb.org/t/p/w342/orbit.jpg', ?, ?) RETURNING id",
			now, now,
		).Scan(&adultTVID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'Launch', 'available', 'TV/Dark Orbit/S01E01.mkv', ?, ?) RETURNING id",
			adultTVID, now, now,
		).Scan(&adultEp1ID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 2, 'Drift', 'available', 'TV/Dark Orbit/S01E02.mkv', ?, ?) RETURNING id",
			adultTVID, now, now,
		).Scan(&adultEp2ID); err != nil {
			return err
		}
		if _, err := tx.Exec(
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 3, 'Reentry', 'available', 'TV/Dark Orbit/S01E03.mkv', ?, ?)",
			adultTVID, now, now,
		); err != nil {
			return err
		}

		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, created_at, updated_at) VALUES ('tv', 2200, 'Sunny Paws', 2023, 'https://image.tmdb.org/t/p/w342/paws.jpg', ?, ?) RETURNING id",
			now, now,
		).Scan(&kidTVID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'Puppy Day', 'available', 'TV/Sunny Paws/S01E01.mkv', ?, ?) RETURNING id",
			kidTVID, now, now,
		).Scan(&kidEp1ID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 2, 'Park Adventure', 'available', 'TV/Sunny Paws/S01E02.mkv', ?, ?) RETURNING id",
			kidTVID, now, now,
		).Scan(&kidEp2ID); err != nil {
			return err
		}

		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, created_at, updated_at) VALUES ('movie', 3300, 'Starlight Express', 2022, 'https://image.tmdb.org/t/p/w342/star.jpg', ?, ?) RETURNING id",
			now, now,
		).Scan(&libMovieID); err != nil {
			return err
		}
		if _, err := tx.Exec(
			"INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'available', 'Movies/Starlight/movie.mkv', ?, ?)",
			libMovieID, now, now,
		); err != nil {
			return err
		}
		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, created_at, updated_at) VALUES ('movie', 3301, 'Already Seen Film', 2021, '', ?, ?) RETURNING id",
			now, now,
		).Scan(&completedMovieID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed titles: %v", err)
	}

	// Force offline mode on s.meta (before seeding tmdb_cache, as SetTMDBKey clears caches) so unit tests never contact real TMDB.
	_ = h.s.meta.SetTMDBKey(ctx, "offline-unit-test-key")

	// Seed TMDB recommendation cache for Dark Orbit (tv:1100), Sunny Paws (tv:2200), and Starlight Express (movie:3300).
	h.seedTMDBCache("en-US:rec:tv:1100", "search", map[string]any{
		"hits": []metadata.MovieSearchHit{
			{TMDBID: 1105, MediaType: "tv", Title: "Nebula Rising", Year: 2025, PosterURL: "https://image.tmdb.org/t/p/w342/neb.jpg"},
			{TMDBID: 2200, MediaType: "tv", Title: "Sunny Paws", Year: 2023, PosterURL: "https://image.tmdb.org/t/p/w342/paws.jpg"},
		},
	})
	h.seedTMDBCache("en-US:rec:movie:3300", "search", map[string]any{
		"hits": []metadata.MovieSearchHit{
			{TMDBID: 3301, MediaType: "movie", Title: "Already Seen Film", Year: 2021},
			{TMDBID: 3302, MediaType: "movie", Title: "Blocked Sequel", Year: 2023},
			{TMDBID: 3305, MediaType: "movie", Title: "Cosmic Horizon", Year: 2025, PosterURL: "https://image.tmdb.org/t/p/w342/cos.jpg"},
		},
	})
	h.seedTMDBCache("en-US:rec:tv:2200", "search", map[string]any{
		"hits": []metadata.MovieSearchHit{
			{TMDBID: 2205, MediaType: "tv", Title: "Friendly Forest", Year: 2024, PosterURL: "https://image.tmdb.org/t/p/w342/forest.jpg"},
			{TMDBID: 1105, MediaType: "tv", Title: "Nebula Rising", Year: 2025, PosterURL: "https://image.tmdb.org/t/p/w342/neb.jpg"},
		},
	})

	// 2. Member2 has zero watch history -> gets "Inspired by Your Library: ..." fallback rails.
	recFallback := h.do(h.mem2Token, http.MethodGet, "/api/v1/discover/recommendations", "")
	if recFallback.Code != http.StatusOK {
		t.Fatalf("member2 recommendations = %d %s", recFallback.Code, recFallback.Body.String())
	}
	var fbBody struct {
		NewEpisodes []NewEpisodeRailItem `json:"new_episodes"`
		Rails       []RecommendationRail `json:"rails"`
	}
	if err := json.Unmarshal(recFallback.Body.Bytes(), &fbBody); err != nil {
		t.Fatal(err)
	}
	if len(fbBody.NewEpisodes) != 0 {
		t.Fatalf("expected 0 new_episodes for fresh user, got %+v", fbBody.NewEpisodes)
	}
	if len(fbBody.Rails) == 0 || !strings.HasPrefix(fbBody.Rails[0].Label, "Inspired by Your Library: ") {
		t.Fatalf("expected library fallback rail for fresh user, got %+v", fbBody.Rails)
	}

	// 3. Member1 watched S01E01 of Dark Orbit, watched Starlight Express (>300s), completed Already Seen Film (3301),
	// and blacklisted Blocked Sequel (3302).
	if _, err := h.s.blacklist.Add(ctx, blacklist.AddInput{
		Scope:     "personal",
		Username:  h.member1.Username,
		TMDBID:    3302,
		MediaType: "movie",
		Title:     "Blocked Sequel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO watch_progress (user_id, root_id, rel_path, title_id, episode_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
			 VALUES (?, '', 'TV/Dark Orbit/S01E01.mkv', ?, ?, 'tv', 1100, 2400, 2400, 1, ?)`,
			h.member1.ID, adultTVID, adultEp1ID, now,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO watch_history (session_key, user_id, username, media_type, title_id, tmdb_id, title, year, started_at, updated_at, watched_sec, duration_s, completed)
			 VALUES ('sess-m1-star', ?, ?, 'movie', ?, 3300, 'Starlight Express', 2022, ?, ?, 900, 5400, 0)`,
			h.member1.ID, h.member1.Username, libMovieID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO watch_progress (user_id, root_id, rel_path, title_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
			 VALUES (?, '', 'Movies/Seen/movie.mkv', ?, 'movie', 3301, 5000, 5000, 1, ?)`,
			h.member1.ID, completedMovieID, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	recM1 := h.do(h.mem1Token, http.MethodGet, "/api/v1/discover/recommendations", "")
	if recM1.Code != http.StatusOK {
		t.Fatalf("member1 recommendations = %d %s", recM1.Code, recM1.Body.String())
	}
	var m1Body struct {
		NewEpisodes []NewEpisodeRailItem `json:"new_episodes"`
		Rails       []RecommendationRail `json:"rails"`
	}
	if err := json.Unmarshal(recM1.Body.Bytes(), &m1Body); err != nil {
		t.Fatal(err)
	}
	if len(m1Body.NewEpisodes) != 1 {
		t.Fatalf("expected 1 new_episodes series for member1, got %+v", m1Body.NewEpisodes)
	}
	ne := m1Body.NewEpisodes[0]
	if ne.TitleID != adultTVID || ne.NextSeason != 1 || ne.NextEpisode != 2 || ne.EpisodeID != adultEp2ID || ne.UnwatchedAvailableCount != 2 || !ne.Playable {
		t.Fatalf("unexpected new_episodes item: %+v", ne)
	}

	foundStarRail := false
	foundOrbitRail := false
	for _, rail := range m1Body.Rails {
		if rail.SeedTMDBID == 3300 {
			foundStarRail = true
			if rail.Label != "Because You Watched Starlight Express" {
				t.Fatalf("unexpected label %q", rail.Label)
			}
			for _, it := range rail.Items {
				if it.TMDBID == 3301 || it.TMDBID == 3302 {
					t.Fatalf("completed (3301) or blacklisted (3302) hit leaked into rail: %+v", it)
				}
			}
		}
		if rail.SeedTMDBID == 1100 {
			foundOrbitRail = true
			for _, it := range rail.Items {
				if it.TMDBID == 2200 && (!it.Playable || it.TitleID != kidTVID) {
					t.Fatalf("expected library series 2200 decorated playable=true title_id=%d, got %+v", kidTVID, it)
				}
			}
		}
	}
	if !foundStarRail || !foundOrbitRail {
		t.Fatalf("expected both Personalized rails for member1, got %+v", m1Body.Rails)
	}

	// 4. Kid isolation: empty allowlist -> strictly empty.
	recKidEmpty := h.do(h.kidToken, http.MethodGet, "/api/v1/discover/recommendations", "")
	if recKidEmpty.Code != http.StatusOK {
		t.Fatalf("kid empty recommendations = %d", recKidEmpty.Code)
	}
	if strings.Contains(recKidEmpty.Body.String(), "Dark Orbit") || strings.Contains(recKidEmpty.Body.String(), "Nebula Rising") {
		t.Fatalf("kid with empty allowlist saw adult titles: %s", recKidEmpty.Body.String())
	}

	// Allowlist ONLY Sunny Paws (tv:2200) and Friendly Forest (tv:2205) for kid, and record kid watched S01E01.
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "tv", 2200, "Sunny Paws", 2023, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "tv", 2205, "Friendly Forest", 2024, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO watch_history (session_key, user_id, username, media_type, title_id, tmdb_id, title, season, episode, started_at, updated_at, watched_sec, duration_s, completed)
			 VALUES ('sess-kid-paws', ?, ?, 'tv', ?, 2200, 'Sunny Paws', 1, 1, ?, ?, 600, 1200, 1)`,
			h.kid.ID, h.kid.Username, kidTVID, now, now,
		)
		if err != nil {
			return err
		}
		// Even if watch_history somehow had an adult row, kid must NOT see Dark Orbit unless allowlisted!
		_, err = tx.Exec(
			`INSERT INTO watch_history (session_key, user_id, username, media_type, title_id, tmdb_id, title, season, episode, started_at, updated_at, watched_sec, duration_s, completed)
			 VALUES ('sess-kid-stale', ?, ?, 'tv', ?, 1100, 'Dark Orbit', 1, 1, ?, ?, 600, 1200, 1)`,
			h.kid.ID, h.kid.Username, adultTVID, now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = kidEp1ID

	recKid := h.do(h.kidToken, http.MethodGet, "/api/v1/discover/recommendations", "")
	if recKid.Code != http.StatusOK {
		t.Fatalf("kid recommendations = %d %s", recKid.Code, recKid.Body.String())
	}
	var kidBody struct {
		NewEpisodes []NewEpisodeRailItem `json:"new_episodes"`
		Rails       []RecommendationRail `json:"rails"`
	}
	if err := json.Unmarshal(recKid.Body.Bytes(), &kidBody); err != nil {
		t.Fatal(err)
	}
	if len(kidBody.NewEpisodes) != 1 || kidBody.NewEpisodes[0].TitleID != kidTVID || kidBody.NewEpisodes[0].EpisodeID != kidEp2ID {
		t.Fatalf("expected kid to only see Sunny Paws S01E02 in new_episodes, got %+v", kidBody.NewEpisodes)
	}
	if strings.Contains(recKid.Body.String(), "Dark Orbit") || strings.Contains(recKid.Body.String(), "Nebula Rising") {
		t.Fatalf("non-allowlisted title leaked to kid recommendations: %s", recKid.Body.String())
	}
}

func TestWatchlistCRUDAutoRequestNewlyPlayableAndKidAllowlist(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	// Stub request title lookup so auto_request succeeds offline without external TMDB calls.
	h.s.SetRequestTitleLookup(func(_ context.Context, mediaType string, tmdbID int64) (string, int, bool, error) {
		return "Future Masterpiece", 2025, true, nil
	})

	if rec := h.do("", http.MethodGet, "/api/v1/watchlist", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET watchlist = %d, want 401", rec.Code)
	}
	if rec := h.do(h.kidToken, http.MethodPost, "/api/v1/watchlist", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty POST watchlist = %d, want 400", rec.Code)
	}
	// Kid blocked from bookmarking unapproved title.
	if rec := h.do(h.kidToken, http.MethodPost, "/api/v1/watchlist", `{"media_type":"movie","tmdb_id":7700,"title":"Adult Heist","year":2025}`); rec.Code != http.StatusForbidden {
		t.Fatalf("kid non-allowlisted watchlist = %d, want 403", rec.Code)
	}

	// Member1 bookmarks with auto_request=true.
	addRec := h.do(h.mem1Token, http.MethodPost, "/api/v1/watchlist", `{
		"media_type":"movie",
		"tmdb_id":7701,
		"title":"Future Masterpiece",
		"year":2025,
		"poster_path":"/masterpiece.jpg",
		"auto_request":true
	}`)
	if addRec.Code != http.StatusCreated {
		t.Fatalf("member1 POST watchlist = %d %s", addRec.Code, addRec.Body.String())
	}
	var added WatchlistItem
	if err := json.Unmarshal(addRec.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if !added.AutoRequested || added.RequestStatus != "pending" || added.Playable || added.NewlyPlayable {
		t.Fatalf("expected auto_requested pending non-playable bookmark, got %+v", added)
	}

	// Member2 cannot see Member1's personal watchlist.
	m2ListRec := h.do(h.mem2Token, http.MethodGet, "/api/v1/watchlist", "")
	if m2ListRec.Code != http.StatusOK || strings.TrimSpace(m2ListRec.Body.String()) != "[]" {
		t.Fatalf("member2 watchlist should be empty, got %d %s", m2ListRec.Code, m2ListRec.Body.String())
	}

	// Movie becomes available in library -> first GET /api/v1/watchlist marks newly_playable=true and stamps notified_at.
	var movieID int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 7701, 'Future Masterpiece', 2025, ?, ?) RETURNING id",
			now, now,
		).Scan(&movieID); err != nil {
			return err
		}
		_, err := tx.Exec(
			"INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'available', 'Movies/Future Masterpiece/film.mkv', ?, ?)",
			movieID, now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	list1 := h.do(h.mem1Token, http.MethodGet, "/api/v1/watchlist", "")
	var items1 []WatchlistItem
	if err := json.Unmarshal(list1.Body.Bytes(), &items1); err != nil || len(items1) != 1 {
		t.Fatalf("member1 list1: %v %s", err, list1.Body.String())
	}
	if !items1[0].Playable || items1[0].TitleID != movieID || !items1[0].NewlyPlayable {
		t.Fatalf("expected playable=true newly_playable=true on first list after arrival, got %+v", items1[0])
	}

	// Second GET sees playable=true, newly_playable=false because notified_at was stamped.
	list2 := h.do(h.mem1Token, http.MethodGet, "/api/v1/watchlist", "")
	var items2 []WatchlistItem
	if err := json.Unmarshal(list2.Body.Bytes(), &items2); err != nil || len(items2) != 1 {
		t.Fatalf("member1 list2: %v", err)
	}
	if !items2[0].Playable || items2[0].NewlyPlayable {
		t.Fatalf("expected newly_playable cleared on second list, got %+v", items2[0])
	}

	// Delete bookmark.
	delRec := h.do(h.mem1Token, http.MethodDelete, "/api/v1/watchlist/movie/7701", "")
	if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), `"deleted":true`) {
		t.Fatalf("DELETE watchlist = %d %s", delRec.Code, delRec.Body.String())
	}
	list3 := h.do(h.mem1Token, http.MethodGet, "/api/v1/watchlist", "")
	if strings.TrimSpace(list3.Body.String()) != "[]" {
		t.Fatalf("expected empty watchlist after delete, got %s", list3.Body.String())
	}
}

func TestRecommendationsPersonFilmographyCrossLinkAndKidIsolation(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var ownedID int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, created_at, updated_at) VALUES ('movie', 8801, 'Owned Sci-Fi Epic', 2021, 'https://image.tmdb.org/t/p/w342/epic.jpg', ?, ?) RETURNING id",
			now, now,
		).Scan(&ownedID); err != nil {
			return err
		}
		_, err := tx.Exec(
			"INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'available', 'Movies/Epic/epic.mkv', ?, ?)",
			ownedID, now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Force offline mode before seeding tmdb_cache so person 500 hits cache and person 501 exercises the local offline fallback.
	_ = h.s.meta.SetTMDBKey(ctx, "offline-unit-test-key")

	h.seedTMDBCache("person:500:en-US", "person", metadata.PersonFilmographyResult{
		ID:         500,
		Name:       "Denis Example",
		Department: "Directing",
		Biography:  "Acclaimed filmmaker.",
		Credits: []metadata.MovieSearchHit{
			{TMDBID: 8801, MediaType: "movie", Title: "Owned Sci-Fi Epic", Year: 2021, Reason: "Director"},
			{TMDBID: 8802, MediaType: "movie", Title: "Missing Mystery", Year: 2024, Reason: "Director"},
		},
	})

	if rec := h.do("", http.MethodGet, "/api/v1/discover/person/500", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous person filmography = %d, want 401", rec.Code)
	}
	if rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/discover/person/0", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid person id = %d, want 400", rec.Code)
	}

	rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/discover/person/500", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("member1 person filmography = %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ID             int64                     `json:"id"`
		Name           string                    `json:"name"`
		Credits        []metadata.MovieSearchHit `json:"credits"`
		OwnedKeys      map[string]bool           `json:"owned_keys"`
		InLibraryCount int                       `json:"in_library_count"`
		PlayableCount  int                       `json:"playable_count"`
		MissingCount   int                       `json:"missing_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.InLibraryCount != 1 || body.PlayableCount != 1 || body.MissingCount != 1 || len(body.Credits) != 2 {
		t.Fatalf("unexpected person filmography counts: %+v", body)
	}
	if !body.Credits[0].Playable || body.Credits[0].TitleID != ownedID || body.Credits[1].Playable {
		t.Fatalf("expected owned credit playable with title_id=%d and missing credit non-playable: %+v", ownedID, body.Credits)
	}

	// Kid with empty allowlist sees zero adult credits and empty owned_keys.
	recKid := h.do(h.kidToken, http.MethodGet, "/api/v1/discover/person/500", "")
	if recKid.Code != http.StatusOK || strings.Contains(recKid.Body.String(), "Owned Sci-Fi Epic") {
		t.Fatalf("kid saw non-allowlisted person credits: %d %s", recKid.Code, recKid.Body.String())
	}

	// Also verify offline local credits fallback (person 501 only present in cached title credits + local titles).
	h.seedTMDBCache("credits:movie:8801:en-US", "credits", metadata.TitleCreditsResult{
		Directors: []metadata.CreditPerson{{ID: 501, Name: "Local Cached Director", Role: "Director", Department: "directing"}},
	})
	recFallback := h.do(h.ownerToken, http.MethodGet, "/api/v1/discover/person/501", "")
	if recFallback.Code != http.StatusOK || !strings.Contains(recFallback.Body.String(), "Local Cached Director") || !strings.Contains(recFallback.Body.String(), "Owned Sci-Fi Epic") {
		t.Fatalf("offline credits fallback failed: %d %s", recFallback.Code, recFallback.Body.String())
	}
}

func TestRequestVotingStatusReasonsAndSharedReadyNotices(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	h.s.SetRequestTitleLookup(func(_ context.Context, _ string, tmdbID int64) (string, int, bool, error) {
		switch tmdbID {
		case 9101:
			return "Pending Drama", 2024, true, nil
		case 9102:
			return "Theatrical Blockbuster", 2026, true, nil
		default:
			return "Test Title", 2024, true, nil
		}
	})

	// Member1 creates a request with private notes.
	create1 := h.do(h.mem1Token, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":9101,"title":"Pending Drama","year":2024,"notes":"Private birthday surprise"}`)
	if create1.Code != http.StatusCreated {
		t.Fatalf("create1 = %d %s", create1.Code, create1.Body.String())
	}
	var req1 requests.MediaRequest
	_ = json.Unmarshal(create1.Body.Bytes(), &req1)

	// Anonymous vote rejected.
	if rec := h.do("", http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", req1.ID), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous vote = %d, want 401", rec.Code)
	}
	// Kid blocked from voting on non-allowlisted title.
	if rec := h.do(h.kidToken, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", req1.ID), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("kid vote on unapproved request = %d, want 403", rec.Code)
	}

	// Member2 toggles vote ON -> vote_count=2, OFF -> vote_count=1, ON again -> vote_count=2.
	vOn := h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", req1.ID), "")
	if vOn.Code != http.StatusOK || !strings.Contains(vOn.Body.String(), `"voted":true`) || !strings.Contains(vOn.Body.String(), `"vote_count":2`) {
		t.Fatalf("vote on = %d %s", vOn.Code, vOn.Body.String())
	}
	vOff := h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", req1.ID), "")
	if vOff.Code != http.StatusOK || !strings.Contains(vOff.Body.String(), `"voted":false`) || !strings.Contains(vOff.Body.String(), `"vote_count":1`) {
		t.Fatalf("vote off = %d %s", vOff.Code, vOff.Body.String())
	}
	_ = h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/vote", req1.ID), "")

	// Check GET /api/v1/requests privacy & status_reason:
	// - Owner sees voters=["member_two"], vote_count=2, status_stage="pending_approval", status_reason="Waiting for owner approval".
	ownerListRec := h.do(h.ownerToken, http.MethodGet, "/api/v1/requests", "")
	var ownerReqs []EnrichedMediaRequest
	if err := json.Unmarshal(ownerListRec.Body.Bytes(), &ownerReqs); err != nil || len(ownerReqs) != 1 {
		t.Fatalf("owner GET requests: %v %s", err, ownerListRec.Body.String())
	}
	if ownerReqs[0].VoteCount != 2 || len(ownerReqs[0].Voters) != 1 || ownerReqs[0].Voters[0] != h.member2.Username {
		t.Fatalf("expected owner to see voters=[%s], got %+v", h.member2.Username, ownerReqs[0])
	}
	if ownerReqs[0].StatusStage != "pending_approval" || ownerReqs[0].StatusReason != "Waiting for owner approval" {
		t.Fatalf("unexpected pending status stage/reason: %+v", ownerReqs[0])
	}

	// - Member2 sees their voted request with viewer_voted=true, vote_count=2, Voters OMITTED, and Member1's username/notes REDACTED!
	m2ListRec := h.do(h.mem2Token, http.MethodGet, "/api/v1/requests", "")
	var m2Reqs []EnrichedMediaRequest
	if err := json.Unmarshal(m2ListRec.Body.Bytes(), &m2Reqs); err != nil || len(m2Reqs) != 1 {
		t.Fatalf("member2 GET requests: %v %s", err, m2ListRec.Body.String())
	}
	if !m2Reqs[0].ViewerVoted || m2Reqs[0].VoteCount != 2 || len(m2Reqs[0].Voters) != 0 {
		t.Fatalf("member2 vote view mismatch or leaked voters: %+v", m2Reqs[0])
	}
	if m2Reqs[0].RequestedBy != "" || m2Reqs[0].Notes != "" || strings.Contains(m2ListRec.Body.String(), h.member1.Username) || strings.Contains(m2ListRec.Body.String(), "birthday surprise") {
		t.Fatalf("member2 view leaked requester identity or private notes: %s", m2ListRec.Body.String())
	}

	// Test "unreleased" digital_release_date status_reason on an approved request.
	create2 := h.do(h.mem1Token, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":9102,"title":"Theatrical Blockbuster","year":2026}`)
	var req2 requests.MediaRequest
	_ = json.Unmarshal(create2.Body.Bytes(), &req2)
	if _, err := h.s.requests.ApproveWith(ctx, req2.ID, requests.Options{AutoAddOnApprove: false}); err != nil {
		t.Fatal(err)
	}
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(
			"INSERT INTO titles (media_type, tmdb_id, title, year, digital_release_date, created_at, updated_at) VALUES ('movie', 9102, 'Theatrical Blockbuster', 2026, '2028-02-14', ?, ?)",
			now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m1ListRec := h.do(h.mem1Token, http.MethodGet, "/api/v1/requests", "")
	var m1Reqs []EnrichedMediaRequest
	_ = json.Unmarshal(m1ListRec.Body.Bytes(), &m1Reqs)
	foundUnreleased := false
	for _, rq := range m1Reqs {
		if rq.ID == req2.ID {
			foundUnreleased = true
			if rq.StatusStage != "unreleased" || rq.StatusReason != "In theaters — digital release expected 2028-02-14" {
				t.Fatalf("expected plain-English unreleased reason, got stage=%q reason=%q", rq.StatusStage, rq.StatusReason)
			}
		}
	}
	if !foundUnreleased {
		t.Fatal("expected req2 in member1 request list")
	}

	// Fulfill req1 and add playable library movie -> BOTH member1 (requester) and member2 (voter) receive ReadyNotices!
	var readyTitleID int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 9101, 'Pending Drama', 2024, ?, ?) RETURNING id",
			now, now,
		).Scan(&readyTitleID); err != nil {
			return err
		}
		if _, err := tx.Exec(
			"INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'available', 'Movies/Pending Drama/film.mkv', ?, ?)",
			readyTitleID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE requests SET status = 'fulfilled', updated_at = ? WHERE id = ?", now, req1.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Verify status_stage="ready", status_reason="Ready to Watch", playable=true, title_id=readyTitleID.
	m2ReadyList := h.do(h.mem2Token, http.MethodGet, "/api/v1/requests", "")
	_ = json.Unmarshal(m2ReadyList.Body.Bytes(), &m2Reqs)
	if m2Reqs[0].StatusStage != "ready" || m2Reqs[0].StatusReason != "Ready to Watch" || !m2Reqs[0].Playable || m2Reqs[0].TitleID != readyTitleID {
		t.Fatalf("expected ready playable request, got %+v", m2Reqs[0])
	}

	r1 := h.do(h.mem1Token, http.MethodGet, "/api/v1/requests/ready", "")
	r2 := h.do(h.mem2Token, http.MethodGet, "/api/v1/requests/ready", "")
	if !strings.Contains(r1.Body.String(), "Pending Drama") || !strings.Contains(r2.Body.String(), "Pending Drama") {
		t.Fatalf("expected both requester and voter to see ready notice: r1=%s r2=%s", r1.Body.String(), r2.Body.String())
	}

	// Member2 dismisses their voted notice -> cleared for member2, still visible for member1!
	if dis := h.do(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/ready/dismiss", req1.ID), ""); dis.Code != http.StatusOK {
		t.Fatalf("voter dismiss ready notice = %d %s", dis.Code, dis.Body.String())
	}
	if afterM2 := h.do(h.mem2Token, http.MethodGet, "/api/v1/requests/ready", ""); strings.TrimSpace(afterM2.Body.String()) != "[]" {
		t.Fatalf("expected member2 ready notices empty after dismiss, got %s", afterM2.Body.String())
	}
	if afterM1 := h.do(h.mem1Token, http.MethodGet, "/api/v1/requests/ready", ""); !strings.Contains(afterM1.Body.String(), "Pending Drama") {
		t.Fatalf("voter dismiss must not dismiss original requester's notice: %s", afterM1.Body.String())
	}
	_ = sql.ErrNoRows
}

func TestWatchlistAutoRequestIsClearedWhenRefused(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	h.s.SetRequestTitleLookup(func(_ context.Context, _ string, _ int64) (string, int, bool, error) {
		return "Future Masterpiece", 2031, true, nil
	})
	add := func() WatchlistItem {
		t.Helper()
		rec := h.do(h.mem1Token, http.MethodPost, "/api/v1/watchlist", `{"media_type":"movie","tmdb_id":7701,"title":"Future Masterpiece","year":2031,"auto_request":true}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST watchlist = %d %s", rec.Code, rec.Body.String())
		}
		var item WatchlistItem
		if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	saved := func() WatchlistItem {
		t.Helper()
		var list []WatchlistItem
		rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/watchlist", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
			t.Fatalf("GET watchlist = %d %s (%v)", rec.Code, rec.Body.String(), err)
		}
		return list[0]
	}

	setMemberRequests := func(on string) {
		t.Helper()
		if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'requests_for_members', ?, '')
				ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`, on)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setMemberRequests("false")
	if got := add(); got.AutoRequestNote == "" || got.AutoRequested || got.AutoRequest {
		t.Errorf("refused auto-request answered %+v, want the reason and no tick", got)
	}
	if got := saved(); got.AutoRequest {
		t.Error("the saved entry still promises a request that nobody made")
	}
	setMemberRequests("true")
	if got := add(); !got.AutoRequested || !got.AutoRequest || got.AutoRequestNote != "" {
		t.Errorf("accepted auto-request answered %+v", got)
	}
	if got := saved(); !got.AutoRequest {
		t.Error("an accepted auto-request lost its tick")
	}
}
