package iptv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func sourceBookkeeping(s *Service) int {
	s.lockMu.Lock()
	n := len(s.syncLocks)
	s.lockMu.Unlock()
	s.attemptMu.Lock()
	n += len(s.lastAttempt) + len(s.failures) + len(s.fingerprints)
	s.attemptMu.Unlock()
	return n
}

func TestSyncOfUnknownSourceKeepsNothingInMemory(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	for id := int64(1000); id < 1200; id++ {
		if _, err := svc.SyncPlaylist(ctx, id); err == nil {
			t.Fatalf("playlist %d should not exist", id)
		}
		if _, err := svc.SyncEPG(ctx, id); err == nil {
			t.Fatalf("guide %d should not exist", id)
		}
	}
	if n := sourceBookkeeping(svc); n != 0 {
		t.Fatalf("%d bookkeeping entries kept for sources that do not exist", n)
	}
}

// slowSource answers path with body only after release is closed and reports each request on started.
func slowSource(t *testing.T, body string) (ts *httptest.Server, started chan struct{}, release chan struct{}) {
	t.Helper()
	started, release = make(chan struct{}, 4), make(chan struct{})
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, started, release
}

func TestPlaylistDeletedDuringSyncKeepsNothingInMemory(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	ts, started, release := slowSource(t, "#EXTM3U\n#EXTINF:-1,One\nhttp://127.0.0.1:9/1.ts\n")
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Slow", URL: ts.URL + "/list.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = svc.SyncPlaylist(ctx, pl.ID)
	}()
	<-started
	if err := svc.DeletePlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("DeletePlaylist: %v", err)
	}
	close(release)
	<-done
	if n := sourceBookkeeping(svc); n != 0 {
		t.Fatalf("%d bookkeeping entries kept for a deleted playlist", n)
	}
}

func TestAutoRefreshOfDeletedPlaylistKeepsNothingInMemory(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	svc.RefreshGap = 0
	ts, started, release := slowSource(t, "#EXTM3U\n#EXTINF:-1,One\nhttp://127.0.0.1:9/1.ts\n")
	hours := 1
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Slow", URL: ts.URL + "/list.m3u", AutoRefreshHours: &hours})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.SyncDue(ctx)
	}()
	<-started
	if err := svc.DeletePlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("DeletePlaylist: %v", err)
	}
	close(release)
	<-done
	if n := sourceBookkeeping(svc); n != 0 {
		t.Fatalf("%d bookkeeping entries kept for a deleted playlist", n)
	}
}
