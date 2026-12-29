package hunt

import (
	"context"
	"database/sql"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestGrabSeasonPackLeavesUnairedEpisodesMissing(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Severance.S01.1080p.WEB-DL.HEVC-GRP", SizeGB: 9.0, Link: nzbLink("idx/pack")},
		},
	}
	_, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	past, future := "2020-01-01", "2199-01-01"
	if _, err := tvSvc.UpdateEpisode(ctx, sr.ID, sr.Episodes[0].ID, tv.EpisodePatch{AirDate: &past}); err != nil {
		t.Fatal(err)
	}
	if _, err := tvSvc.UpdateEpisode(ctx, sr.ID, sr.Episodes[1].ID, tv.EpisodePatch{AirDate: &past}); err != nil {
		t.Fatal(err)
	}
	if _, err := tvSvc.UpdateEpisode(ctx, sr.ID, sr.Episodes[2].ID, tv.EpisodePatch{AirDate: &future}); err != nil {
		t.Fatal(err)
	}
	out, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[0].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	if len(out.Candidates) == 0 {
		t.Fatal("expected the season pack as a candidate")
	}
	if _, err := h.GrabEpisode(ctx, sr.ID, sr.Episodes[0].ID, out.Candidates[0].ID, false); err != nil {
		t.Fatalf("GrabEpisode: %v", err)
	}
	got, err := tvSvc.GetSeries(ctx, sr.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"grabbed", "grabbed", "missing"}
	for i, ep := range got.Episodes {
		if ep.Status != want[i] {
			t.Fatalf("episode %d: status %q, want %q", ep.EpisodeNumber, ep.Status, want[i])
		}
	}
}

// An undated episode of a synced series that has dated episodes has not been announced yet:
// a season pack cannot hold it, so it must stay missing and be hunted once it gets a date.
func TestGrabSeasonPackLeavesUnannouncedEpisodesMissing(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Severance.S01.1080p.WEB-DL.HEVC-GRP", SizeGB: 9.0, Link: nzbLink("idx/pack")},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	past := "2020-01-01"
	for _, ep := range sr.Episodes[:2] {
		if _, err := tvSvc.UpdateEpisode(ctx, sr.ID, ep.ID, tv.EpisodePatch{AirDate: &past}); err != nil {
			t.Fatal(err)
		}
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE titles SET meta_synced_at = '2024-01-01T00:00:00Z' WHERE id = ?", sr.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[0].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	if len(out.Candidates) == 0 {
		t.Fatal("expected the season pack as a candidate")
	}
	if _, err := h.GrabEpisode(ctx, sr.ID, sr.Episodes[0].ID, out.Candidates[0].ID, false); err != nil {
		t.Fatalf("GrabEpisode: %v", err)
	}
	got, err := tvSvc.GetSeries(ctx, sr.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"grabbed", "grabbed", "missing"}
	for i, ep := range got.Episodes {
		if ep.Status != want[i] {
			t.Fatalf("episode %d: status %q, want %q", ep.EpisodeNumber, ep.Status, want[i])
		}
	}
}
