package email

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSMTPAuthLoginFallbackAndNAT64SSRFBlock(t *testing.T) {
	// 1. Verify NAT64 & AWS IPv6 IMDS blocking
	check := checkSMTPDialAddr(false)
	for _, bad := range []string{
		"[fd00:ec2::254]:587",
		"[64:ff9b::169.254.169.254]:587",
		"[64:ff9b::100.64.0.1]:587",
		"[64:ff9b::127.0.0.1]:587",
		"169.254.169.254:587",
		"100.64.1.2:587",
	} {
		if err := check("tcp", bad, nil); err == nil {
			t.Fatalf("expected %s to be blocked by SMTP dial guard", bad)
		}
	}
	if err := check("tcp", "[64:ff9b::1.1.1.1]:587", nil); err != nil {
		t.Fatalf("public NAT64 target should be permitted, got %v", err)
	}

	// 2. Verify AUTH LOGIN-only server succeeds over loopback plain relay
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var gotUser, gotPass string
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		w := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
		w("220 mock-exchange ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			up := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(up, "EHLO "):
				w("250-mock-exchange")
				w("250 AUTH LOGIN")
			case up == "AUTH LOGIN":
				w("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				uLine, _ := r.ReadString('\n')
				ub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(uLine))
				gotUser = string(ub)
				w("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				pLine, _ := r.ReadString('\n')
				pb, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pLine))
				gotPass = string(pb)
				w("235 2.7.0 Authentication successful")
			case strings.HasPrefix(up, "MAIL FROM:"):
				w("250 OK")
			case strings.HasPrefix(up, "RCPT TO:"):
				w("250 OK")
			case up == "DATA":
				w("354 End data with <CR><LF>.<CR><LF>")
				for {
					dl, derr := r.ReadString('\n')
					if derr != nil || strings.TrimSpace(dl) == "." {
						break
					}
				}
				w("250 Queued")
			case up == "QUIT":
				w("221 Bye")
				return
			default:
				w("250 OK")
			}
		}
	}()

	svc := NewService(dbm, nil)
	svc.SetDialContextForTest(func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	})
	enabled := true
	host := "127.0.0.1"
	port := 2525
	tlsMode := TLSModePlain
	user := "alice@corp.example"
	pass := "S3cr3tExchangePass!"
	from := "vibarr@corp.example"
	if _, err := svc.SaveConfig(context.Background(), ConfigPatch{
		Enabled:     &enabled,
		Host:        &host,
		Port:        &port,
		TLSMode:     &tlsMode,
		Username:    &user,
		Password:    &pass,
		FromAddress: &from,
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	res, err := svc.SendTest(context.Background(), "bob@corp.example", "Vibarr")
	<-done
	if err != nil || !res.OK {
		t.Fatalf("SendTest via AUTH LOGIN failed: res=%+v err=%v", res, err)
	}
	if gotUser != user || gotPass != pass {
		t.Fatalf("AUTH LOGIN credentials mismatch: user=%q pass=%q", gotUser, gotPass)
	}

	// 3. Control-character injection rejected in SendRequestStatus Username & SendInvite JoinURL
	if _, err := svc.SendRequestStatus(context.Background(), RequestEmail{
		To: "owner@corp.example", Username: "evil\r\nBcc: spam@evil.test", InstanceName: "Vibarr",
		Title: "Dune", Status: "approved",
	}); err == nil {
		t.Fatal("expected control characters in Username to be rejected")
	}
	if _, err := svc.SendInvite(context.Background(), InviteEmail{
		To: "friend@corp.example", InstanceName: "Vibarr", JoinURL: "https://vibarr.example/#join/abc\r\nX-Inject: 1",
		Role: "member", ExpiresAt: "2026-12-31",
	}); err == nil {
		t.Fatal("expected control characters in JoinURL to be rejected")
	}
}
