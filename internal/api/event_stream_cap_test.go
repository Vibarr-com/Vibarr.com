package api_test

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

func eventStreamStatus(t *testing.T, baseURL string, cookie *http.Cookie) (int, net.Conn) {
	t.Helper()
	addr := strings.TrimPrefix(baseURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = conn.Write([]byte("GET /api/v1/events HTTP/1.1\r\nHost: " + addr + "\r\nCookie: " + cookie.Name + "=" + cookie.Value + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, conn
}

// One account can hold only a bounded number of live event streams, so a member cannot tie up
// a goroutine and an event subscription per connection without limit. Other accounts are not
// affected, and a closed stream gives its place back.
func TestEventStreamsPerAccountAreCapped(t *testing.T) {
	srv, _, _, ownerC, memberC, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()

	var held []net.Conn
	for i := 0; i < api.MaxEventStreamsPerUser; i++ {
		code, conn := eventStreamStatus(t, ts.URL, memberC)
		if code != http.StatusOK {
			t.Fatalf("stream %d: status %d, want 200", i+1, code)
		}
		held = append(held, conn)
	}
	if code, _ := eventStreamStatus(t, ts.URL, memberC); code != http.StatusTooManyRequests {
		t.Errorf("stream past the cap: status %d, want 429", code)
	}
	if code, _ := eventStreamStatus(t, ts.URL, ownerC); code != http.StatusOK {
		t.Errorf("another account was refused (%d) because of the member's streams", code)
	}

	_ = held[0].Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		code, _ := eventStreamStatus(t, ts.URL, memberC)
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no place was freed after a stream closed")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
