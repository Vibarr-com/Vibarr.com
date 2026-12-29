package downloads

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestNativeUsenetQueueOrderSurvivesRestart(t *testing.T) {
	const segSize = 4096
	srv := nntptest.New()
	for _, set := range []string{"a", "b", "c"} {
		srv.AddSet(set, []nntptest.File{{Name: set + ".bin", Size: 4 * segSize, SegSize: segSize, Seed: 1}})
	}
	h := newNativeHarness(t, srv, 1)
	h.svc.native.PauseAll(true)
	ids := []string{h.submit("a", "Job.A", ""), h.submit("b", "Job.B", ""), h.submit("c", "Job.C", "")}

	h.svc.native.mu.Lock()
	jobs := append([]*nativeUsenetJob{}, h.svc.native.queue...)
	h.svc.native.mu.Unlock()
	for i, j := range jobs {
		j.mu.Lock()
		j.AddedAt = int64(1000 * (i + 1))
		j.mu.Unlock()
		h.svc.native.persistJob(context.Background(), j, nil)
	}
	if err := h.svc.native.Reorder(ids[2], "top"); err != nil {
		t.Fatalf("Reorder: %v", err)
	}
	extra := h.submit("a", "Job.D", "")

	h.reboot()
	h.svc.native.Restore(t.Context())
	h.svc.native.mu.Lock()
	var got []string
	for _, j := range h.svc.native.queue {
		got = append(got, j.ExternalID)
	}
	h.svc.native.mu.Unlock()
	want := []string{ids[2], ids[0], ids[1], extra}
	if len(got) != len(want) {
		t.Fatalf("restored %d jobs, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue after restart = %v, want %v", got, want)
		}
	}
}

func TestNativeUsenetJobsAddedInTheSameSecondKeepTheirOrderAfterRestart(t *testing.T) {
	const segSize = 4096
	srv := nntptest.New()
	srv.AddSet("a", []nntptest.File{{Name: "a.bin", Size: 4 * segSize, SegSize: segSize, Seed: 1}})
	h := newNativeHarness(t, srv, 1)
	h.svc.native.PauseAll(true)
	var ids []string
	for _, title := range []string{"Job.01", "Job.02", "Job.03", "Job.04", "Job.05", "Job.06", "Job.07", "Job.08"} {
		ids = append(ids, h.submit("a", title, ""))
	}
	h.svc.native.mu.Lock()
	for _, j := range h.svc.native.queue {
		j.mu.Lock()
		j.AddedAt = 5000
		j.mu.Unlock()
	}
	jobs := append([]*nativeUsenetJob{}, h.svc.native.queue...)
	h.svc.native.mu.Unlock()
	for _, j := range jobs {
		h.svc.native.persistJob(context.Background(), j, nil)
	}

	h.reboot()
	h.svc.native.Restore(t.Context())
	h.svc.native.mu.Lock()
	var got []string
	for _, j := range h.svc.native.queue {
		got = append(got, j.ExternalID)
	}
	h.svc.native.mu.Unlock()
	if len(got) != len(ids) {
		t.Fatalf("restored %d jobs, want %d", len(got), len(ids))
	}
	for i := range ids {
		if got[i] != ids[i] {
			t.Fatalf("queue after restart = %v, want %v", got, ids)
		}
	}
}
