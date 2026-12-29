package api_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
)

// openStream opens a server-sent-event stream over a raw connection and returns it with the
// response body (which reports io.EOF once the server ends the stream).
func openStream(t *testing.T, baseURL, path string, cookie *http.Cookie) (net.Conn, io.Reader) {
	t.Helper()
	addr := strings.TrimPrefix(baseURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nAccept: text/event-stream\r\nCookie: " + cookie.Name + "=" + cookie.Value + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open %s: %v %v", path, resp, err)
	}
	return conn, resp.Body
}

// streamEnded reports whether the server ended the stream (or dropped the connection) before the deadline.
func streamEnded(conn net.Conn, body io.Reader, within time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(within))
	buf := make([]byte, 4096)
	for {
		if _, err := body.Read(buf); err != nil {
			ne, isNet := err.(net.Error)
			return !(isNet && ne.Timeout())
		}
	}
}

// sawHeartbeats reads the stream until n heartbeats arrived; false means it ended or stalled first.
func sawHeartbeats(conn net.Conn, body io.Reader, n int, within time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(within))
	buf := make([]byte, 4096)
	seen := 0
	for seen < n {
		k, err := body.Read(buf)
		seen += strings.Count(string(buf[:k]), ": heartbeat")
		if err != nil {
			return seen >= n
		}
	}
	return true
}

// A live event or log stream must stop once the account behind it is disabled, demoted or signed
// out; before, an open stream kept delivering owner-level events for as long as the socket lived.
func TestOpenStreamsEndWhenTheSessionIsRevoked(t *testing.T) {
	restore := api.SetSSEHeartbeatForTest(60 * time.Millisecond)
	defer restore()

	srv, authSvc, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	ctx := context.Background()

	second, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "coowner", Password: "coownerpass123", Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/events", "/api/v1/system/logs/stream"} {
		tok, err := authSvc.CreateSession(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Cookie{Name: auth.SessionCookieName, Value: tok}

		// A healthy session keeps its stream across several heartbeats.
		conn, br := openStream(t, ts.URL, path, c)
		if !sawHeartbeats(conn, br, 3, 3*time.Second) {
			t.Fatalf("%s: stream of a valid session was closed", path)
		}
		// Sign-out revokes the session: the stream must end at the next heartbeat.
		if rec := doAs(srv.Handler(), http.MethodPost, "/api/v1/auth/logout", "", "", c, nil); rec.Code != http.StatusOK {
			t.Fatalf("logout: %d", rec.Code)
		}
		if !streamEnded(conn, br, 3*time.Second) {
			t.Errorf("%s: stream stayed open after its session was signed out", path)
		}
	}

	// Disabling the account ends its streams too.
	tok, err := authSvc.CreateSession(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	conn, br := openStream(t, ts.URL, "/api/v1/events", &http.Cookie{Name: auth.SessionCookieName, Value: tok})
	if rec := doAs(srv.Handler(), http.MethodPatch, "/api/v1/users/"+jsonNumber(float64(second.ID)), `{"disabled":true}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("disable co-owner: %d %s", rec.Code, rec.Body.String())
	}
	if !streamEnded(conn, br, 3*time.Second) {
		t.Error("/api/v1/events: stream stayed open after the account was disabled")
	}
}
