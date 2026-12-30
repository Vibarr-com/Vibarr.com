package logring

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestRingCapsOversizedEntries(t *testing.T) {
	r := New(4)
	huge := strings.Repeat("é", MaxMsgBytes) // 2 bytes per rune -> 2x the cap
	attrs := map[string]any{"body": strings.Repeat("a", 1<<20), "nested": map[string]any{"k": strings.Repeat("b", 1<<20)}}
	e := r.Append("info", "test", huge, attrs)
	if len(e.Msg) > MaxMsgBytes+32 {
		t.Fatalf("message not capped: %d bytes", len(e.Msg))
	}
	if !strings.HasSuffix(e.Msg, "[truncated]") || !strings.HasPrefix(e.Msg, "é") {
		t.Fatalf("truncation marker / UTF-8 boundary wrong: %q", e.Msg[len(e.Msg)-20:])
	}
	if s, _ := e.Attrs["body"].(string); len(s) > MaxAttrStringBytes+32 {
		t.Fatalf("attr string not capped: %d", len(s))
	}
	if nested, _ := e.Attrs["nested"].(map[string]any); nested == nil || len(nested["k"].(string)) > MaxAttrStringBytes+32 {
		t.Fatalf("nested attr not capped")
	}
	many := map[string]any{}
	for i := 0; i < 100; i++ {
		many[string(rune('A'+i%26))+strings.Repeat("z", i)] = i
	}
	e = r.Append("info", "test", "many attrs", many)
	if len(e.Attrs) > maxAttrsPerEntry+1 {
		t.Fatalf("attr count not capped: %d", len(e.Attrs))
	}
}

func TestShipBackoff(t *testing.T) {
	if shipBackoff(0) != 0 || shipBackoff(1) != 2*time.Second || shipBackoff(3) != 8*time.Second {
		t.Fatalf("unexpected backoff progression")
	}
	if shipBackoff(50) != 60*time.Second {
		t.Fatalf("backoff must cap at 60s")
	}
}

// An unreachable/blackholed log server must never block log callers: Append returns immediately
// even when the shipper is stuck on a slow sink and the queue is full.
func TestUnreachableSinkNeverBlocksLogging(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// Accept but never read/respond -> HTTP sink hangs until its timeout.
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()

	r := New(64)
	m := NewManager(nil, r, t.TempDir())
	defer m.Close()
	m.cfgMu.Lock()
	m.cfg.SinkType = "http_json"
	m.cfg.SinkTarget = "http://" + ln.Addr().String() + "/ingest"
	m.cfgMu.Unlock()

	start := time.Now()
	for i := 0; i < shipQueueCap*3; i++ {
		r.Append("info", "test", "line", nil)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("logging blocked on unreachable sink for %v", el)
	}
	if m.Status().ShipperDrop == 0 {
		t.Fatalf("expected bounded queue to drop entries when sink is stuck")
	}
}
