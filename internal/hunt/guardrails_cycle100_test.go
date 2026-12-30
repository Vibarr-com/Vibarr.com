package hunt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestAutoHuntGuardrailsCooldownQueueBrakeAndDailyGBCap(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Alpha.Movie.2024.1080p.WEB-DL.H264-GRP", SizeGB: 10.0, Link: nzbLink("nzb.local/dl/alpha.nzb")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Beta.Movie.2024.1080p.WEB-DL.H264-GRP", SizeGB: 10.0, Link: nzbLink("nzb.local/dl/beta.nzb")},
		},
	}
	_, movSvc, _, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()

	// Use today's UTC date at 12:00 so downloads.created_at (time.Now().UTC()) lands in the same UTC day as h.now().
	nowUTC := time.Now().UTC()
	baseNow := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 12, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return baseNow })

	addHeldProvider(t, dlSvc, "Provider")

	// 1. Per-title search cooldown skips recently searched missing movie
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "NoMatch Film", Year: 2024}); err != nil {
		t.Fatalf("AddMovie NoMatch: %v", err)
	}
	rep1, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 3, MinRetryHours: 6})
	if err != nil || rep1.Searched != 1 {
		t.Fatalf("first search should run once, got rep=%+v err=%v", rep1, err)
	}
	// 1 hour later: still inside 6h cooldown -> skipped cleanly!
	h.SetClock(func() time.Time { return baseNow.Add(1 * time.Hour) })
	rep2, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 3, MinRetryHours: 6})
	if err != nil || !rep2.Skipped || !strings.Contains(rep2.SkipReason, "search cooldown") {
		t.Fatalf("expected cooldown skip at +1h, got rep=%+v err=%v", rep2, err)
	}
	// 7 hours later: cooldown expired -> searches again!
	h.SetClock(func() time.Time { return baseNow.Add(7 * time.Hour) })
	rep3, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 3, MinRetryHours: 6})
	if err != nil || rep3.Searched != 1 {
		t.Fatalf("expected search after 6h cooldown expiry, got rep=%+v err=%v", rep3, err)
	}
	h.SetClock(func() time.Time { return nowUTC })

	// 2. Active Queue-Depth Brake stops grabbing once active queue reaches MaxActiveQueue
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Alpha Movie", Year: 2024}); err != nil {
		t.Fatalf("AddMovie Alpha: %v", err)
	}
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Beta Movie", Year: 2024}); err != nil {
		t.Fatalf("AddMovie Beta: %v", err)
	}
	// MaxActiveQueue=1: should grab Alpha (10 GiB) and immediately stop before Beta!
	repQ1, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, MaxActiveQueue: 1})
	if err != nil || repQ1.Grabbed != 1 {
		t.Fatalf("expected MaxActiveQueue=1 to grab 1 and stop, got rep=%+v err=%v", repQ1, err)
	}
	// Next run with MaxActiveQueue=1 skips immediately before touching indexers
	repQ2, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, MaxActiveQueue: 1})
	if err != nil || !repQ2.Skipped || !strings.Contains(repQ2.SkipReason, "active download queue limit") {
		t.Fatalf("expected queue brake skip, got rep=%+v err=%v", repQ2, err)
	}

	// 3. Daily Download GB Cap pauses grabbing once today's grabbed bytes hit cap (Alpha was 10 GiB)
	repCap, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, MaxActiveQueue: 10, DailyDownloadGB: 10})
	if err != nil || !repCap.Skipped || !strings.Contains(repCap.SkipReason, "daily download cap reached") {
		t.Fatalf("expected daily download cap skip at 10/10 GB, got rep=%+v err=%v", repCap, err)
	}
}
