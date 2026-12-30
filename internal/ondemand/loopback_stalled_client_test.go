package ondemand

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// endlessReader hands out zeros for as long as it is read and records when it is closed.
type endlessReader struct {
	size   int64
	pos    int64
	reads  *atomic.Int64
	closed chan struct{}
}

func (r *endlessReader) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	clear(p)
	r.pos += int64(len(p))
	r.reads.Add(1)
	return len(p), nil
}

func (r *endlessReader) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		r.pos = off
	case io.SeekCurrent:
		r.pos += off
	case io.SeekEnd:
		r.pos = r.size + off
	}
	return r.pos, nil
}

func (r *endlessReader) Close() error {
	close(r.closed)
	return nil
}

func TestStoppedStreamLetsGoOfAReaderThatStoppedReading(t *testing.T) {
	ls, err := NewLoopbackServer()
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()

	var reads atomic.Int64
	closed := make(chan struct{})
	id, url, err := ls.Register(func(context.Context) (io.ReadSeekCloser, error) {
		return &endlessReader{size: 1 << 40, reads: &reads, closed: closed}, nil
	}, "film.mkv", 1<<40)
	if err != nil {
		t.Fatal(err)
	}

	conn, err := net.Dial("tcp", ls.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reqPath := strings.TrimPrefix(url, "http://"+ls.Addr())
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", reqPath, ls.Addr()); err != nil {
		t.Fatal(err)
	}

	// The client never reads, so the server fills the socket and then waits in a write.
	deadline := time.Now().Add(5 * time.Second)
	for last := int64(-1); ; {
		time.Sleep(150 * time.Millisecond)
		now := reads.Load()
		if now > 0 && now == last {
			break
		}
		last = now
		if time.Now().After(deadline) {
			t.Fatal("server never stalled on the unread response")
		}
	}

	ls.Unregister(id)
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream was stopped but its reader is still held by a request nobody reads")
	}
}
