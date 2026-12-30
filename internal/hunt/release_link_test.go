package hunt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestAutoHuntSkipsReleaseWithoutUsableLink(t *testing.T) {
	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="ok"><segments><segment bytes="10" number="1">id@host</segment></segments></file></nzb>`)
	}))
	defer idxSrv.Close()

	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Arrival.2016.1080p.WEB-DL.PROPER.H265.HEVC-NOLINK", SizeGB: 4.5, Link: ""},
			{IndexerID: 2, IndexerName: "IdxB", Protocol: "newznab", Title: "Arrival.2016.1080p.WEB-DL.H265.HEVC-GOOD", SizeGB: 4.5, Link: idxSrv.URL + "/good.nzb"},
		},
	}
	_, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")
	if _, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Arrival", Year: 2016,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 3})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Grabbed != 1 || len(rep.Items) != 1 || rep.Items[0].Release != "Arrival.2016.1080p.WEB-DL.H265.HEVC-GOOD" {
		t.Fatalf("want the release with a usable link grabbed, got %+v", rep)
	}
}
