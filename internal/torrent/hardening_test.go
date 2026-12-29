package torrent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTrackerAddrAllowedBlocksAdditionalReservedRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"10.0.0.1",
		"100.64.0.1",
		"100.100.100.200",
		"192.0.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"64:ff9b::1.2.3.4",
		"64:ff9b:1::1",
		"2002:c000:0201::1",
	}
	for _, s := range blocked {
		a := netip.MustParseAddr(s)
		if TrackerAddrAllowed(a, false) {
			t.Fatalf("expected reserved/private tracker addr %s to be blocked", s)
		}
	}
	if !TrackerAddrAllowed(netip.MustParseAddr("1.1.1.1"), false) {
		t.Fatal("expected public tracker addr 1.1.1.1 to be allowed")
	}
}

func TestParseHTTPAnnounceFailureReasonUTF8Safe(t *testing.T) {
	msg := strings.Repeat("エラーメッセージ", 50)
	raw := []byte("d14:failure reason" + itoaLen(msg) + ":" + msg + "e")
	_, err := parseHTTPAnnounce(raw)
	if err == nil {
		t.Fatal("expected tracker refusal error")
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("truncated failure reason is invalid UTF-8: %q", err.Error())
	}
}

func itoaLen(s string) string {
	n := len(s)
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

type failingPieceCache struct {
	err error
}

func (f failingPieceCache) Put(int64, []byte) error                  { return f.err }
func (f failingPieceCache) ReadAt(int64, []byte, int64) (int, error) { return 0, f.err }
func (f failingPieceCache) Get(int64) ([]byte, error)                { return nil, f.err }
func (f failingPieceCache) Has(int64) bool                           { return true }
func (f failingPieceCache) Pin(int64)                                {}

func TestStreamReaderReturnsFatalCacheErrorInsteadOfSpinning(t *testing.T) {
	mi := &MetaInfo{
		Name:        "video.mp4",
		PieceLength: 16384,
		Pieces:      make([][20]byte, 2),
		Files:       []FileEntry{{Path: []string{"video.mp4"}, Length: 32768, Offset: 0}},
		TotalLength: 32768,
	}
	tt := newTorrent(New(Options{AllowLocal: true}), InfoHash{1})
	tt.info = mi
	tt.have = newBitset(2)
	tt.have.set(0)
	tt.haveCount = 1
	tt.stream = newStreamState(failingPieceCache{err: io.ErrClosedPipe}, 0, 16384, 2)
	tt.stream.fileLength = 32768
	tt.stream.lastPiece = 1

	r := &streamReader{
		ctx:      context.Background(),
		t:        tt,
		fileOff:  0,
		fileLen:  32768,
		pieceLen: 16384,
	}
	buf := make([]byte, 128)
	_, err := r.Read(buf)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected fatal cache error io.ErrClosedPipe immediately, got %v", err)
	}
}

type fakeAddrConn struct {
	net.Conn
	localAddr  net.Addr
	remoteAddr net.Addr
	closed     atomic.Bool
}

func (c *fakeAddrConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *fakeAddrConn) RemoteAddr() net.Addr { return c.remoteAddr }
func (c *fakeAddrConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestHandleIncomingRejectsDisallowedLocalInterfaceUnderVPN(t *testing.T) {
	var checked atomic.Bool
	eng := New(Options{
		VPNCheck: func(context.Context) (bool, string) { return true, "" },
		IncomingAddrCheck: func(local netip.Addr) bool {
			checked.Store(true)
			return local == netip.MustParseAddr("10.2.0.2")
		},
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.RequireVPN = true
	cfg.ListenPort = 0
	if err := eng.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	if !eng.vpnAllowed(context.Background()) {
		t.Fatal("expected VPNCheck to allow")
	}

	c1, c2 := net.Pipe()
	defer c2.Close()
	fc := &fakeAddrConn{
		Conn:       c1,
		localAddr:  &net.TCPAddr{IP: net.ParseIP("172.18.0.5"), Port: 51413},
		remoteAddr: &net.TCPAddr{IP: net.ParseIP("93.184.216.34"), Port: 49152},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		eng.handleIncoming(fc)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handleIncoming did not reject disallowed local interface promptly")
	}
	if !checked.Load() || !fc.closed.Load() {
		t.Fatalf("expected IncomingAddrCheck to run and close connection: checked=%v closed=%v", checked.Load(), fc.closed.Load())
	}
}
