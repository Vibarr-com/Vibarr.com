package logring

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// A loop whose line differs only by a counter, an id or a port must not flood either.
func TestFailingLoopWithChangingNumbersDoesNotFloodLogs(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repeatNow = func() time.Time { return now }
	defer func() { repeatNow = time.Now }()

	var buf bytes.Buffer
	ring := New(DefaultCapacity)
	lg := slog.New(NewSlogHandler(slog.NewTextHandler(&buf, nil), ring))

	lg.Info("server started")
	for i := 0; i < 6000; i++ {
		lg.Error(fmt.Sprintf("segment %d failed", i), "attempt", i,
			"err", errors.New(fmt.Sprintf("dial tcp 10.1.1.1:%d: connection refused", 40000+i%9000)),
			"id", fmt.Sprintf("%08x-req", i*7919))
		now = now.Add(10 * time.Millisecond)
	}
	if lines := strings.Count(buf.String(), "segment "); lines > 150 {
		t.Fatalf("%d console lines in one minute for one failing loop", lines)
	}
	if ring.Count() > 160 {
		t.Fatalf("ring holds %d entries for one failing loop", ring.Count())
	}
	if got := ring.List("", "server started", 0, 10); len(got) != 1 {
		t.Fatal("the flood pushed earlier lines out of the ring")
	}
	now = now.Add(2 * time.Minute)
	lg.Error("segment 6000 failed", "attempt", 6000, "err", errors.New("dial tcp 10.1.1.1:40001: connection refused"), "id", "0000aaaa-req")
	if !strings.Contains(buf.String(), "repeated_times_hidden=") {
		t.Fatal("hidden lines are not reported")
	}
}

func TestSeasonImportKeepsEveryLine(t *testing.T) {
	var buf bytes.Buffer
	lg := slog.New(NewSlogHandler(slog.NewTextHandler(&buf, nil), New(256)))
	for ep := 1; ep <= 24; ep++ {
		lg.Info(fmt.Sprintf("imported Some.Show.S01E%02d.1080p.mkv", ep), "episode", ep)
	}
	if got := strings.Count(buf.String(), "imported Some.Show"); got != 24 {
		t.Fatalf("%d of 24 import lines kept", got)
	}
}
