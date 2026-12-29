package downloads

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// Switching a provider off stops new downloads going to it. Downloads it already has must stay
// visible, controllable and importable, or a finished movie waits unseen until it is switched on.
func TestSwitchedOffProviderKeepsItsDownloadsVisibleAndImportable(t *testing.T) {
	srv := nntptest.New()
	srv.BodyDelay = 40 * time.Millisecond
	srv.AddSet("held", []nntptest.File{{Name: "Charade.1963.mkv", Size: 3 << 20, SegSize: 64 << 10, Seed: 7}})
	h := newNativeHarness(t, srv, 2)
	ctx := context.Background()

	extID := h.submit("held", "Charade.1963.1080p.BluRay", "")
	off := false
	if _, err := h.svc.PatchClient(ctx, h.cred.ID, PatchClientInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}

	items, errs := h.svc.PollLiveQueues(ctx)
	seen := false
	for _, it := range items {
		if it.ExternalID == extID {
			seen = true
		}
	}
	if !seen || len(errs) != 0 {
		t.Fatalf("running download of a switched-off provider is missing from the queue: items=%+v errs=%v", items, errs)
	}
	if _, err := h.svc.ControlItem(ctx, ControlItemInput{ClientID: h.cred.ID, ExternalID: extID, Action: "pause"}); err != nil {
		t.Fatalf("pause on a switched-off provider: %v", err)
	}
	if _, err := h.svc.ControlItem(ctx, ControlItemInput{ClientID: h.cred.ID, ExternalID: extID, Action: "resume"}); err != nil {
		t.Fatalf("resume on a switched-off provider: %v", err)
	}

	on := true
	if _, err := h.svc.PatchClient(ctx, h.cred.ID, PatchClientInput{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.ControlItem(ctx, ControlItemInput{ClientID: h.cred.ID, ExternalID: extID, Action: "resume"}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	h.waitCompleted(extID, 60*time.Second)
	if _, err := h.svc.PatchClient(ctx, h.cred.ID, PatchClientInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	done, _ := h.svc.PollCompleted(ctx)
	found := false
	for _, c := range done {
		if c.ExternalID == extID {
			found = true
		}
	}
	if !found {
		t.Fatalf("finished download of a switched-off provider is not offered for import: %+v", done)
	}
	if _, err := h.svc.ControlItem(ctx, ControlItemInput{ClientID: h.cred.ID, ExternalID: extID, Action: "remove", DeleteFiles: true}); err != nil {
		t.Fatalf("removing a download of a switched-off provider by hand: %v", err)
	}
}
