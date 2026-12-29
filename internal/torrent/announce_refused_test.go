package torrent

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRefusingTrackerIsAskedLessAndLess(t *testing.T) {
	first := announceRetryMin
	announceRetryMin = 20 * time.Millisecond
	t.Cleanup(func() { announceRetryMin = first })

	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		body, _ := Encode(map[string]any{"failure reason": "unregistered torrent"})
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	data, _ := buildTorrent(t, "Not.Registered", testFiles(), 32<<10, []string{srv.URL + "/announce"}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "a second try", func() bool { return asked.Load() >= 2 })
	time.Sleep(1500 * time.Millisecond)
	if n := asked.Load(); n > 12 {
		t.Fatalf("a tracker that refuses the torrent was asked %d times in under two seconds", n)
	}
	before := asked.Load()
	e.lookup(mi.InfoHash).signal()
	waitFor(t, 500*time.Millisecond, "a try right after something changed", func() bool { return asked.Load() > before })

	time.Sleep(1500 * time.Millisecond)
	var other atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	t.Cleanup(second.Close)
	more, _ := buildTorrent(t, "Not.Registered", testFiles(), 32<<10, []string{second.URL + "/announce"}, false)
	if _, err := e.AddTorrentBytes(more, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 500*time.Millisecond, "a new tracker being asked at once", func() bool { return other.Load() > 0 })
}
