package nntp

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestSignInRefusalNamingTooManyConnectionsIsALimit(t *testing.T) {
	for _, msg := range []string{"Authentication failed (too many connections)", "Auth failed: connection limit reached"} {
		if !isConnLimitResponse(481, msg) {
			t.Errorf("481 %q should be read as a connection limit", msg)
		}
	}
	for _, msg := range []string{"Authentication failed", "Invalid username or password", "Too many failed logins, connection closed"} {
		if isConnLimitResponse(481, msg) {
			t.Errorf("481 %q must stay a sign-in failure", msg)
		}
	}
}

// A provider that answers the extra connection with a plain "481 Authentication failed" must not
// stop a pool whose other connections with the same account work.
func TestPoolKeepsWorkingWhenTheLimitIsWordedAsAFailedSignIn(t *testing.T) {
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.MaxConns = 2
		s.LimitAfterAuth = true
		s.LimitReply = "481 Authentication failed"
		s.BodyDelay = 2 * time.Millisecond
	})
	cfg.MaxConns = 6
	p := NewPool(cfg)
	p.retryDelay = time.Millisecond
	defer p.Close()
	if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1)); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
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

// deadServer accepts connections and closes them at once, counting each one.
func deadServer(t *testing.T) (ServerConfig, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return ServerConfig{Host: host, Port: port, MaxConns: 4, Timeout: 2 * time.Second}, &accepted
}

func waitCount(t *testing.T, c *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for c.Load() < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := c.Load(); got != want {
		t.Fatalf("server saw %d connection(s), want %d", got, want)
	}
}

func TestPoolRestsADeadServerWithGrowingPauses(t *testing.T) {
	cfg, accepted := deadServer(t)
	p := NewPool(cfg)
	defer p.Close()
	clock := time.Now()
	p.now = func() time.Time { return clock }
	ctx := context.Background()

	for i := 0; i < poolFailThreshold; i++ {
		if _, err := p.FetchBody(ctx, "a@b"); !errors.Is(err, ErrServerUnreachable) {
			t.Fatalf("attempt %d: want unreachable, got %v", i+1, err)
		}
	}
	waitCount(t, accepted, poolFailThreshold)
	if p.RestingUntil().IsZero() {
		t.Fatal("the pool should rest after repeated failures")
	}

	start := time.Now()
	for i := 0; i < 20; i++ {
		if _, err := p.FetchBody(ctx, "a@b"); !errors.Is(err, ErrServerUnreachable) {
			t.Fatalf("a resting pool should fail at once with the same kind of error, got %v", err)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatalf("a resting pool must not wait on the server: took %s", time.Since(start))
	}
	waitCount(t, accepted, poolFailThreshold)

	clock = clock.Add(poolRestBase + time.Millisecond)
	_, _ = p.FetchBody(ctx, "a@b")
	waitCount(t, accepted, poolFailThreshold+1)
	if rest := p.RestingUntil().Sub(clock); rest != 2*poolRestBase {
		t.Fatalf("the next pause should double, got %s", rest)
	}
}

func TestPoolRestsAfterRepeatedWrongPasswords(t *testing.T) {
	srv, cfg := fakeServer(t, nil, nil)
	cfg.Password = "wrong"
	p := NewPool(cfg)
	defer p.Close()
	st := &Stats{}
	p.SetStats(st)
	for i := 0; i < poolFailThreshold+5; i++ {
		if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1)); !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("attempt %d: want a sign-in failure, got %v", i+1, err)
		}
	}
	if got := srv.Stats().AuthFails; got != poolFailThreshold {
		t.Fatalf("the server should be asked to sign in %d times before the pool rests, got %d", poolFailThreshold, got)
	}
	if got := st.Snapshot().AuthErrors; got != poolFailThreshold+5 {
		t.Fatalf("every refused request counts as a sign-in error, got %d", got)
	}
}

func TestPoolSuccessEndsTheRest(t *testing.T) {
	_, cfg := fakeServer(t, nil, nil)
	p := NewPool(cfg)
	defer p.Close()
	p.mu.Lock()
	p.failStreak = poolFailThreshold - 1
	p.mu.Unlock()
	if _, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1)); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	streak := p.failStreak
	p.mu.Unlock()
	if streak != 0 || !p.RestingUntil().IsZero() {
		t.Fatalf("a working connection should clear the failure count, got %d", streak)
	}
}

func TestStatsCountWhatTheServerDelivered(t *testing.T) {
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.Fault = func(set string, file, part, attempt int) nntptest.Fault {
			if part == 4 {
				return nntptest.FaultMissing
			}
			return nntptest.FaultNone
		}
	})
	p := NewPool(cfg)
	defer p.Close()
	st := &Stats{}
	p.SetStats(st)
	var want int64
	for part := 1; part <= 4; part++ {
		body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, part))
		if part == 4 {
			if !errors.Is(err, ErrArticleNotFound) {
				t.Fatalf("part 4 should be missing, got %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		want += int64(len(body))
	}
	snap := st.Snapshot()
	if snap.ArticlesOK != 3 || snap.ArticlesMissing != 1 || snap.BytesDownloaded != want || snap.AuthErrors != 0 || snap.ConnectionErrors != 0 {
		t.Fatalf("unexpected counts: %+v (want %d bytes)", snap, want)
	}
	if snap.AvgBytesPerSec <= 0 {
		t.Fatalf("speed should be measured: %+v", snap)
	}
	var nilStats *Stats
	if (nilStats.Snapshot() != StatsSnapshot{}) {
		t.Fatal("a nil Stats reads as empty")
	}
}
