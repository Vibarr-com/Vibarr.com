package nntp

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countingServer answers every BODY with a one-line article and counts its open connections.
func countingServer(t *testing.T) (ServerConfig, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var open atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			open.Add(1)
			go func() {
				defer open.Add(-1)
				defer c.Close()
				_, _ = c.Write([]byte("200 ready\r\n"))
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if strings.HasPrefix(line, "BODY") {
						_, _ = c.Write([]byte("222 body\r\nx\r\n.\r\n"))
					}
				}
			}()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return ServerConfig{Host: "127.0.0.1", Port: addr.Port, MaxConns: 4, Timeout: 5 * time.Second}, &open
}

func waitForOpen(t *testing.T, open *atomic.Int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for open.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("server sees %d open connections, want %d", open.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func openTwoIdle(t *testing.T, p *Pool) {
	t.Helper()
	ctx := context.Background()
	a, _, err := p.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := p.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.release(a)
	p.release(b)
}

func TestPoolClosesConnectionsLeftIdleWhileAnotherStaysBusy(t *testing.T) {
	cfg, open := countingServer(t)
	p := NewPool(cfg)
	defer p.Close()
	openTwoIdle(t, p)
	waitForOpen(t, open, 2)

	p.mu.Lock()
	p.idle[0].lastUsed = time.Now().Add(-2 * poolIdleTimeout)
	p.mu.Unlock()

	if _, err := p.FetchBody(context.Background(), "a@b"); err != nil {
		t.Fatal(err)
	}
	waitForOpen(t, open, 1)
	p.mu.Lock()
	got := p.open
	p.mu.Unlock()
	if got != 1 {
		t.Fatalf("pool counts %d connections, want 1", got)
	}
}

func TestPoolClosesIdleConnectionsWhenNothingAsksAgain(t *testing.T) {
	cfg, open := countingServer(t)
	p := NewPool(cfg)
	p.idleTimeout = 40 * time.Millisecond
	defer p.Close()
	openTwoIdle(t, p)
	waitForOpen(t, open, 0)
	p.mu.Lock()
	got := p.open
	p.mu.Unlock()
	if got != 0 {
		t.Fatalf("pool counts %d connections, want 0", got)
	}
	if _, err := p.FetchBody(context.Background(), "a@b"); err != nil {
		t.Fatalf("fetch after idle connections were closed: %v", err)
	}
}
