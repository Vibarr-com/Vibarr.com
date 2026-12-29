package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// A downloader that is briefly unable to take any download must not make the next attempt skip
// the best release and settle for a worse one.
func TestDownloaderOutageDoesNotMakeNextHuntSkipBestRelease(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2020.1080p.BluRay.x264-BEST", SizeGB: 8.0, Link: nzbLink("nzb.local/best.nzb")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2020.1080p.HDTV.x264-WORSE", SizeGB: 4.0, Link: nzbLink("nzb.local/worse.nzb")},
		},
	}
	_, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	if _, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Film", Year: 2020}); err != nil {
		t.Fatal(err)
	}
	dry, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 1})
	if err != nil || len(dry.Items) != 1 || dry.Items[0].Outcome != "would_grab" {
		t.Fatalf("dry run: %+v err=%v", dry, err)
	}
	best := dry.Items[0].Release

	addHeldProvider(t, dl, "Provider")
	goodStaging := t.TempDir()
	breakStaging(t, dl)
	down, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 1})
	if err != nil || len(down.Items) != 1 || down.Items[0].Outcome != "push_failed" {
		t.Fatalf("outage run: %+v err=%v", down, err)
	}

	dl.SetNativeStagingDir(goodStaging)
	back, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 1})
	if err != nil || len(back.Items) != 1 {
		t.Fatalf("recovery run: %+v err=%v", back, err)
	}
	if back.Items[0].Outcome != "grabbed" || back.Items[0].Release != best {
		t.Fatalf("after the outage the hunt should grab %q again, got outcome=%s release=%q reason=%q", best, back.Items[0].Outcome, back.Items[0].Release, back.Items[0].Reason)
	}
}

// A release the downloader could not take twice is set aside so the hunt can move on to the next one.
func TestReleaseThatFailsToPushTwiceIsSetAside(t *testing.T) {
	_, _, _, _, h := newTestEnv(t, &fakeSearcher{})
	const release = "Film.2020.1080p.BluRay.x264-BEST"
	h.notePushFailure(release)
	if h.isRecentlyRejected(release) {
		t.Fatal("one failure must not set the release aside")
	}
	h.notePushFailure(release)
	if !h.isRecentlyRejected(release) {
		t.Fatal("two failures must set the release aside")
	}
}
