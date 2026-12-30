package importer

import (
	"testing"
	"time"
)

func TestRetryNowSkipsTheWaitButKeepsTheAttemptCount(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	svc := New(nil, nil, nil, Config{}, Options{
		Now:             func() time.Time { return now },
		MaxSweepRetries: 3,
		RetryBackoff:    []time.Duration{2 * time.Minute, 5 * time.Minute},
	})

	svc.recordTransientFailure(42)
	if skip, _ := svc.shouldSkipBackoff(42); !skip {
		t.Fatal("a failed import should wait before the next automatic attempt")
	}

	svc.RetryNow(false)
	if skip, wait := svc.shouldSkipBackoff(42); skip {
		t.Fatalf("after a manual retry the import must be attempted at once, still waiting %v", wait)
	}
	if attempts, quarantined := svc.recordTransientFailure(42); attempts != 2 || quarantined {
		t.Fatalf("a manual retry must not reset the attempt count: attempts=%d quarantined=%v", attempts, quarantined)
	}
}

func TestRetryNowForgetsFailuresWhenTheConfigurationChanged(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	svc := New(nil, nil, nil, Config{}, Options{
		Now:             func() time.Time { return now },
		MaxSweepRetries: 3,
		RetryBackoff:    []time.Duration{2 * time.Minute, 5 * time.Minute},
	})

	svc.recordTransientFailure(42)
	svc.recordTransientFailure(42)
	svc.RetryNow(true)

	if skip, _ := svc.shouldSkipBackoff(42); skip {
		t.Fatal("after the folders changed the import must be attempted at once")
	}
	if attempts, quarantined := svc.recordTransientFailure(42); attempts != 1 || quarantined {
		t.Fatalf("failures under the old folders must not count: attempts=%d quarantined=%v", attempts, quarantined)
	}
}
