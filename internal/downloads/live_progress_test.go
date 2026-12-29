package downloads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestDownloadRowFollowsTheBuiltInJobWhileItDownloads(t *testing.T) {
	const segSize = 64 << 10
	srv := nntptest.New()
	srv.BodyDelay = 40 * time.Millisecond
	srv.AddSet("film", []nntptest.File{{Name: "Film.2026.1080p.mkv", Size: 200 * segSize, SegSize: segSize, Seed: 5}})
	h := newNativeHarness(t, srv, 2)
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(srv.NZB("film", "")) }))
	defer nzbSrv.Close()

	ctx := context.Background()
	item, disp, err := h.svc.Grab(ctx, GrabInput{ReleaseTitle: "Film.2026.1080p.WEB-DL-GRP", Link: nzbSrv.URL + "/film.nzb", Protocol: "usenet"})
	if err != nil || !disp.Dispatched {
		t.Fatalf("grab: %v %+v", err, disp)
	}
	h.waitQueue(disp.ExternalID, 5*time.Second, "some progress", func(q *LiveQueueItem) bool { return q.ProgressPct >= 5 })

	active, err := h.svc.ListActiveDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.svc.SyncLiveProgress(ctx, active, h.svc.SharedLiveView(ctx))
	got, err := h.svc.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "downloading" || got.ProgressPct <= 0 {
		t.Fatalf("while the job downloads the row shows state=%q progress=%v", got.State, got.ProgressPct)
	}

	// Paused, the row still says downloading: the job has started and kept its progress.
	if err := h.svc.native.PauseJob(disp.ExternalID, true); err != nil {
		t.Fatal(err)
	}
	active, _ = h.svc.ListActiveDownloads(ctx)
	h.svc.SyncLiveProgress(ctx, active, h.svc.SharedLiveView(ctx))
	if got, _ = h.svc.GetDownload(ctx, item.ID); got.State != "downloading" {
		t.Fatalf("paused job: state=%q", got.State)
	}
}
