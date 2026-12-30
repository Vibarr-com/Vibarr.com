package nntp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A provider whose sign-in service is briefly out of order is not a wrong password.
func TestSignInServerFaultIsNotAWrongPassword(t *testing.T) {
	for _, reply := range []string{
		"400 Service temporarily unavailable",
		"403 Internal fault, try again later",
		"503 Authentication backend unavailable",
		"502 Service temporarily unavailable, try again later",
		"500 Server overloaded",
	} {
		t.Run(reply[:3], func(t *testing.T) {
			_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
				s.SignInFault = func(int) string { return reply }
			})
			_, _, err := Dial(context.Background(), cfg)
			if err == nil {
				t.Fatal("sign-in must fail")
			}
			if errors.Is(err, ErrAuthFailed) {
				t.Fatalf("server fault reported as rejected credentials: %v", err)
			}
			if !errors.Is(err, ErrServerUnreachable) {
				t.Fatalf("server fault must count as the server being unavailable, got %v", err)
			}
			msg := FriendlyError(err)
			noPlainGoError(t, msg)
			if strings.Contains(msg, "password") || !strings.Contains(msg, reply) {
				t.Fatalf("message must quote the provider and not blame the password: %s", msg)
			}
		})
	}
}

// A refusal that names the account or the password stays a sign-in failure whatever its code.
func TestSignInRefusalNamingTheAccountStaysASignInFailure(t *testing.T) {
	for _, reply := range []string{
		"481 Authentication failed",
		"482 Authentication rejected",
		"502 Authentication failed",
		"452 Authorization rejected",
		"403 Account suspended",
		"400 Invalid username or password",
		"503 Your account has expired",
	} {
		t.Run(reply, func(t *testing.T) {
			_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
				s.SignInFault = func(int) string { return reply }
			})
			if _, _, err := Dial(context.Background(), cfg); !errors.Is(err, ErrAuthFailed) {
				t.Fatalf("want a sign-in failure, got %v", err)
			}
		})
	}
}

// A sign-in the server cannot process while other connections of the account deliver is read
// as the account's connection limit, like any other refused sign-in.
func TestSignInFaultWhileOthersDeliverIsTheConnectionLimit(t *testing.T) {
	srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.SignInFault = func(attempt int) string {
			if attempt > 2 {
				return "503 No free slots on this backend"
			}
			return ""
		}
	})
	cfg.MaxConns = 4
	p := NewPool(cfg)
	defer p.Close()
	errs := make(chan error, 16)
	for part := 1; part <= 16; part++ {
		go func(part int) {
			body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part))
			if err == nil {
				_, err = DecodeYEnc(body)
			}
			errs <- err
		}(part)
	}
	for i := 0; i < 16; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("article failed although two connections deliver: %v", err)
		}
	}
	if configured, allowed := p.Limits(); configured != 4 || allowed < 1 || allowed > 2 {
		t.Fatalf("pool should have settled at the 2 connections the server accepts, got %d of %d", allowed, configured)
	}
	if got := srv.Stats().PeakConns; got > 4 {
		t.Fatalf("pool opened %d sockets with 4 configured", got)
	}
}

// A refusal that shuts the client out is a verdict on the account, not a fault to wait out.
func TestSignInRefusalThatShutsTheClientOutStaysASignInFailure(t *testing.T) {
	for _, reply := range []string{
		"403 Forbidden",
		"400 Your address is banned",
		"403 Access not permitted",
		"503 Unknown user",
	} {
		t.Run(reply, func(t *testing.T) {
			_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
				s.SignInFault = func(int) string { return reply }
			})
			if _, _, err := Dial(context.Background(), cfg); !errors.Is(err, ErrAuthFailed) {
				t.Fatalf("want a sign-in failure, got %v", err)
			}
		})
	}
}
