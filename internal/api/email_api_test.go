package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type apiMockSMTP struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs []string
	rcpt []string
}

func startAPIMockSMTP(t *testing.T) *apiMockSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &apiMockSMTP{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.handle(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return m
}

func (m *apiMockSMTP) handle(c net.Conn) {
	defer c.Close()
	rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
	write := func(s string) {
		_, _ = rw.WriteString(s + "\r\n")
		_ = rw.Flush()
	}
	write("220 mock.local ESMTP")
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			write("250-mock.local")
			write("250 AUTH PLAIN")
		case strings.HasPrefix(up, "AUTH "):
			write("235 OK")
		case strings.HasPrefix(up, "MAIL FROM:"):
			write("250 OK")
		case strings.HasPrefix(up, "RCPT TO:"):
			m.mu.Lock()
			m.rcpt = append(m.rcpt, strings.TrimSpace(line[len("RCPT TO:"):]))
			m.mu.Unlock()
			write("250 OK")
		case up == "DATA":
			write("354 Go ahead")
			var sb strings.Builder
			for {
				dl, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				sb.WriteString(dl)
			}
			m.mu.Lock()
			m.msgs = append(m.msgs, sb.String())
			m.mu.Unlock()
			write("250 Queued")
		case up == "QUIT":
			write("221 Bye")
			return
		default:
			write("250 OK")
		}
	}
}

func (m *apiMockSMTP) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

func (m *apiMockSMTP) snapshot() ([]string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.rcpt...), append([]string(nil), m.msgs...)
}

func TestEmailSMTPInviteAndRequestBridgeEndToEnd(t *testing.T) {
	srv, ts := newTestServer(t)
	mock := startAPIMockSMTP(t)
	srv.EmailForTest().SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", mock.ln.Addr().String())
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.StartWorkerForTest(ctx)

	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	// 1. General settings must reject smtp_* keys
	rBad := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch, ts.URL+"/api/v1/settings", `{"smtp_password":"leak"}`)
	_ = rBad.Body.Close()
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when injecting smtp_password into general settings, got %d", rBad.StatusCode)
	}

	// 2. Save SMTP config as owner & verify write-only password
	patchBody := `{
		"enabled": true,
		"provider": "custom",
		"host": "127.0.0.1",
		"port": 2525,
		"tls_mode": "plain",
		"username": "relay",
		"password": "topsecret-smtp-password",
		"from_address": "noreply@homecinema.test",
		"from_name": "Home Cinema",
		"notify_request_approved": true,
		"notify_request_denied": true
	}`
	rSave := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch, ts.URL+"/api/v1/email/config", patchBody)
	saveRaw, _ := io.ReadAll(rSave.Body)
	_ = rSave.Body.Close()
	if rSave.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/v1/email/config failed: %d %s", rSave.StatusCode, string(saveRaw))
	}
	if strings.Contains(string(saveRaw), "topsecret-smtp-password") {
		t.Fatalf("SMTP password leaked in PATCH response: %s", string(saveRaw))
	}
	var cfgView map[string]any
	_ = json.Unmarshal(saveRaw, &cfgView)
	if cfgView["has_password"] != true {
		t.Fatalf("expected has_password=true, got %+v", cfgView)
	}

	// 3. Test Email endpoint delivers a real message
	rTest := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/email/test", `{"to":"owner@homecinema.test"}`)
	testRaw, _ := io.ReadAll(rTest.Body)
	_ = rTest.Body.Close()
	if rTest.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/email/test failed: %d %s", rTest.StatusCode, string(testRaw))
	}

	// 4. Create invite with send_email: true and verify the real #join/<code> URL is emailed
	invBody := `{"label":"Alex","email":"alex@friend.test","role":"member","weekly_quota":5,"max_uses":1,"expires_hours":72,"send_email":true}`
	rInv := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites", invBody)
	var invResp struct {
		Code      string `json:"code"`
		JoinURL   string `json:"join_url"`
		EmailSent bool   `json:"email_sent"`
	}
	_ = json.NewDecoder(rInv.Body).Decode(&invResp)
	_ = rInv.Body.Close()
	if rInv.StatusCode != http.StatusCreated || !invResp.EmailSent || invResp.Code == "" {
		t.Fatalf("expected 201 + email_sent=true, got %d %+v", rInv.StatusCode, invResp)
	}

	// 5. Redeem invite as Alex -> verify non-owner member gets 403 on all /api/v1/email/* endpoints
	acceptBody := fmt.Sprintf(`{"code":%q,"username":"alexfriend","password":"memberpassword123","email":"alex@friend.test"}`, invResp.Code)
	rAcc, err := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json", strings.NewReader(acceptBody))
	if err != nil {
		t.Fatal(err)
	}
	memberCookies := rAcc.Cookies()
	_ = rAcc.Body.Close()
	if rAcc.StatusCode != http.StatusCreated || len(memberCookies) == 0 {
		t.Fatalf("invite accept failed: %d", rAcc.StatusCode)
	}

	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/email/presets"},
		{http.MethodGet, "/api/v1/email/config"},
		{http.MethodPatch, "/api/v1/email/config"},
		{http.MethodPost, "/api/v1/email/test"},
	} {
		rForbid := doAuthedJSON(t, cl, memberCookies, ep.method, ts.URL+ep.path, `{}`)
		_ = rForbid.Body.Close()
		if rForbid.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for member on %s %s, got %d", ep.method, ep.path, rForbid.StatusCode)
		}
	}

	// 6. Member creates a request, owner approves it -> async email bridge delivers approval email to alex@friend.test!
	rReq := doAuthedJSON(t, cl, memberCookies, http.MethodPost, ts.URL+"/api/v1/requests",
		`{"media_type":"movie","tmdb_id":27205,"title":"Inception","year":2010}`)
	var createdReq struct {
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(rReq.Body).Decode(&createdReq)
	_ = rReq.Body.Close()
	if rReq.StatusCode != http.StatusCreated || createdReq.ID == 0 {
		t.Fatalf("member create request failed: %d %+v", rReq.StatusCode, createdReq)
	}

	rApp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, fmt.Sprintf("%s/api/v1/requests/%d/approve", ts.URL, createdReq.ID), ``)
	_ = rApp.Body.Close()
	if rApp.StatusCode != http.StatusOK {
		t.Fatalf("approve request failed: %d", rApp.StatusCode)
	}

	// Wait up to 2s for async worker email bridge to deliver the 3rd email (test + invite + approved)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mock.count() >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	rcpts, msgs := mock.snapshot()
	if len(msgs) < 3 {
		t.Fatalf("expected 3 delivered emails (test, invite, request approved), got %d (rcpts=%v)", len(msgs), rcpts)
	}
	if !strings.Contains(msgs[1], invResp.Code) {
		t.Fatalf("expected invite email to contain one-time join code %q", invResp.Code)
	}
	if !strings.Contains(msgs[2], "Inception (2010)") || !strings.Contains(strings.ToLower(rcpts[2]), "alex@friend.test") {
		t.Fatalf("expected approved request email for Inception (2010) to alex@friend.test; rcpt=%q body=%q", rcpts[2], msgs[2])
	}
}
