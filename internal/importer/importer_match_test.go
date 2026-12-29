package importer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestResolveTargetAndEpisodesDeterministicCanonicalVsScene(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbm, err := db.Open(filepath.Join(tmp, "main.db"), filepath.Join(tmp, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	tvSvc := tv.NewService(dbm)
	series, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Offset Show", Year: 2024, InitialSeasons: 1, EpsPerSeason: 4,
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	var epIDs [5]int64
	for _, ep := range series.Episodes {
		if ep.SeasonNumber == 1 && ep.EpisodeNumber >= 1 && ep.EpisodeNumber <= 4 {
			epIDs[ep.EpisodeNumber] = ep.ID
		}
	}
	// Shift scene numbering by +1 so canonical S01E(n) collides with scene S01E(n) of the previous row:
	// ep1: canonical S01E01, scene S01E02
	// ep2: canonical S01E02, scene S01E03
	// ep3: canonical S01E03, scene S01E04
	for n := 1; n <= 3; n++ {
		if _, err := dbm.Main.ExecContext(ctx,
			"UPDATE episodes SET scene_season = 1, scene_episode = ? WHERE id = ?",
			n+1, epIDs[n],
		); err != nil {
			t.Fatalf("set scene numbering for ep %d: %v", n, err)
		}
	}

	dlSvc := downloads.NewService(dbm)
	impSvc := New(dbm, dlSvc, nil, Config{}, Options{StableFor: 0})

	// Case 1: Title-level TV download for S01E02 must deterministically prefer canonical S01E02 (ep2)
	// over ep1 (which has lower row ID and scene_episode=2).
	titleID := series.ID
	_, gotTitleEps := impSvc.resolveTargetAndEpisodes(ctx, downloads.DownloadItem{
		TitleID:      &titleID,
		ReleaseTitle: "Offset.Show.S01E02.1080p.WEB-DL",
	}, "Offset.Show.S01E02.1080p.mkv", 500<<20)
	if len(gotTitleEps) != 1 || gotTitleEps[0] != epIDs[2] {
		t.Fatalf("title-level S01E02 resolved to %v, want canonical ep2 [%d] (ep1=%d)", gotTitleEps, epIDs[2], epIDs[1])
	}

	// Case 2: Episode-level multi-episode download targeting ep1 (canonical S01E01, scene S01E02)
	// with a scene-numbered file S01E02E03 must prefer scene numbering and resolve [ep1, ep2]
	// rather than picking canonical ep2/ep3.
	spec, gotSceneEps := impSvc.resolveTargetAndEpisodes(ctx, downloads.DownloadItem{
		EpisodeID:    epIDs[1],
		ReleaseTitle: "Offset.Show.S01E02E03.1080p.WEB-DL",
	}, "Offset.Show.S01E02E03.1080p.mkv", 900<<20)
	if len(gotSceneEps) != 2 || gotSceneEps[0] != epIDs[1] || gotSceneEps[1] != epIDs[2] {
		t.Fatalf("scene multi-ep S01E02E03 for ep1 resolved to %v, want [%d %d]", gotSceneEps, epIDs[1], epIDs[2])
	}
	if spec.Season != 1 || spec.Episode != 1 || spec.EpisodeEnd != 2 {
		t.Fatalf("expected canonical target S01E01-E02, got %+v", spec)
	}
}
