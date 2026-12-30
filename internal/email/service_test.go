package email

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type mockSMTP struct {
	ln           net.Listener
	tlsCert      *tls.Certificate
	advertiseTLS bool
	implicitTLS  bool

	mu       sync.Mutex
	mailFrom string
	rcptTo   string
	data     string
	authSeen bool
	noAuth   bool // when true, EHLO never advertises AUTH (set via mu)
}

func makeSelfSignedCert(t *testing.T, host string) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{host},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

func startMockSMTP(t *testing.T, advertiseTLS, implicitTLS bool) *mockSMTP {
	t.Helper()
	cert := makeSelfSignedCert(t, "mail.example.test")
	var ln net.Listener
	var err error
	if implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	m := &mockSMTP{ln: ln, tlsCert: &cert, advertiseTLS: advertiseTLS, implicitTLS: implicitTLS}
	go m.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return m
}

func (m *mockSMTP) serve() {
	for {
		c, err := m.ln.Accept()
		if err != nil {
			return
		}
		go m.handle(c)
	}
}

func (m *mockSMTP) handle(c net.Conn) {
	defer c.Close()
	rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
	writeLine := func(s string) {
		_, _ = rw.WriteString(s + "\r\n")
		_ = rw.Flush()
	}
	writeLine("220 mail.example.test ESMTP Mock")
	inTLS := m.implicitTLS
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			writeLine("250-mail.example.test")
			if m.advertiseTLS && !inTLS {
				writeLine("250-STARTTLS")
			}
			m.mu.Lock()
			noAuth := m.noAuth
			m.mu.Unlock()
			if noAuth {
				writeLine("250 8BITMIME")
			} else {
				writeLine("250 AUTH PLAIN")
			}
		case upper == "STARTTLS":
			writeLine("220 Ready to start TLS")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*m.tlsCert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			c = tc
			rw = bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
			inTLS = true
		case strings.HasPrefix(upper, "AUTH "):
			m.mu.Lock()
			m.authSeen = true
			m.mu.Unlock()
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			m.mu.Lock()
			m.mailFrom = strings.TrimSpace(line[len("MAIL FROM:"):])
			m.mu.Unlock()
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			m.mu.Lock()
			m.rcptTo = strings.TrimSpace(line[len("RCPT TO:"):])
			m.mu.Unlock()
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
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
			m.data = sb.String()
			m.mu.Unlock()
			writeLine("250 OK queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("250 OK")
		}
	}
}

func boolPtr(v bool) *bool    { return &v }
func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func TestSMTPDeliveryStartTLSImplicitTLSAndSecurityGuards(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm, nil)

	// 1. Disallowed ports & plaintext creds to non-local host must fail validation.
	if _, err := svc.SaveConfig(ctx, ConfigPatch{Port: intPtr(22)}); err == nil {
		t.Fatal("expected disallowed port 22 to fail")
	}
	if _, err := svc.SaveConfig(ctx, ConfigPatch{
		Enabled:     boolPtr(true),
		Host:        strPtr("smtp.remote.example"),
		Port:        intPtr(25),
		TLSMode:     strPtr(TLSModePlain),
		Username:    strPtr("alice"),
		Password:    strPtr("secret"),
		FromAddress: strPtr("vibarr@example.com"),
	}); err == nil {
		t.Fatal("expected plain auth over non-local host to fail")
	}

	// 2. SSRF guard must block cloud metadata & non-plain loopback.
	if err := checkSMTPDialAddr(false)("tcp", "169.254.169.254:587", nil); err == nil {
		t.Fatal("expected 169.254.169.254 to be blocked")
	}
	if err := checkSMTPDialAddr(false)("tcp", "127.0.0.1:587", nil); err == nil {
		t.Fatal("expected loopback to be blocked when TLS mode is not plain")
	}
	if err := checkSMTPDialAddr(true)("tcp", "127.0.0.1:2525", nil); err != nil {
		t.Fatalf("expected loopback to be allowed when TLS mode is plain: %v", err)
	}

	// 3. STARTTLS delivery + write-only password + host change clears password + HTML escaping.
	srvStartTLS := startMockSMTP(t, true, false)
	svc.SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", srvStartTLS.ln.Addr().String())
	})
	svc.SetTLSConfigForTest(func(host string) *tls.Config {
		return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	})

	view, err := svc.SaveConfig(ctx, ConfigPatch{
		Enabled:     boolPtr(true),
		Provider:    strPtr("gmail"),
		Host:        strPtr("mail.example.test"),
		Port:        intPtr(587),
		TLSMode:     strPtr(TLSModeStartTLS),
		Username:    strPtr("mailer@example.test"),
		Password:    strPtr("app-pass-1234"),
		FromAddress: strPtr("vibarr@example.test"),
		FromName:    strPtr("Home Cinema"),
	})
	if err != nil {
		t.Fatalf("SaveConfig STARTTLS: %v", err)
	}
	if !view.HasPassword {
		t.Fatal("expected HasPassword=true")
	}

	// Send invite email with XSS attempt in Label — must succeed and escape HTML cleanly.
	res, err := svc.SendInvite(ctx, InviteEmail{
		To:           "friend@example.test",
		InstanceName: "Home Cinema",
		JoinURL:      "https://media.example.test/vibarr/#join/abc123",
		Role:         "kid",
		MaxRating:    "PG",
		Label:        "<script>alert(1)</script> Alex",
		ExpiresAt:    "2026-12-15T00:00:00Z",
	})
	if err != nil || !res.OK {
		t.Fatalf("SendInvite STARTTLS failed: err=%v res=%+v", err, res)
	}
	srvStartTLS.mu.Lock()
	data := srvStartTLS.data
	authSeen := srvStartTLS.authSeen
	srvStartTLS.mu.Unlock()
	if !authSeen {
		t.Fatal("expected AUTH PLAIN after STARTTLS")
	}
	if !strings.Contains(data, "Message-ID:") || !strings.Contains(data, "Date:") || !strings.Contains(data, "multipart/alternative") {
		t.Fatalf("missing required MIME headers in payload:\n%s", data)
	}
	if strings.Contains(data, "<script>alert(1)</script>") && strings.Contains(data, "text/html") {
		// Plain part contains text, HTML part must escape <script>
		htmlPart := data[strings.Index(data, "text/html"):]
		if strings.Contains(htmlPart, "<script>") {
			t.Fatalf("unescaped <script> in HTML part:\n%s", htmlPart)
		}
	}

	// Header injection must be rejected.
	if _, err := svc.SendInvite(ctx, InviteEmail{
		To:           "victim@example.test",
		InstanceName: "Cinema\r\nBcc: evil@attacker.test",
		JoinURL:      "https://media.example.test/#join/xyz",
		Role:         "member",
	}); err == nil {
		t.Fatal("expected CRLF header injection to be rejected")
	}

	// 4. STARTTLS mode MUST refuse when server does not advertise STARTTLS.
	srvNoTLS := startMockSMTP(t, false, false)
	svc.SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", srvNoTLS.ln.Addr().String())
	})
	if _, err := svc.SendTest(ctx, "friend@example.test", "Home Cinema"); err == nil {
		t.Fatal("expected STARTTLS failure when server does not advertise STARTTLS")
	}

	// 5. Changing host MUST clear saved password automatically.
	view2, err := svc.SaveConfig(ctx, ConfigPatch{
		Host:    strPtr("smtp.fastmail.test"),
		Port:    intPtr(465),
		TLSMode: strPtr(TLSModeTLS),
	})
	if err != nil {
		t.Fatalf("SaveConfig host change: %v", err)
	}
	if view2.HasPassword {
		t.Fatal("expected saved password to be cleared when SMTP host changed")
	}

	// 6. Implicit TLS (465) delivery test.
	srvTLS := startMockSMTP(t, false, true)
	svc.SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", srvTLS.ln.Addr().String())
	})
	res2, err := svc.SendRequestStatus(ctx, RequestEmail{
		To:           "friend@example.test",
		Username:     "friend",
		InstanceName: "Home Cinema",
		Title:        "Inception",
		Year:         2010,
		MediaType:    "movie",
		Status:       "approved",
	})
	if err != nil || !res2.OK {
		t.Fatalf("SendRequestStatus implicit TLS failed: err=%v res=%+v", err, res2)
	}
	srvTLS.mu.Lock()
	tlsData := srvTLS.data
	srvTLS.mu.Unlock()
	if !strings.Contains(tlsData, "Inception (2010)") {
		t.Fatalf("expected title in implicit TLS email payload, got:\n%s", tlsData)
	}
}
