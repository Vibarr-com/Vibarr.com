package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestPlayerLibraryEnrichesMetadataVariantsSamplesAndHidesMediaDirForMembers(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()

	mediaDir := filepath.Join(t.TempDir(), "media")
	movieDir := filepath.Join(mediaDir, "Movies", "Ex Machina (2014)")
	tvDir := filepath.Join(mediaDir, "TV", "Severance", "Season 01")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origMovie := filepath.Join(movieDir, "Ex Machina (2014) - [1080p].mkv")
	optMovie := filepath.Join(movieDir, "Ex Machina (2014) - [1080p] [Optimized].mp4")
	sampleMovie := filepath.Join(movieDir, "Ex Machina (2014) - [1080p] [Test Sample].mp4")
	epFile := filepath.Join(tvDir, "Severance - S01E01.mkv")
	for _, p := range []string{origMovie, optMovie, sampleMovie, epFile} {
		if err := os.WriteFile(p, []byte("video-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		now := "2026-12-16T00:00:00Z"
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?) ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
			`"`+filepath.ToSlash(mediaDir)+`"`, now,
		); err != nil {
			return err
		}
		var mID, tvID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, overview, monitored, created_at, updated_at) VALUES ('movie', 264660, 'Ex Machina', 2014, 'https://image.tmdb.org/t/p/w342/ex.jpg', 'AI thriller', 1, ?, ?) RETURNING id",
			now, now,
		).Scan(&mID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p Direct-Play', '1080p-direct', 'Standard', 'available', ?, ?, ?)",
			mID, "Movies/Ex Machina (2014)/Ex Machina (2014) - [1080p].mkv", now, now,
		); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, overview, monitored, created_at, updated_at) VALUES ('tv', 95396, 'Severance', 2022, 'https://image.tmdb.org/t/p/w342/sev.jpg', 'Office thriller', 1, ?, ?) RETURNING id",
			now, now,
		).Scan(&tvID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'Good News About Hell', 'available', ?, ?, ?)",
			tvID, "TV/Severance/Season 01/Severance - S01E01.mkv", now, now,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	getLib := func(ck *http.Cookie) (string, []player.MediaFile) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/player/library", nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/player/library status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			MediaDir string             `json:"media_dir"`
			Files    []player.MediaFile `json:"files"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.MediaDir, out.Files
	}

	ownerDir, files := getLib(ownerCookie)
	if ownerDir == "" {
		t.Fatal("expected owner to receive media_dir")
	}
	if len(files) != 4 {
		t.Fatalf("expected 4 files, got %d", len(files))
	}

	byRel := map[string]player.MediaFile{}
	for _, f := range files {
		byRel[f.RelPath] = f
	}
	fOrig := byRel["Movies/Ex Machina (2014)/Ex Machina (2014) - [1080p].mkv"]
	if fOrig.Title != "Ex Machina" || fOrig.Year != 2014 || fOrig.MediaType != "movie" || fOrig.PosterURL == "" || fOrig.IsSample {
		t.Fatalf("original movie file not enriched: %+v", fOrig)
	}
	fOpt := byRel["Movies/Ex Machina (2014)/Ex Machina (2014) - [1080p] [Optimized].mp4"]
	if fOpt.Title != "Ex Machina" || fOpt.PosterURL == "" || fOpt.Variant != "Optimized" || fOpt.IsSample {
		t.Fatalf("optimized sibling movie not enriched: %+v", fOpt)
	}
	fSample := byRel["Movies/Ex Machina (2014)/Ex Machina (2014) - [1080p] [Test Sample].mp4"]
	if !fSample.IsSample || fSample.Title != "Ex Machina" {
		t.Fatalf("test sample not flagged: %+v", fSample)
	}
	fEp := byRel["TV/Severance/Season 01/Severance - S01E01.mkv"]
	if fEp.MediaType != "tv" || fEp.Title != "Severance" || fEp.Season != 1 || fEp.Episode != 1 || fEp.EpisodeName != "Good News About Hell" || fEp.PosterURL == "" {
		t.Fatalf("tv episode not enriched: %+v", fEp)
	}

	memberDir, _ := getLib(memberCookie)
	if memberDir != "" {
		t.Fatalf("expected member media_dir to be hidden, got %q", memberDir)
	}
}
