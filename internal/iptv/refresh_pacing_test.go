package iptv

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const pacingPlaylist = "#EXTM3U\n#EXTINF:-1 tvg-id=\"a\",Alpha\nhttp://tv.example/a.ts\n#EXTINF:-1 tvg-id=\"b\",Bravo\nhttp://tv.example/b.ts\n"

func channelStamps(t *testing.T, svc *Service) map[string]string {
	t.Helper()
	chans, err := svc.ListChannels(context.Background(), ChannelFilter{})
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	out := map[string]string{}
	for _, c := range chans {
		out[c.Name] = c.UpdatedAt
	}
	return out
}

// A refresh that finds the playlist unchanged must not rewrite the channel rows: with HTTP validators
// the body is not even downloaded, without them the content hash settles it.
func TestSyncPlaylistSkipsRewriteWhenSourceUnchanged(t *testing.T) {
	for _, validators := range []bool{true, false} {
		ctx := context.Background()
		svc, _ := newTestService(t)
		now := testNow
		svc.Now = func() time.Time { return now }
		var body atomic.Value
		body.Store(pacingPlaylist)
		var full, notModified atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur := body.Load().(string)
			if validators {
				etag := fmt.Sprintf(`"len-%d"`, len(cur))
				w.Header().Set("ETag", etag)
				if r.Header.Get("If-None-Match") == etag {
					notModified.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			full.Add(1)
			_, _ = io.WriteString(w, cur)
		}))
		pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
		if err != nil {
			t.Fatalf("CreatePlaylist: %v", err)
		}
		first, err := svc.SyncPlaylist(ctx, pl.ID)
		if err != nil || first.Unchanged || first.Added != 2 {
			t.Fatalf("validators=%v first sync: %+v %v", validators, first, err)
		}
		before := channelStamps(t, svc)

		now = now.Add(6 * time.Hour)
		second, err := svc.SyncPlaylist(ctx, pl.ID)
		if err != nil || !second.Unchanged || second.Count != 2 {
			t.Fatalf("validators=%v unchanged refresh: %+v %v", validators, second, err)
		}
		if after := channelStamps(t, svc); after["Alpha"] != before["Alpha"] || len(after) != 2 {
			t.Fatalf("validators=%v unchanged refresh rewrote channels: %v -> %v", validators, before, after)
		}
		if got, _ := svc.GetPlaylist(ctx, pl.ID); got.LastSyncedAt != nowStamp(now) || got.ChannelCount != 2 {
			t.Fatalf("validators=%v unchanged refresh must still count as synced: %+v", validators, got)
		}
		if validators && (notModified.Load() != 1 || full.Load() != 1) {
			t.Fatalf("expected one full download and one 304, got full=%d 304=%d", full.Load(), notModified.Load())
		}

		// A real change is still applied.
		body.Store(pacingPlaylist + "#EXTINF:-1 tvg-id=\"c\",Charlie\nhttp://tv.example/c.ts\n")
		third, err := svc.SyncPlaylist(ctx, pl.ID)
		if err != nil || third.Unchanged || third.Added != 1 || third.Count != 3 {
			t.Fatalf("validators=%v changed refresh: %+v %v", validators, third, err)
		}
		up.Close()
	}
}

// Auto-refresh must space out consecutive downloads and retry a failing source less and less often.
func TestSyncDuePausesBetweenSourcesAndBacksOffOnFailure(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	now := testNow
	svc.Now = func() time.Time { return now }
	svc.RefreshGap = 120 * time.Millisecond

	var mu sync.Mutex
	var okHits []time.Time
	var failHits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/broken.m3u" {
			failHits++
			http.Error(w, "nope", http.StatusServiceUnavailable)
			return
		}
		okHits = append(okHits, time.Now())
		_, _ = io.WriteString(w, pacingPlaylist)
	}))
	defer up.Close()
	for _, path := range []string{"/one.m3u", "/two.m3u"} {
		if _, err := svc.CreatePlaylist(ctx, SourceInput{Name: path, URL: up.URL + path}); err != nil {
			t.Fatalf("CreatePlaylist: %v", err)
		}
	}
	svc.SyncDue(ctx)
	mu.Lock()
	if len(okHits) != 2 || okHits[1].Sub(okHits[0]) < svc.RefreshGap {
		t.Fatalf("expected two downloads at least %v apart, got %v", svc.RefreshGap, okHits)
	}
	mu.Unlock()

	// A source that keeps failing: polled every 10 minutes for 24 hours it is tried at 0h, 1h, 3h, 7h and 15h.
	svc.RefreshGap = 0
	if _, err := svc.CreatePlaylist(ctx, SourceInput{Name: "broken", URL: up.URL + "/broken.m3u"}); err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	for i := 0; i < 24*6; i++ {
		svc.SyncDue(ctx)
		now = now.Add(10 * time.Minute)
	}
	mu.Lock()
	defer mu.Unlock()
	if failHits != 5 {
		t.Fatalf("a failing source should be retried 5 times in 24h with back-off, got %d", failHits)
	}
}
