package nntp

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A server that drips an article a line at a time, each line just inside the read timeout,
// must not hold a connection for as long as it likes.
func TestTrickledBodyGivesUpAfterTheReadTimeout(t *testing.T) {
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.TrickleDelay = 100 * time.Millisecond
		s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultTrickle }
	})
	cfg.Timeout = 400 * time.Millisecond
	p := NewPool(cfg)
	defer p.Close()
	start := time.Now()
	_, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1))
	took := time.Since(start)
	if err == nil {
		t.Fatalf("a body dripped at a few hundred bytes a second was accepted after %s", took)
	}
	if took > 3*time.Second {
		t.Fatalf("dripped body took %s to give up", took)
	}
	if errors.Is(err, ErrArticleNotFound) || errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrTooManyConns) {
		t.Fatalf("slow body misclassified: %v", err)
	}
}

// A slow but steady link keeps its article: progress above the floor extends the deadline.
func TestSlowSteadyBodyStillArrives(t *testing.T) {
	big := nntptest.File{Name: "big.bin", Size: 256 << 10, SegSize: 256 << 10, Seed: 9}
	_, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.AddSet("big", []nntptest.File{big})
		s.TrickleDelay = time.Millisecond
		s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultTrickle }
	})
	cfg.Timeout = 500 * time.Millisecond
	p := NewPool(cfg)
	defer p.Close()
	start := time.Now()
	body, err := p.FetchBody(context.Background(), nntptest.MessageID("big", 0, 1))
	if err != nil {
		t.Fatalf("steady slow body failed after %s: %v", time.Since(start), err)
	}
	if took := time.Since(start); took <= cfg.Timeout {
		t.Fatalf("body arrived in %s, inside one read timeout: the test proves nothing", took)
	}
	dec, err := DecodeYEnc(body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := make([]byte, big.Size)
	if _, err := big.ReadAt(want, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dec.Data, want) {
		t.Fatal("payload differs from what the server posted")
	}
}

// A server that never ends an article is cut off at the article size cap instead of filling memory.
func TestEndlessBodyIsCutOffAtTheArticleCap(t *testing.T) {
	srv, cfg := fakeServer(t, nil, func(s *nntptest.Server) {
		s.Fault = func(string, int, int, int) nntptest.Fault { return nntptest.FaultEndless }
	})
	cfg.Timeout = 10 * time.Second
	p := NewPool(cfg)
	defer p.Close()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	body, err := p.FetchBody(context.Background(), nntptest.MessageID("s", 0, 1))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %d bytes and %v", len(body), err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("endless body took %s to be cut off", took)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if grown := int64(after.HeapInuse) - int64(before.HeapInuse); grown > 8<<20 {
		t.Fatalf("heap still holds %d MiB after the oversized article was refused", grown>>20)
	}
	if got := srv.Stats().TotalConns; got != 1 {
		t.Fatalf("an oversized article must not be asked for again: %d connections", got)
	}
	for deadline := time.Now().Add(5 * time.Second); srv.Stats().CurConns != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d sockets still open after the article was refused", srv.Stats().CurConns)
		}
	}
}
