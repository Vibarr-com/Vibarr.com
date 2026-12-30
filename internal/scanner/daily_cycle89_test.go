package scanner

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestParseFilenameDailyEpisodesAndDateValidation(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		wantKind    Kind
		wantTitle   string
		wantAirDate string
		wantSeason  int
		wantEpisode int
	}{
		{
			name:        "dot separated daily show",
			path:        "The.Daily.Show.2026.12.11.1080p.WEB-DL.H264-GRP.mkv",
			wantKind:    KindEpisode,
			wantTitle:   "The Daily Show",
			wantAirDate: "2026-12-11",
		},
		{
			name:        "dash separated daily show",
			path:        "Jeopardy.2026-12-11.720p.HDTV.x264-GRP.mkv",
			wantKind:    KindEpisode,
			wantTitle:   "Jeopardy",
			wantAirDate: "2026-12-11",
		},
		{
			name:        "underscore separated daily show",
			path:        "Last_Week_Tonight_2026_12_06_1080p_AMZN_WEB-DL.mkv",
			wantKind:    KindEpisode,
			wantTitle:   "Last Week Tonight",
			wantAirDate: "2026-12-06",
		},
		{
			name:        "folder fallback for bare date file",
			path:        "TV/The Daily Show/2026-12-11.mkv",
			wantKind:    KindEpisode,
			wantTitle:   "The Daily Show",
			wantAirDate: "2026-12-11",
		},
		{
			name:        "sxe takes precedence over date",
			path:        "Show.S03E04.2026.12.11.1080p.WEB-DL.mkv",
			wantKind:    KindEpisode,
			wantTitle:   "Show",
			wantSeason:  3,
			wantEpisode: 4,
		},
		{
			name:      "invalid calendar date does not parse as daily episode",
			path:      "Weird.Movie.2026.02.31.1080p.WEB-DL.mkv",
			wantKind:  KindMovie,
			wantTitle: "Weird Movie",
		},
		{
			name:      "regular movie with year stays movie",
			path:      "Dune.2021.2160p.BluRay.Remux.mkv",
			wantKind:  KindMovie,
			wantTitle: "Dune",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseFilename(tc.path, 1<<30)
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q (parsed=%+v)", got.Kind, tc.wantKind, got)
			}
			if got.Title != tc.wantTitle {
				t.Fatalf("Title = %q, want %q (parsed=%+v)", got.Title, tc.wantTitle, got)
			}
			if got.AirDate != tc.wantAirDate {
				t.Fatalf("AirDate = %q, want %q (parsed=%+v)", got.AirDate, tc.wantAirDate, got)
			}
			if got.Season != tc.wantSeason || got.Episode != tc.wantEpisode {
				t.Fatalf("S%02dE%02d, want S%02dE%02d", got.Season, got.Episode, tc.wantSeason, tc.wantEpisode)
			}
		})
	}
}

func TestImportLocalMatchesDailyEpisodeByAirDate(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	rel := "TV/The Daily Show/The.Daily.Show.2026.12.11.1080p.WEB-DL.mkv"
	full := filepath.Join(mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	var titleID, epID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at)
			 VALUES ('tv', 'The Daily Show', 0, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&titleID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, created_at, updated_at)
			 VALUES (?, 31, 42, 'Dec 11 Episode', '2026-12-11', 'missing', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
			titleID,
		).Scan(&epID)
	}); err != nil {
		t.Fatal(err)
	}

	res, err := Import(ctx, dbm, nil, mediaDir, []ImportItem{{RelPath: rel}})
	if err != nil {
		t.Fatalf("ImportLocal: %v", err)
	}
	if res.Imported != 1 {
		t.Fatalf("expected Imported=1, got %+v", res)
	}
	var gotPath, gotStatus string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT status, file_path FROM episodes WHERE id = ?", epID).Scan(&gotStatus, &gotPath); err != nil {
		t.Fatal(err)
	}
	if gotStatus != "available" || gotPath != rel {
		t.Fatalf("expected S31E42 updated to available with %q, got status=%q path=%q", rel, gotStatus, gotPath)
	}
}
