package hunt

import (
	"context"
	"database/sql"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestMatchIdentityDailyEpisodes(t *testing.T) {
	tgt := TargetIdentity{
		Kind:    TargetEpisode,
		Title:   "The Daily Show",
		Season:  31,
		Episode: 42,
		AirDate: "2026-12-11",
	}

	if ok, reason := MatchIdentity("The.Daily.Show.2026.12.11.1080p.WEB-DL.H264-GRP", tgt); !ok {
		t.Fatalf("expected matching daily episode to pass, rejected: %s", reason)
	}
	if ok, reason := MatchIdentity("The.Daily.Show.2026-12-11.720p.HDTV.x264-GRP", tgt); !ok {
		t.Fatalf("expected dash-dated daily episode to pass, rejected: %s", reason)
	}
	if ok, _ := MatchIdentity("The.Daily.Show.2026.12.10.1080p.WEB-DL.H264-GRP", tgt); ok {
		t.Fatalf("wrong air date must be rejected")
	}
	if ok, _ := MatchIdentity("Late.Night.2026.12.11.1080p.WEB-DL.H264-GRP", tgt); ok {
		t.Fatalf("wrong show title with same air date must be rejected")
	}

	// Episode without air_date should not falsely accept a daily release.
	noDate := TargetIdentity{Kind: TargetEpisode, Title: "The Daily Show", Season: 31, Episode: 42}
	if ok, _ := MatchIdentity("The.Daily.Show.2026.12.11.1080p.WEB-DL.H264-GRP", noDate); ok {
		t.Fatalf("daily release must not match episode with empty air_date")
	}
}

func TestSearchEpisodeDailyAirDateFallback(t *testing.T) {
	fs := &fakeSearcher{
		byQuery: map[string][]indexers.SearchResult{
			"The Daily Show 2026 12 11": {
				{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Daily.Show.2026.12.10.1080p.WEB-DL.x264-GRP", SizeGB: 0.9, Link: nzbLink("idx/wrong")},
				{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Daily.Show.2026.12.11.1080p.WEB-DL.H265.HEVC-GRP", SizeGB: 1.1, Link: nzbLink("idx/right")},
			},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "The Daily Show",
		Year:           1996,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}
	ep := sr.Episodes[0]
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-11' WHERE id = ?", ep.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	out, err := h.SearchEpisode(ctx, sr.ID, ep.ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode daily fallback: %v", err)
	}
	if out.Accepted != 1 || out.Rejected != 1 || len(out.Candidates) != 2 {
		t.Fatalf("expected 1 accepted + 1 rejected daily candidate, got accepted=%d rejected=%d len=%d", out.Accepted, out.Rejected, len(out.Candidates))
	}
	if out.Candidates[0].ReleaseTitle != "The.Daily.Show.2026.12.11.1080p.WEB-DL.H265.HEVC-GRP" || !out.Candidates[0].Accepted {
		t.Fatalf("unexpected top candidate: %+v", out.Candidates[0])
	}
	if out.Candidates[1].Accepted || out.Candidates[1].RejectReason == "" {
		t.Fatalf("wrong-date candidate should be rejected with reason, got %+v", out.Candidates[1])
	}
}
