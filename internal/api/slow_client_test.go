package api_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// connectionClosedWithin reports whether the server closes the connection before the deadline.
func connectionClosedWithin(conn net.Conn, within time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(within))
	_, err := io.Copy(io.Discard, conn)
	return err == nil
}

// A client that announces a request body and then stops sending must not keep its connection
// open: not on a public route, not on a route that already answered 401, and not on an upload
// route. Before, each such connection stayed open for as long as the client liked.
func TestStalledRequestBodyIsCutOff(t *testing.T) {
	restore := api.SetBodyReadTimeoutsForTest(150*time.Millisecond, 300*time.Millisecond)
	defer restore()
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	addr := strings.TrimPrefix(ts.URL, "http://")

	requests := map[string]string{
		"public route":                 "POST /api/v1/auth/login HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 400\r\n\r\n{\"username\":",
		"protected route, no sign-in":  "PATCH /api/v1/settings HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 400\r\n\r\n{",
		"upload route, no sign-in":     "POST /api/v1/system/backups/restore HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: 200000\r\n\r\n--x\r\n",
		"chunked body that never ends": "POST /api/v1/auth/login HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n1\r\n{\r\n",
	}
	for label, raw := range requests {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		if !connectionClosedWithin(conn, 3*time.Second) {
			t.Errorf("%s: connection with a stalled body was still open after 3s", label)
		}
		_ = conn.Close()
	}
}

// The body limit must not cut legitimate long work: an event stream stays open, a request whose
// body arrived in time may take longer than the limit to answer, and a large upload may take
// longer than the limit as long as data keeps arriving.
func TestBodyReadLimitLeavesStreamsSlowAnswersAndSteadyUploadsAlone(t *testing.T) {
	restore := api.SetBodyReadTimeoutsForTest(150*time.Millisecond, 400*time.Millisecond)
	defer restore()
	restoreHB := api.SetSSEHeartbeatForTest(100 * time.Millisecond)
	defer restoreHB()
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	addr := strings.TrimPrefix(ts.URL, "http://")

	// 1. Event stream: still delivering heartbeats well past the body limit.
	conn, body := openStream(t, ts.URL, "/api/v1/events", ownerC)
	if !sawHeartbeats(conn, body, 8, 3*time.Second) {
		t.Error("event stream was closed or stalled")
	}

	// 2. A slow answer: the indexer test waits on an upstream that takes 4x the body limit.
	slowUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		_, _ = w.Write([]byte(`<caps><server title="slow"/></caps>`))
	}))
	defer slowUpstream.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/indexers/test", strings.NewReader(`{"protocol":"newznab","base_url":"`+slowUpstream.URL+`","api_key":"k"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerC)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("slow answer was cut: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || time.Since(start) < 500*time.Millisecond || !strings.Contains(string(raw), `"ok":true`) {
		t.Errorf("slow answer: %d after %v: %s", resp.StatusCode, time.Since(start), raw)
	}

	// 3. A steady upload: 12 pieces 100 ms apart (1.2 s in all, 3x the stall limit, 8x the body limit).
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("passphrase", "correct horse battery staple")
	fw, _ := mw.CreateFormFile("file", "backup.vbrbak")
	_, _ = fw.Write(bytes.Repeat([]byte("not a backup "), 400))
	_ = mw.Close()
	payload := form.Bytes()

	up, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	_, _ = fmt.Fprintf(up, "POST /api/v1/system/backups/verify HTTP/1.1\r\nHost: %s\r\nCookie: %s=%s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		addr, ownerC.Name, ownerC.Value, mw.FormDataContentType(), len(payload))
	piece := len(payload) / 12
	for i := 0; i < 12; i++ {
		end := (i + 1) * piece
		if i == 11 {
			end = len(payload)
		}
		if _, err := up.Write(payload[i*piece : end]); err != nil {
			t.Fatalf("steady upload was cut at piece %d: %v", i, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = up.SetReadDeadline(time.Now().Add(5 * time.Second))
	upResp, err := http.ReadResponse(bufio.NewReader(up), nil)
	if err != nil {
		t.Fatalf("steady upload got no answer: %v", err)
	}
	answer, _ := io.ReadAll(upResp.Body)
	// The file is not a real backup, so the handler answers 400 after reading all of it.
	if upResp.StatusCode != http.StatusBadRequest || strings.Contains(string(answer), "bad_upload") {
		t.Errorf("steady upload: %d %s, want the archive read in full and then rejected as invalid", upResp.StatusCode, answer)
	}
}
