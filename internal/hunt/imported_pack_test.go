package hunt

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

// An episode that is still missing after a season pack was imported is not in that pack. The
// automatic search must not download the whole pack again, but may once a file has been lost.
func TestAutomaticSearchSkipsAPackImportedWithoutTheEpisode(t *testing.T) {
	const pack = "Severance.S01.1080p.WEB-DL.HEVC-GRP"
	cases := []struct {
		name    string
		had     string // recorded quality of the missing episodes: set when they once had a file
		offered []string
		want    string
	}{
		{"only the same pack is offered", "", []string{pack}, ""},
		{"another release is offered too", "", []string{pack, "Severance.S01.720p.WEB-DL.x264-OTHER"}, "Severance.S01.720p.WEB-DL.x264-OTHER"},
		{"the files were lost after the import", `{"resolution":"1080p"}`, []string{pack}, pack},
	}
	for _, tc := range cases {
		for _, how := range []string{"scheduled", "season request"} {
			t.Run(tc.name+", "+how, func(t *testing.T) {
				fs := &fakeSearcher{}
				for i, title := range tc.offered {
					fs.results = append(fs.results, indexers.SearchResult{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: title, SizeGB: 9, Link: nzbLink("idx/" + string(rune('a'+i)))})
				}
				dbm, _, tvSvc, dlSvc, h := newTestEnv(t, fs)
				ctx := context.Background()
				addHeldProvider(t, dlSvc, "Severance")
				sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 4})
				if err != nil {
					t.Fatal(err)
				}
				for _, q := range []struct {
					sql  string
					args []any
				}{
					{"UPDATE episodes SET air_date = '2020-01-01' WHERE title_id = ?", []any{sr.ID}},
					{"UPDATE episodes SET status = 'available', file_path = 'TV/' || id || '.mkv', measured_quality = '{\"resolution\":\"1080p\"}' WHERE title_id = ? AND episode_number <= 2", []any{sr.ID}},
					{"UPDATE episodes SET measured_quality = ? WHERE title_id = ? AND episode_number > 2", []any{tc.had, sr.ID}},
					{"INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, ?, 'usenet', 'imported', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')", []any{sr.ID, sr.Episodes[0].ID, pack}},
				} {
					if _, err := dbm.Main.ExecContext(ctx, q.sql, q.args...); err != nil {
						t.Fatal(err)
					}
				}
				var rep AutoHuntReport
				if how == "scheduled" {
					rep, err = h.AutoHunt(ctx, AutoHuntOptions{MaxItems: 1})
				} else {
					rep, err = h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{MaxItems: 10})
				}
				if err != nil {
					t.Fatal(err)
				}
				got, reason := "", ""
				for _, it := range rep.Items {
					if it.Outcome == "grabbed" {
						got = it.Release
					}
					reason = it.Reason
				}
				if got != tc.want {
					t.Fatalf("grabbed %q, want %q (report %+v)", got, tc.want, rep)
				}
				if tc.want == "" && !strings.Contains(reason, "already imported") {
					t.Fatalf("the report should say why nothing was grabbed, got %q", reason)
				}
			})
		}
	}
}
