package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedShuffleLibrary(t *testing.T, h *localFeaturesHarness) (sitcomID, kidMovieID int64) {
	t.Helper()
	ctx := context.Background()
	mediaDir := t.TempDir()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	if err := h.s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("configure media_dir: %v", err)
	}
	if h.s.library != nil {
		_ = h.s.library.EnsureSeeded(ctx)
	}

	writeVideo := func(rel string) {
		t.Helper()
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fake-video-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Multi-episode comedy sitcom (3 episodes, <35m default sitcom duration)
	epPaths := []string{
		"TV/Workplace Laughs/Season 01/Workplace.Laughs.S01E01.mkv",
		"TV/Workplace Laughs/Season 01/Workplace.Laughs.S01E02.mkv",
		"TV/Workplace Laughs/Season 01/Workplace.Laughs.S01E03.mkv",
	}
	for _, p := range epPaths {
		writeVideo(p)
	}

	// 2. Action thriller movie
	actionRel := "Movies/Spy Chase (2024)/Spy.Chase.2024.mkv"
	writeVideo(actionRel)

	// 3. Sci-Fi & Fantasy movie (already completed by member1)
	scifiRel := "Movies/Starship Odyssey (2023)/Starship.Odyssey.2023.mkv"
	writeVideo(scifiRel)

	// 4. Crime drama movie
	dramaRel := "Movies/Courtroom Detective (2022)/Courtroom.Detective.2022.mkv"
	writeVideo(dramaRel)

	// 5. Family animated movie (will be allowlisted for kid)
	familyRel := "Movies/Magical Cartoon Friends (2021)/Magical.Cartoon.Friends.2021.mkv"
	writeVideo(familyRel)

	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			`INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, created_at, updated_at)
			 VALUES ('tv', 6101, 'Workplace Laughs', 2022, 'A hilarious workplace sitcom full of comedy and pranks.', 'https://image.tmdb.org/t/p/w342/sitcom.jpg', ?, ?) RETURNING id`,
			now, now,
		).Scan(&sitcomID); err != nil {
			return err
		}
		for i, p := range epPaths {
			if _, err := tx.Exec(
				`INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at)
				 VALUES (?, 1, ?, ?, 'available', ?, ?, ?)`,
				sitcomID, i+1, fmt.Sprintf("Episode %d", i+1), p, now, now,
			); err != nil {
				return err
			}
		}

		addMovie := func(tmdbID int64, title string, year int, overview, rel string) (int64, error) {
			var mid int64
			if err := tx.QueryRow(
				`INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, created_at, updated_at)
				 VALUES ('movie', ?, ?, ?, ?, 'https://image.tmdb.org/t/p/w342/poster.jpg', ?, ?) RETURNING id`,
				tmdbID, title, year, overview, now, now,
			).Scan(&mid); err != nil {
				return 0, err
			}
			_, err := tx.Exec(
				`INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at)
				 VALUES (?, 'Primary', 'available', ?, ?, ?)`,
				mid, rel, now, now,
			)
			return mid, err
		}

		if _, err := addMovie(6102, "Spy Chase", 2024, "An explosive spy thriller heist mission.", actionRel); err != nil {
			return err
		}
		scifiID, err := addMovie(6103, "Starship Odyssey", 2023, "A science fiction journey across an alien galaxy.", scifiRel)
		if err != nil {
			return err
		}
		if _, err := addMovie(6104, "Courtroom Detective", 2022, "A gripping crime murder investigation drama.", dramaRel); err != nil {
			return err
		}
		kidMovieID, err = addMovie(6105, "Magical Cartoon Friends", 2021, "An animated family adventure about friendship.", familyRel)
		if err != nil {
			return err
		}

		// Mark Starship Odyssey completed for member1 with explicit 115-minute duration.
		_, err = tx.Exec(
			`INSERT INTO watch_progress (user_id, root_id, rel_path, title_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
			 VALUES (?, '', ?, ?, 'movie', 6103, 6900, 6900, 1, ?)`,
			h.member1.ID, scifiRel, scifiID, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return sitcomID, kidMovieID
}

func TestShuffleTVChannelsScheduleDeterminismAndKidAllowlist(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()

	// Anonymous rejected.
	if rec := h.do("", http.MethodGet, "/api/v1/player/shuffle-tv", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET shuffle-tv = %d, want 401", rec.Code)
	}

	// Empty library omits all empty channels cleanly.
	emptyRec := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/shuffle-tv", "")
	if emptyRec.Code != http.StatusOK || !strings.Contains(emptyRec.Body.String(), `"channels":[]`) {
		t.Fatalf("empty library shuffle-tv = %d %s", emptyRec.Code, emptyRec.Body.String())
	}

	sitcomID, kidMovieID := seedShuffleLibrary(t, h)

	rec1 := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/shuffle-tv?seed=20261228", "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("member1 shuffle-tv = %d %s", rec1.Code, rec1.Body.String())
	}
	var body1 struct {
		Channels []ShuffleTVChannel `json:"channels"`
		SeedMode string             `json:"seed_mode"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &body1); err != nil {
		t.Fatal(err)
	}
	if body1.SeedMode != "custom" {
		t.Fatalf("expected seed_mode=custom, got %q", body1.SeedMode)
	}

	byID := map[string]ShuffleTVChannel{}
	for _, ch := range body1.Channels {
		byID[ch.ID] = ch
		if ch.NowPlaying.RelPath == "" || ch.NowPlaying.DurationSec <= 0 {
			t.Fatalf("channel %s has invalid now_playing: %+v", ch.ID, ch.NowPlaying)
		}
		if ch.NowPlaying.LiveOffsetSec < 0 || ch.NowPlaying.LiveOffsetSec >= ch.NowPlaying.DurationSec {
			t.Fatalf("channel %s live_offset_sec %d out of range [0, %d)", ch.ID, ch.NowPlaying.LiveOffsetSec, ch.NowPlaying.DurationSec)
		}
		if len(ch.UpNext) == 0 || len(ch.UpNext) > 12 {
			t.Fatalf("channel %s up_next count = %d, want 1..12", ch.ID, len(ch.UpNext))
		}
		var prevStart int64
		for _, un := range ch.UpNext {
			if un.StartsInSec <= prevStart {
				t.Fatalf("channel %s up_next starts_in_sec not strictly increasing: %+v", ch.ID, ch.UpNext)
			}
			prevStart = un.StartsInSec
		}
	}

	wantChannels := []string{
		"mix-all", "tv-mix", "comedy", "action", "scifi", "drama", "family", "movies", "unwatched", "short",
		fmt.Sprintf("show-%d", sitcomID),
	}
	for _, want := range wantChannels {
		if _, ok := byID[want]; !ok {
			t.Fatalf("expected channel %q present, got channels %v", want, byID)
		}
	}

	// Verify unwatched channel excludes Starship Odyssey (completed by member1).
	for _, prog := range append([]ShuffleTVProgram{byID["unwatched"].NowPlaying}, byID["unwatched"].UpNext...) {
		if prog.Title == "Starship Odyssey" {
			t.Fatalf("completed movie Starship Odyssey leaked into unwatched channel: %+v", prog)
		}
	}

	// Verify deterministic lineup for same seed.
	rec2 := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/shuffle-tv?seed=20261228", "")
	var body2 struct {
		Channels []ShuffleTVChannel `json:"channels"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &body2)
	if len(body2.Channels) != len(body1.Channels) || body2.Channels[0].NowPlaying.RelPath != body1.Channels[0].NowPlaying.RelPath {
		t.Fatalf("expected deterministic schedule for identical seed")
	}

	// CRITICAL Kid Isolation:
	// 1. Kid with empty allowlist sees ZERO channels.
	kidEmpty := h.do(h.kidToken, http.MethodGet, "/api/v1/player/shuffle-tv", "")
	if kidEmpty.Code != http.StatusOK || !strings.Contains(kidEmpty.Body.String(), `"channels":[]`) {
		t.Fatalf("kid with empty allowlist must see 0 channels, got %d %s", kidEmpty.Code, kidEmpty.Body.String())
	}

	// 2. Allowlist ONLY Magical Cartoon Friends (movie:6105) for kid -> kid ONLY ever sees that 1 title!
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "movie", 6105, "Magical Cartoon Friends", 2021, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	kidAllowedRec := h.do(h.kidToken, http.MethodGet, "/api/v1/player/shuffle-tv", "")
	if kidAllowedRec.Code != http.StatusOK {
		t.Fatalf("kid shuffle-tv = %d %s", kidAllowedRec.Code, kidAllowedRec.Body.String())
	}
	for _, forbidden := range []string{"Spy Chase", "Starship Odyssey", "Courtroom Detective", "Workplace Laughs"} {
		if strings.Contains(kidAllowedRec.Body.String(), forbidden) {
			t.Fatalf("kid shuffle-tv leaked non-allowlisted title %q: %s", forbidden, kidAllowedRec.Body.String())
		}
	}
	var kidShuffle struct {
		Channels []ShuffleTVChannel `json:"channels"`
	}
	_ = json.Unmarshal(kidAllowedRec.Body.Bytes(), &kidShuffle)
	if len(kidShuffle.Channels) == 0 || kidShuffle.Channels[0].NowPlaying.TitleID != kidMovieID {
		t.Fatalf("expected kid shuffle-tv to schedule allowlisted movie %d, got %+v", kidMovieID, kidShuffle.Channels)
	}
	_ = sql.ErrNoRows
}

func TestPickTonightFiltersScoringAndKidAllowlist(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	ctx := context.Background()
	_, kidMovieID := seedShuffleLibrary(t, h)

	if rec := h.do("", http.MethodGet, "/api/v1/player/pick-tonight", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous pick-tonight = %d, want 401", rec.Code)
	}
	if rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/pick-tonight?mood=invalid", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid mood = %d, want 400", rec.Code)
	}
	if rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/pick-tonight?media_type=book", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid media_type = %d, want 400", rec.Code)
	}

	// Filter: quick watch <= 35m -> should only match Workplace Laughs (collapsed from 3 eps into 1 next-episode pick, S01E01!).
	shortRec := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/pick-tonight?mood=comedy&max_minutes=35&seed=42", "")
	if shortRec.Code != http.StatusOK {
		t.Fatalf("short comedy pick = %d %s", shortRec.Code, shortRec.Body.String())
	}
	var shortBody struct {
		Picks         []PickTonightItem `json:"picks"`
		TotalMatching int               `json:"total_matching"`
	}
	if err := json.Unmarshal(shortRec.Body.Bytes(), &shortBody); err != nil {
		t.Fatal(err)
	}
	if shortBody.TotalMatching != 1 || len(shortBody.Picks) != 1 || shortBody.Picks[0].Title != "Workplace Laughs" || shortBody.Picks[0].SeasonNumber != 1 || shortBody.Picks[0].EpisodeNumber != 1 {
		t.Fatalf("expected collapsed S01E01 pick for Workplace Laughs, got %+v", shortBody)
	}

	// Filter: unwatched=1 & mood=scifi -> Starship Odyssey is completed by member1 so 0 matches for member1, 1 match for member2!
	m1Sci := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/pick-tonight?mood=scifi&unwatched=1&seed=7", "")
	if !strings.Contains(m1Sci.Body.String(), `"total_matching":0`) {
		t.Fatalf("expected 0 unwatched scifi for member1, got %s", m1Sci.Body.String())
	}
	m2Sci := h.do(h.mem2Token, http.MethodGet, "/api/v1/player/pick-tonight?mood=scifi&unwatched=1&seed=7", "")
	if !strings.Contains(m2Sci.Body.String(), "Starship Odyssey") {
		t.Fatalf("expected Starship Odyssey for member2 unwatched scifi, got %s", m2Sci.Body.String())
	}

	// Broad query caps picks at 3 out of 5 distinct titles.
	allRec := h.do(h.mem2Token, http.MethodGet, "/api/v1/player/pick-tonight?seed=99", "")
	var allBody struct {
		Picks         []PickTonightItem `json:"picks"`
		TotalMatching int               `json:"total_matching"`
	}
	_ = json.Unmarshal(allRec.Body.Bytes(), &allBody)
	if allBody.TotalMatching != 5 || len(allBody.Picks) != 3 {
		t.Fatalf("expected total_matching=5 and 3 picks, got %+v", allBody)
	}

	// Kid isolation on Pick Tonight: empty allowlist -> 0 picks; allowlisted movie -> only that movie.
	kidEmpty := h.do(h.kidToken, http.MethodGet, "/api/v1/player/pick-tonight", "")
	if !strings.Contains(kidEmpty.Body.String(), `"total_matching":0`) {
		t.Fatalf("kid empty allowlist pick-tonight = %s", kidEmpty.Body.String())
	}
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "movie", 6105, "Magical Cartoon Friends", 2021, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	kidPick := h.do(h.kidToken, http.MethodGet, "/api/v1/player/pick-tonight", "")
	var kidBody struct {
		Picks         []PickTonightItem `json:"picks"`
		TotalMatching int               `json:"total_matching"`
	}
	_ = json.Unmarshal(kidPick.Body.Bytes(), &kidBody)
	if kidBody.TotalMatching != 1 || len(kidBody.Picks) != 1 || kidBody.Picks[0].TitleID != kidMovieID {
		t.Fatalf("expected kid pick-tonight restricted to allowlisted movie %d, got %+v", kidMovieID, kidBody)
	}
}
