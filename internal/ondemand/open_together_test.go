package ondemand

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type openResult struct {
	sess   *ActiveSession
	reused bool
	err    error
}

// overlappingOpens starts one open, holds it inside the Usenet fetcher, starts a second open for the
// same viewer and source, then lets the first go on. It returns both results and the fetcher call count.
func overlappingOpens(t *testing.T, params StartParams, fetchErr error) (openResult, openResult, int32) {
	t.Helper()
	t.Setenv("PATH", t.TempDir()) // no ffprobe: the open falls back to the bare file facts
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	video := make([]byte, 48<<10)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "movie.mkv", data: video}}, 16<<10, articles)

	var calls atomic.Int32
	release := make(chan struct{})
	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) {
			calls.Add(1)
			<-release
			if fetchErr != nil {
				return nil, fetchErr
			}
			return &mockNNTPFetcher{articles: articles}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	params.NZBBytes = nzbXML
	params.SkipHealthProbe = true
	results := make(chan openResult, 2)
	open := func() {
		s, reused, err := mgr.OpenSessionWithReuse(ctx, params)
		results <- openResult{s, reused, err}
	}
	go open()
	deadline := time.Now().Add(10 * time.Second)
	for calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("first open never reached the Usenet fetcher")
		}
		time.Sleep(5 * time.Millisecond)
	}
	go open()
	time.Sleep(150 * time.Millisecond)
	close(release)
	a, b := <-results, <-results
	return a, b, calls.Load()
}

func TestOverlappingOpensOfOneSourceShareOneSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params StartParams
	}{
		{"owner", StartParams{UserID: 1, Username: "owner", IsOwner: true, Source: StreamSource{ID: 77, Protocol: "usenet"}}},
		{"member limited to one stream", StartParams{UserID: 9, Username: "kim", CanStream: true, MaxPerUser: 1, Source: StreamSource{ID: 77, Protocol: "usenet"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, calls := overlappingOpens(t, tc.params, nil)
			if a.err != nil || b.err != nil {
				t.Fatalf("open errors: %v / %v; want both to succeed", a.err, b.err)
			}
			if a.sess != b.sess {
				t.Errorf("two sessions opened for one viewer and one source (%s, %s)", a.sess.ID, b.sess.ID)
			}
			if a.reused == b.reused {
				t.Errorf("expected exactly one caller to create (reused=false) and one to reuse (reused=true), got a.reused=%v b.reused=%v", a.reused, b.reused)
			}
			if calls != 1 {
				t.Errorf("the source was opened %d times; want 1", calls)
			}
		})
	}
}

func TestOverlappingOpensShareTheFailure(t *testing.T) {
	boom := errors.New("provider refused the login")
	a, b, calls := overlappingOpens(t, StartParams{UserID: 1, IsOwner: true, Source: StreamSource{ID: 77, Protocol: "usenet"}}, boom)
	if !errors.Is(a.err, boom) || !errors.Is(b.err, boom) {
		t.Fatalf("errors = %v / %v; want both to report the failed open", a.err, b.err)
	}
	if calls != 1 {
		t.Errorf("the source was opened %d times; want 1", calls)
	}
}

func TestReleaseFailedOpenKeepsReusedSessionAlive(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	video := make([]byte, 48<<10)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "movie.mkv", data: video}}, 16<<10, articles)

	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) {
			return &mockNNTPFetcher{articles: articles}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	params := StartParams{
		UserID:          9,
		Username:        "kim",
		CanStream:       true,
		MaxPerUser:      1,
		Source:          StreamSource{ID: 88, Protocol: "usenet"},
		NZBBytes:        nzbXML,
		SkipHealthProbe: true,
	}
	s1, reused1, err := mgr.OpenSessionWithReuse(ctx, params)
	if err != nil || reused1 {
		t.Fatalf("first open = (%v, %v, %v), want (sess, false, nil)", s1, reused1, err)
	}
	s2, reused2, err := mgr.OpenSessionWithReuse(ctx, params)
	if err != nil || !reused2 || s2.ID != s1.ID {
		t.Fatalf("second open = (%v, %v, %v), want (same sess, true, nil)", s2, reused2, err)
	}

	// Creator failing after another caller reused the session must NOT kill the shared session.
	mgr.ReleaseFailedOpen(s1.ID, 9, false)
	if got, _ := mgr.GetSession(s1.ID, 9, false); got == nil {
		t.Fatalf("ReleaseFailedOpen stopped a session that still had another active holder")
	}
	// Once the second holder also fails and releases, the session must be closed immediately.
	mgr.ReleaseFailedOpen(s2.ID, 9, false)
	if got, _ := mgr.GetSession(s1.ID, 9, false); got != nil {
		t.Fatalf("ReleaseFailedOpen left session alive after all holders released")
	}

	// A brand-new unshared session IS stopped by ReleaseFailedOpen.
	params2 := params
	params2.Source.ID = 89
	params2.MaxPerUser = 2
	s3, reused3, err := mgr.OpenSessionWithReuse(ctx, params2)
	if err != nil || reused3 {
		t.Fatalf("third open = (%v, %v, %v), want (sess, false, nil)", s3, reused3, err)
	}
	mgr.ReleaseFailedOpen(s3.ID, 9, false)
	if got, _ := mgr.GetSession(s3.ID, 9, false); got != nil {
		t.Fatalf("ReleaseFailedOpen did not stop an unshared failed session")
	}
}
