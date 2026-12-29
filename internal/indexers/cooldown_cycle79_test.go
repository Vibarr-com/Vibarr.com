package indexers

import (
	"testing"
	"time"
)

func TestIsCooldownActiveHandlesVariableWidthRFC3339Nano(t *testing.T) {
	// ".1Z" vs ".101Z": raw ASCII string compare wrongly thinks ".1Z" > ".101Z",
	// which would keep an expired cooldown active for up to 1s.
	now := time.Date(2026, 12, 12, 11, 30, 0, 101_000_000, time.UTC)
	pastShort := time.Date(2026, 12, 12, 11, 30, 0, 100_000_000, time.UTC).Format(time.RFC3339Nano)
	futureFixed := time.Date(2026, 12, 12, 11, 30, 0, 102_000_000, time.UTC).Format(indexerTimeFormat)

	if isCooldownActive(pastShort, now) {
		t.Fatalf("expired short RFC3339Nano cooldown %q should NOT be active at %v", pastShort, now)
	}
	if !isCooldownActive(futureFixed, now) {
		t.Fatalf("future cooldown %q SHOULD be active at %v", futureFixed, now)
	}
	if isCooldownActive("", now) || isCooldownActive("garbage", now) {
		t.Fatal("empty or corrupt cooldown must not block indexer")
	}
}
