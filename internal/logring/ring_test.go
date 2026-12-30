package logring_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/vibarr/vibarr/internal/logring"
)

func TestRingWrapsAtCapacityAndAfterSeq(t *testing.T) {
	r := logring.New(2000)
	for i := 0; i < 2050; i++ {
		r.Append("info", "test", "line", map[string]any{"i": i})
	}
	all := r.List("", "", 0, 2000)
	if len(all) != 2000 {
		t.Fatalf("expected 2000 entries after wrap, got %d", len(all))
	}
	if all[0].Seq != 51 || all[len(all)-1].Seq != 2050 {
		t.Fatalf("unexpected seq range: first=%d last=%d", all[0].Seq, all[len(all)-1].Seq)
	}

	tail := r.List("", "", 2045, 50)
	if len(tail) != 5 || tail[0].Seq != 2046 || tail[4].Seq != 2050 {
		t.Fatalf("unexpected AfterSeq slice: %+v", tail)
	}
}

func TestSubscriberSlowDoesNotBlockAndSlogMirror(t *testing.T) {
	r := logring.New(100)
	ch, cancel := r.Subscribe()
	defer cancel()

	// Fill subscriber buffer (128) and keep appending — must never block!
	for i := 0; i < 300; i++ {
		r.Append("warn", "worker", "slow test", nil)
	}
	if len(ch) == 0 {
		t.Fatalf("expected subscriber to receive entries")
	}

	logger := slog.New(logring.NewSlogHandler(nil, r))
	logger.ErrorContext(context.Background(), "webhook delivery failed", "host", "discord.com")
	errs := r.List("error", "discord.com", 0, 10)
	if len(errs) != 1 || errs[0].Level != "error" || errs[0].Msg != "webhook delivery failed" {
		t.Fatalf("unexpected slog error entry: %+v", errs)
	}
}
