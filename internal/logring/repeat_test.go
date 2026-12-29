package logring

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestFailingPollLoopDoesNotFloodLogs(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repeatNow = func() time.Time { return now }
	defer func() { repeatNow = time.Now }()

	var buf bytes.Buffer
	ring := New(5000)
	lg := slog.New(NewSlogHandler(slog.NewTextHandler(&buf, nil), ring)).With("client", "box")

	// A client that is down, polled every 5 seconds for one hour.
	for i := 0; i < 720; i++ {
		lg.Warn("download client unreachable", "err", errors.New("dial tcp 10.1.1.1:8080: connection refused"))
		if i%60 == 0 {
			lg.Info("other work", "n", i)
		}
		now = now.Add(5 * time.Second)
	}
	lines := strings.Count(buf.String(), "download client unreachable")
	if lines > 30 {
		t.Fatalf("%d console lines for one failing client in an hour", lines)
	}
	if lines < 6 {
		t.Fatalf("only %d lines: the failure must stay visible", lines)
	}
	if !strings.Contains(buf.String(), "repeated_times_hidden=") {
		t.Fatalf("hidden repeats are not reported:\n%s", buf.String())
	}
	if got := strings.Count(buf.String(), "other work"); got != 12 {
		t.Fatalf("distinct lines were hidden: %d of 12", got)
	}
	if ring.Count() > 50 {
		t.Fatalf("ring holds %d entries", ring.Count())
	}
}
