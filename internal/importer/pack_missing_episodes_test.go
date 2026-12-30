package importer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

// Every aired episode is marked as grabbed with a season pack. Those the pack did not hold must be
// wanted again after the import, or nothing ever looks for them.
func TestPackImportReleasesEpisodesItDidNotHold(t *testing.T) {
	const release = "Severance.S01.1080p.WEB-DL-GRP"
	cases := []struct {
		name         string
		videos       []int
		underEpisode bool // the download is stored under episode 1, as automatic searches do
	}{
		{"pack found through an episode", []int{1, 2}, true},
		{"pack stored for the show", []int{1, 2}, false},
		{"pack with a single video", []int{1}, true},
		{"show download with a single video", []int{1}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newImportEnv(t)
			ctx := context.Background()
			sr, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 2, EpsPerSeason: 4})
			if err != nil {
				t.Fatal(err)
			}
			target := downloads.DownloadTarget{TitleID: &sr.ID}
			if tc.underEpisode {
				target.EpisodeID = sr.Episodes[0].ID
			}
			d, err := e.dl.CreateDownloadForTarget(ctx, target, release, "usenet")
			if err != nil {
				t.Fatal(err)
			}
			other, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &sr.ID, EpisodeID: sr.Episodes[3].ID}, "Severance.S01E04.1080p.WEB-DL-GRP", "usenet")
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				"UPDATE episodes SET status = 'grabbed' WHERE season_number = 1",
				`UPDATE episodes SET measured_quality = '{"resolution":"720p"}', file_size_bytes = 7 WHERE season_number = 1 AND episode_number = 3`,
			} {
				if _, err := e.dbm.Main.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(e.stage, release)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, n := range tc.videos {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("Severance.S01E%02d.1080p.WEB-DL-GRP.mkv", n)), make([]byte, 4096+n), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if res, err := e.imp.ImportOne(ctx, d.ID, dir); err != nil || res.Status != "imported" {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			want := map[int]string{1: "available", 2: "missing", 3: "missing", 4: "grabbed"} // 4 has its own download
			for _, n := range tc.videos {
				want[n] = "available"
			}
			for n, status := range want {
				var got, quality string
				if err := e.dbm.Main.QueryRowContext(ctx, "SELECT status, measured_quality FROM episodes WHERE title_id = ? AND season_number = 1 AND episode_number = ?", sr.ID, n).Scan(&got, &quality); err != nil {
					t.Fatal(err)
				}
				if got != status {
					t.Errorf("episode %d is %q (download %d still runs), want %q", n, got, other.ID, status)
				}
				if status == "missing" && quality != "" {
					t.Errorf("episode %d still describes a file it does not have: %s", n, quality)
				}
			}
		})
	}
}
