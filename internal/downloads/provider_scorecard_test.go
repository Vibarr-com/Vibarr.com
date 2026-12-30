package downloads

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestProviderScorecardCountsWhatEachServerDelivered(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "v.part1.bin", Size: 10 * segSize, SegSize: segSize, Seed: 1},
		{Name: "v.vol0+4.par2", Size: 6 * segSize, SegSize: segSize, Seed: 3},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
		if file == 0 && part == 4 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newNativeHarness(t, srv, 2)
	id := h.submit("rel", "Counted.Release", "")
	h.waitCompleted(id, 20*time.Second)

	scores, err := h.svc.ProviderScorecard(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 1 {
		t.Fatalf("expected one provider, got %+v", scores)
	}
	sc := scores[0]
	if sc.ClientID != h.cred.ID || sc.Name != "BuiltIn" || sc.Host != "127.0.0.1" {
		t.Fatalf("unexpected provider: %+v", sc)
	}
	if sc.ArticlesOK < 9 || sc.ArticlesMissing < 1 || sc.BytesDownloaded < 9*segSize || sc.AvgBytesPerSec <= 0 {
		t.Fatalf("counts do not match the job: %+v", sc)
	}
	raw, _ := json.Marshal(scores)
	if strings.Contains(string(raw), "pass") || strings.Contains(string(raw), `"user"`) {
		t.Fatalf("the scorecard must not carry credentials: %s", raw)
	}

	if err := h.svc.DeleteClient(context.Background(), h.cred.ID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	scores, err = h.svc.ProviderScorecard(context.Background())
	if err != nil || len(scores) != 0 {
		t.Fatalf("a removed provider leaves the scorecard: %+v %v", scores, err)
	}
	h.svc.native.providerStats.mu.Lock()
	left := len(h.svc.native.providerStats.byID)
	h.svc.native.providerStats.mu.Unlock()
	if left != 0 {
		t.Fatalf("counters of a removed provider must be dropped, %d left", left)
	}
}
