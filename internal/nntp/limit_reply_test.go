package nntp

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestConnectionLimitSentAsSignInRefusal(t *testing.T) {
	for _, reply := range []string{
		"481 Too many connections for your account",
		"482 Connection limit reached",
	} {
		_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
			s.MaxConns = 1
			s.LimitAfterAuth = true
			s.LimitReply = reply
		})
		first, _, err := Dial(context.Background(), cfg)
		if err != nil {
			t.Fatalf("first connection should be allowed: %v", err)
		}
		_, _, err = Dial(context.Background(), cfg)
		_ = first.Close()
		if !errors.Is(err, ErrTooManyConns) || errors.Is(err, ErrAuthFailed) {
			t.Fatalf("%q must be ErrTooManyConns, got %v", reply, err)
		}
	}
}

func TestPoolKeepsWorkingWhenLimitComesAsSignInRefusal(t *testing.T) {
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.MaxConns = 2
		s.LimitAfterAuth = true
		s.LimitReply = "481 Too many connections for your account"
		s.BodyDelay = 2 * time.Millisecond
	})
	cfg.MaxConns = 6
	p := NewPool(cfg)
	p.retryDelay = time.Millisecond
	defer p.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 60)
	for i := 0; i < 60; i++ {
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
		t.Fatalf("fetch failed although two connections work: %v", err)
	}
}

func TestRealBadPasswordStaysAuthFailure(t *testing.T) {
	_, cfg := fakeServer(t, nil, nil)
	cfg.Password = "nope"
	if _, _, err := Dial(context.Background(), cfg); !errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrTooManyConns) {
		t.Fatalf("bad password must stay ErrAuthFailed, got %v", err)
	}
}

func TestSignInLockoutIsNotAConnectionLimit(t *testing.T) {
	for _, tc := range []struct {
		code int
		msg  string
	}{
		{481, "Too many failed logins, connection closed"},
		{482, "Too many failed login attempts, connection closed"},
		{481, "Authentication failed: too many connections from wrong password"},
	} {
		if isConnLimitResponse(tc.code, tc.msg) {
			t.Errorf("%d %q read as a connection limit", tc.code, tc.msg)
		}
	}
	for _, tc := range []struct {
		code int
		msg  string
	}{
		{481, "Too many connections"},
		{482, "Connection limit reached"},
	} {
		if !isConnLimitResponse(tc.code, tc.msg) {
			t.Errorf("%d %q not read as a connection limit", tc.code, tc.msg)
		}
	}
}
