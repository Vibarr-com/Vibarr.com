package iptv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// liveUpstream serves a transport stream that sends one burst and then, when stall is set, goes
// silent while keeping the connection open. released is closed once the upstream request ends.
func liveUpstream(t *testing.T, stall bool) (*httptest.Server, chan struct{}) {
	t.Helper()
	released := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(released)
		w.Header().Set("Content-Type", "video/mp2t")
		chunk := make([]byte, 188*64)
		for i := range chunk {
			chunk[i] = 0x47
		}
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			if stall {
				<-r.Context().Done()
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}))
	t.Cleanup(up.Close)
	return up, released
}

func proxyFront(t *testing.T, svc *Service, upstream string) *httptest.Server {
	t.Helper()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.ServeStream(w, r, StreamTarget{ID: 1, URL: upstream + "/live/1.ts"})
	}))
	t.Cleanup(front.Close)
	return front
}

// Leaving a channel must free the provider connection at once: providers count connections.
func TestProxyReleasesUpstreamWhenViewerLeaves(t *testing.T) {
	svc, _ := newTestService(t)
	up, released := liveUpstream(t, false)
	front := proxyFront(t, svc, up.URL)

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/s/1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 188*8)); err != nil {
		t.Fatalf("no stream data: %v", err)
	}
	cancel()
	_ = resp.Body.Close()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider connection stayed open after the viewer left")
	}
}

// A provider that goes silent mid-stream must not hold the viewer and its connection forever.
func TestProxyEndsStalledUpstream(t *testing.T) {
	svc, _ := newTestService(t)
	svc.streamStall = 300 * time.Millisecond
	up, released := liveUpstream(t, true)
	front := proxyFront(t, svc, up.URL)

	resp, err := http.Get(front.URL + "/s/1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan int64, 1)
	go func() {
		n, _ := io.Copy(io.Discard, resp.Body)
		done <- n
	}()
	select {
	case n := <-done:
		if n == 0 {
			t.Fatal("the data sent before the stall never reached the viewer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a silent provider kept the viewer's stream open")
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the stalled provider connection was not closed")
	}
}

// A provider that answers and then never sends a byte gets a clear error instead of an endless wait.
func TestProxyReportsUpstreamSilentFromTheStart(t *testing.T) {
	svc, _ := newTestService(t)
	svc.streamStall = 300 * time.Millisecond
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	front := proxyFront(t, svc, up.URL)

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(front.URL + "/s/1")
	if err != nil {
		t.Fatalf("a silent provider kept the viewer waiting: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", resp.StatusCode)
	}
}
