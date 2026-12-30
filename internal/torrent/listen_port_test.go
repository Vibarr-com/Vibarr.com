package torrent

import (
	"net"
	"testing"
	"time"
)

// After the peer port could not be opened, picking another port must take effect at once
// instead of waiting out the retry delay of the port that failed.
func TestTorrentListenPortChangeAfterFailedPortListensAtOnce(t *testing.T) {
	e := newTestEngine(t, nil)
	if _, err := e.AddMagnet("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the peer port to open", func() bool { return e.Stats().Listening })

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	cfg := e.Config()
	cfg.ListenPort = busy.Addr().(*net.TCPAddr).Port
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the busy port to be refused", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return !e.listenFail.IsZero()
	})

	spare, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := spare.Addr().(*net.TCPAddr).Port
	_ = spare.Close()
	cfg.ListenPort = free
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the new peer port to open", func() bool {
		return e.Stats().Listening && e.ListenPort() == free
	})
}
