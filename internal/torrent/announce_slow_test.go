package torrent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

// Peers from a tracker that answers are usable at once, even while another tracker is silent.
func TestTorrentUsesPeersBeforeSlowTrackerAnswers(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	peer := netip.MustParseAddrPort("127.0.0.9:6881")
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("d8:intervali1800e5:peers6:\x7f\x00\x00\x09\x1a\xe1e"))
	}))
	defer fast.Close()

	e := newTestEngine(t, nil)
	tr := newTorrent(e.Engine, InfoHash{1, 2, 3})
	tr.trackers = []string{slow.URL + "/announce", fast.URL + "/announce"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.announceAll(context.Background(), "started")
	}()
	defer func() { close(release); <-done }()
	waitFor(t, 3*time.Second, "the peer from the tracker that answered", func() bool {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		_, ok := tr.known[peer]
		return ok
	})
	select {
	case <-done:
		t.Fatal("the silent tracker was not waited for, so this proves nothing")
	default:
	}
}
