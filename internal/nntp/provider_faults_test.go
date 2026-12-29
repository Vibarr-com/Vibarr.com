package nntp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func fakeServer(t *testing.T, tlsCfg *tls.Config, configure func(*nntptest.Server)) (*nntptest.Server, ServerConfig) {
	t.Helper()
	srv := nntptest.New()
	srv.User, srv.Pass = "user", "pass"
	srv.AddSet("s", []nntptest.File{
		{Name: "a.bin", Size: 200 << 10, SegSize: 8 << 10, Seed: 7},
		{Name: "b.bin", Size: 64 << 10, SegSize: 8 << 10, Seed: 8},
	})
	if configure != nil {
		configure(srv)
	}
	addr, err := srv.Start("127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatalf("start fake NNTP: %v", err)
	}
	t.Cleanup(srv.Close)
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	return srv, ServerConfig{
		Host: host, Port: port, TLS: tlsCfg != nil, Username: "user", Password: "pass",
		MaxConns: 4, Timeout: 2 * time.Second,
	}
}

func wantPart(t *testing.T, srv *nntptest.Server, body []byte, file, part int) {
	t.Helper()
	dec, err := DecodeYEnc(body)
	if err != nil {
		t.Fatalf("decode part %d: %v", part, err)
	}
	f := srv.Files("s")[file]
	want := make([]byte, 8<<10)
	n, _ := f.ReadAt(want, int64(part-1)*int64(8<<10))
	if !bytes.Equal(dec.Data, want[:n]) {
		t.Fatalf("part %d payload differs from what the server posted", part)
	}
}

func noPlainGoError(t *testing.T, msg string) {
	t.Helper()
	for _, raw := range []string{"dial tcp", "x509:", "tls:", "i/o timeout", "EOF", "connection reset by peer", "read tcp", "remote error"} {
		if strings.Contains(msg, raw) {
			t.Fatalf("user-facing message still contains raw Go error text %q: %s", raw, msg)
		}
	}
}

func TestTLSWithAuthFetchesArticles(t *testing.T) {
	cert, pool, err := nntptest.SelfSignedCert("127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	srv, cfg := fakeServer(t, &tls.Config{Certificates: []tls.Certificate{cert}}, nil)
	cfg.tlsRootCAs = pool
	p := NewPool(cfg)
	defer p.Close()
	for part := 1; part <= 25; part++ {
		body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part))
		if err != nil {
			t.Fatalf("fetch part %d over TLS: %v", part, err)
		}
		wantPart(t, srv, body, 0, part)
	}
	if st := srv.Stats(); st.TotalConns != 1 {
		t.Fatalf("sequential fetches should reuse one socket, server saw %d", st.TotalConns)
	}
}

func TestDialFailuresAreUnreachableAndPlainEnglish(t *testing.T) {
	expired, expiredPool, _ := nntptest.SelfSignedCert("127.0.0.1", time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour))
	valid, _, _ := nntptest.SelfSignedCert("127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	otherHost, otherPool, _ := nntptest.SelfSignedCert("news.example.invalid", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))

	cases := []struct {
		name  string
		setup func(t *testing.T) ServerConfig
		want  string
	}{
		{"expired certificate", func(t *testing.T) ServerConfig {
			_, cfg := fakeServer(t, &tls.Config{Certificates: []tls.Certificate{expired}}, nil)
			cfg.tlsRootCAs = expiredPool
			return cfg
		}, "certificate has expired"},
		{"untrusted certificate", func(t *testing.T) ServerConfig {
			_, cfg := fakeServer(t, &tls.Config{Certificates: []tls.Certificate{valid}}, nil)
			return cfg
		}, "could not verify"},
		{"certificate for another host", func(t *testing.T) ServerConfig {
			_, cfg := fakeServer(t, &tls.Config{Certificates: []tls.Certificate{otherHost}}, nil)
			cfg.tlsRootCAs = otherPool
			return cfg
		}, "different server name"},
		{"SSL switched on for a plain port", func(t *testing.T) ServerConfig {
			_, cfg := fakeServer(t, nil, nil)
			cfg.TLS = true
			return cfg
		}, "563"},
		{"accepts but never greets", func(t *testing.T) ServerConfig {
			_, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.NoGreeting = true })
			cfg.Timeout = 300 * time.Millisecond
			return cfg
		}, "did not answer in time"},
		{"nothing listening", func(t *testing.T) ServerConfig {
			ln, _ := net.Listen("tcp", "127.0.0.1:0")
			_, portStr, _ := net.SplitHostPort(ln.Addr().String())
			_ = ln.Close()
			port, _ := strconv.Atoi(portStr)
			return ServerConfig{Host: "127.0.0.1", Port: port, Timeout: time.Second}
		}, "refused the connection"},
		{"unknown host name", func(t *testing.T) ServerConfig {
			return ServerConfig{Host: "no-such-host.invalid", Port: 119, Timeout: 2 * time.Second}
		}, "could not be found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.setup(t)
			start := time.Now()
			_, _, err := Dial(context.Background(), cfg)
			if err == nil {
				t.Fatal("expected dial to fail")
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("dial took %s; it must give up within the configured timeout", time.Since(start))
			}
			if !errors.Is(err, ErrServerUnreachable) {
				t.Fatalf("dial-stage failure must be ErrServerUnreachable, got %v", err)
			}
			if errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrArticleNotFound) {
				t.Fatalf("dial-stage failure misreported as auth/missing: %v", err)
			}
			msg := FriendlyError(err)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("friendly message %q should mention %q (raw: %v)", msg, tc.want, err)
			}
			noPlainGoError(t, msg)

			// The Test button shows this error text directly.
			_, _, terr := TestConnection(context.Background(), cfg)
			if terr == nil || !errors.Is(terr, ErrServerUnreachable) {
				t.Fatalf("TestConnection should keep the cause, got %v", terr)
			}
			noPlainGoError(t, terr.Error())
		})
	}
}

func TestAuthAndConnectionLimitReplies(t *testing.T) {
	for _, code := range []int{481, 482} {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.AuthFailCode = code })
		cfg.Password = "wrong-secret"
		_, _, err := Dial(context.Background(), cfg)
		if !errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrServerUnreachable) {
			t.Fatalf("%d must be ErrAuthFailed only, got %v", code, err)
		}
		msg := FriendlyError(err)
		if !strings.Contains(msg, "username or password") || !strings.Contains(msg, strconv.Itoa(code)) {
			t.Fatalf("auth message should name the login and quote the provider reply: %q", msg)
		}
		if strings.Contains(msg, "wrong-secret") || strings.Contains(err.Error(), "wrong-secret") {
			t.Fatalf("password leaked into error: %q / %v", msg, err)
		}
	}
	for _, afterAuth := range []bool{false, true} {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.MaxConns = 1; s.LimitAfterAuth = afterAuth })
		first, _, err := Dial(context.Background(), cfg)
		if err != nil {
			t.Fatalf("first connection should be allowed: %v", err)
		}
		_, _, err = Dial(context.Background(), cfg)
		_ = first.Close()
		if !errors.Is(err, ErrTooManyConns) || errors.Is(err, ErrAuthFailed) {
			t.Fatalf("502 (afterAuth=%v) must be ErrTooManyConns, got %v", afterAuth, err)
		}
		if msg := FriendlyError(err); !strings.Contains(msg, "Max Simultaneous Connections") {
			t.Fatalf("connection-limit message should name the setting: %q", msg)
		}
	}
}

func TestPoolNeverExceedsConfiguredConnections(t *testing.T) {
	srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.BodyDelay = 2 * time.Millisecond })
	cfg.MaxConns = 3
	p := NewPool(cfg)
	defer p.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1+i%25)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("fetch failed: %v", err)
	}
	if st := srv.Stats(); st.PeakConns > 3 || st.TotalConns > 3 {
		t.Fatalf("pool configured for 3 connections opened peak=%d total=%d", st.PeakConns, st.TotalConns)
	}
	p.Close()
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().CurConns != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := srv.Stats().CurConns; n != 0 {
		t.Fatalf("%d sockets still open after Pool.Close", n)
	}
}

func TestPoolRecoversFromProviderHiccups(t *testing.T) {
	t.Run("idle timeout 400 then reconnect", func(t *testing.T) {
		srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.IdleTimeout = 80 * time.Millisecond })
		p := NewPool(cfg)
		defer p.Close()
		for round := 1; round <= 3; round++ {
			body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, round))
			if err != nil {
				t.Fatalf("round %d after idle disconnect: %v", round, err)
			}
			wantPart(t, srv, body, 0, round)
			time.Sleep(160 * time.Millisecond)
		}
	})
	t.Run("missing article keeps the socket", func(t *testing.T) {
		srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.Fault = func(set string, file, part, attempt int) nntptest.Fault {
				if part%2 == 0 {
					return nntptest.FaultMissing
				}
				return nntptest.FaultNone
			}
		})
		p := NewPool(cfg)
		defer p.Close()
		for part := 1; part <= 10; part++ {
			_, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part))
			if part%2 == 0 && !errors.Is(err, ErrArticleNotFound) {
				t.Fatalf("part %d: want ErrArticleNotFound, got %v", part, err)
			}
			if part%2 == 1 && err != nil {
				t.Fatalf("part %d: %v", part, err)
			}
		}
		if st := srv.Stats(); st.TotalConns != 1 {
			t.Fatalf("430 replies must not cost a reconnect, server saw %d sockets", st.TotalConns)
		}
	})
	t.Run("stall mid-body hits the read deadline", func(t *testing.T) {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultStall }
		})
		cfg.Timeout = 250 * time.Millisecond
		p := NewPool(cfg)
		defer p.Close()
		start := time.Now()
		_, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1))
		if err == nil {
			t.Fatal("stalled body must fail")
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("stalled body took %s to give up", time.Since(start))
		}
		if errors.Is(err, ErrArticleNotFound) || errors.Is(err, ErrServerUnreachable) {
			t.Fatalf("stall misclassified: %v", err)
		}
	})
	t.Run("reset mid-body is not a missing article", func(t *testing.T) {
		srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.Fault = func(_ string, _ int, _ int, attempt int) nntptest.Fault {
				if attempt == 1 {
					return nntptest.FaultReset
				}
				return nntptest.FaultNone
			}
		})
		p := NewPool(cfg)
		defer p.Close()
		_, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1))
		if err == nil || errors.Is(err, ErrArticleNotFound) {
			t.Fatalf("first attempt should fail with a transport error, got %v", err)
		}
		body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1))
		if err != nil {
			t.Fatalf("retry after reset: %v", err)
		}
		wantPart(t, srv, body, 0, 1)
	})
}

func TestArticleLevelCorruptionIsDetected(t *testing.T) {
	for _, tc := range []struct {
		fault nntptest.Fault
		want  error
	}{
		{nntptest.FaultCRC, ErrCRCMismatch},
		{nntptest.FaultWrongSize, ErrMalformedYEnc},
	} {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.Fault = func(string, int, int, int) nntptest.Fault { return tc.fault }
		})
		p := NewPool(cfg)
		body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 2))
		p.Close()
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		if _, derr := DecodeYEnc(body); !errors.Is(derr, tc.want) {
			t.Fatalf("fault %d: want %v, got %v", tc.fault, tc.want, derr)
		}
	}
	// Foreign article: valid yEnc for another file must be rejected by the segment guard.
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultForeign }
	})
	p := NewPool(cfg)
	defer p.Close()
	body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	part, err := DecodeYEnc(body)
	if err != nil {
		t.Fatalf("foreign article is internally valid, decode failed: %v", err)
	}
	if verr := ValidateYEncSegment(part, 3, "a.bin", 200<<10); !errors.Is(verr, ErrArticleMismatch) {
		t.Fatalf("foreign article not rejected: %v (%s)", verr, fmt.Sprint(part.Name))
	}
}

func TestCancelInterruptsBlockedReads(t *testing.T) {
	t.Run("stalled body", func(t *testing.T) {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultStall }
		})
		cfg.Timeout = 30 * time.Second
		p := NewPool(cfg)
		defer p.Close()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		if _, err := p.FetchBody(ctx, nntptest.MessageID("s", 0, 1)); err == nil {
			t.Fatal("cancelled fetch must fail")
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("cancel took %s to stop a stalled read", took)
		}
	})
	t.Run("server that never greets", func(t *testing.T) {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) { s.NoGreeting = true })
		cfg.Timeout = 30 * time.Second
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		if _, _, err := Dial(ctx, cfg); err == nil {
			t.Fatal("cancelled dial must fail")
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("cancel took %s to stop a silent greeting", took)
		}
	})
}

func TestSignInLostOnPooledConnectionIsRetriedOnFreshOne(t *testing.T) {
	srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.Fault = func(_ string, _ int, part, attempt int) nntptest.Fault {
			if part == 2 && attempt == 1 {
				return nntptest.FaultAuth
			}
			return nntptest.FaultNone
		}
	})
	p := NewPool(cfg)
	defer p.Close()
	for part := 1; part <= 3; part++ {
		body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part))
		if err != nil {
			t.Fatalf("part %d: %v", part, err)
		}
		wantPart(t, srv, body, 0, part)
	}
	if st := srv.Stats(); st.TotalConns != 2 {
		t.Fatalf("want one reconnect after the 480 reply, server saw %d sockets", st.TotalConns)
	}
}

func TestConnectionLostDuringSignInIsNotBadCredentials(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			_, _ = c.Write([]byte("200 hello\r\n"))
			buf := make([]byte, 256)
			_, _ = c.Read(buf) // AUTHINFO USER
			_ = c.Close()
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	_, _, err = Dial(context.Background(), ServerConfig{Host: host, Port: port, Username: "u", Password: "p", Timeout: 2 * time.Second})
	if !errors.Is(err, ErrServerUnreachable) || errors.Is(err, ErrAuthFailed) {
		t.Fatalf("a dropped connection is not a rejected password: %v", err)
	}
}

func TestPoolSettlesAtTheConnectionCountTheServerAllows(t *testing.T) {
	for _, afterAuth := range []bool{false, true} {
		srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.MaxConns = 3
			s.LimitAfterAuth = afterAuth
			s.BodyDelay = 2 * time.Millisecond
		})
		cfg.MaxConns = 8
		p := NewPool(cfg)
		var wg sync.WaitGroup
		errs := make(chan error, 200)
		for i := 0; i < 200; i++ {
			wg.Add(1)
			go func(part int) {
				defer wg.Done()
				if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part)); err != nil {
					errs <- err
				}
			}(i%25 + 1)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("afterAuth=%v: fetch failed although three connections work: %v", afterAuth, err)
		}
		st := srv.Stats()
		if st.PeakTransfers != 3 {
			t.Fatalf("afterAuth=%v: want 3 transfers at once, saw %d", afterAuth, st.PeakTransfers)
		}
		if st.Rejected502 > 5 {
			t.Fatalf("afterAuth=%v: pool kept knocking after being refused (%d refusals)", afterAuth, st.Rejected502)
		}
		if configured, allowed := p.Limits(); configured != 8 || allowed != 3 {
			t.Fatalf("afterAuth=%v: Limits() = %d, %d; want 8, 3", afterAuth, configured, allowed)
		}
		p.Close()
	}
}

func TestPoolReportsRefusalWhenNoConnectionWorks(t *testing.T) {
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultConnLimit }
	})
	p := NewPool(cfg)
	p.retryDelay = time.Millisecond
	defer p.Close()
	if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1)); !errors.Is(err, ErrTooManyConns) {
		t.Fatalf("want ErrTooManyConns, got %v", err)
	}
}
