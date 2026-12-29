package torrent

import (
	"testing"
	"time"
)

func finishesSoon(t *testing.T, what string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("%s waited for the whole file check", what)
	}
}

// addPausedComplete returns an engine with one paused torrent whose pieces are all verified, and
// a function that holds back every read of its files until the returned release is called.
func addPausedComplete(t *testing.T) (*testEngine, *torrent, func() (release func())) {
	t.Helper()
	e := newTestEngine(t, nil)
	files := testFiles()
	data, _ := buildTorrent(t, "Check.Show", files, 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	placeSeedFiles(t, e.save, hash, "Check.Show", files)
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the first check", func() bool { return mustStatus(t, e, hash).Complete })
	if err := e.Pause(hash); err != nil {
		t.Fatal(err)
	}
	tr := e.lookup(mi.InfoHash)
	return e, tr, func() func() {
		tr.store.mu.Lock()
		held := true
		release := func() {
			if held {
				held = false
				tr.store.mu.Unlock()
			}
		}
		t.Cleanup(release)
		return release
	}
}

// Recheck on a paused torrent answers at once, runs one check only, and Resume waits for that
// check instead of starting a second one.
func TestTorrentRecheckRunsInBackgroundOnce(t *testing.T) {
	e, tr, hold := addPausedComplete(t)
	hash := tr.hash.Hex()
	release := hold()
	finishesSoon(t, "recheck", func() error { return e.Recheck(hash) })
	if s := mustStatus(t, e, hash); s.State != "checking" {
		t.Fatalf("expected the torrent to show as checking, got %q", s.State)
	}
	e.mu.Lock()
	first := e.checks[tr.hash]
	e.mu.Unlock()
	finishesSoon(t, "second recheck", func() error { return e.Recheck(hash) })
	finishesSoon(t, "resume", func() error { return e.Resume(hash) })
	e.mu.Lock()
	same := first != nil && e.checks[tr.hash] == first
	e.mu.Unlock()
	if !same || tr.running.Load() {
		t.Fatalf("a second check was started next to the first (same check %v, running %v)", same, tr.running.Load())
	}
	release()
	waitFor(t, 5*time.Second, "the torrent to seed after its check", func() bool {
		s := mustStatus(t, e, hash)
		return s.State == "seeding" && s.Complete
	})
}

// Pause stops a check that runs on a torrent that is not active.
func TestTorrentPauseStopsBackgroundCheck(t *testing.T) {
	e, tr, hold := addPausedComplete(t)
	hash := tr.hash.Hex()
	release := hold()
	finishesSoon(t, "recheck", func() error { return e.Recheck(hash) })
	e.mu.Lock()
	c := e.checks[tr.hash]
	e.mu.Unlock()
	if c == nil {
		t.Fatal("no check is running")
	}
	paused := make(chan error, 1)
	go func() { paused <- e.Pause(hash) }()
	waitFor(t, 3*time.Second, "pause to stop the check", func() bool { return c.ctx.Err() != nil })
	release()
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	if s := mustStatus(t, e, hash); s.State != "paused" {
		t.Fatalf("expected a paused torrent, got %q", s.State)
	}
	tr.mu.Lock()
	pending := tr.needsCheck
	tr.mu.Unlock()
	if !pending {
		t.Fatal("a check that was stopped half-way must run again on resume")
	}
}
