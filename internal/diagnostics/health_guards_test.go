package diagnostics

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestStagingMediaOverlapDetection(t *testing.T) {
	base := t.TempDir()
	mediaDir := filepath.Join(base, "media")
	stagingDir := filepath.Join(base, "downloads")
	nestedStaging := filepath.Join(mediaDir, "incoming")
	nestedMedia := filepath.Join(stagingDir, "library")
	for _, d := range []string{mediaDir, stagingDir, nestedStaging, nestedMedia} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if res := checkStagingMediaOverlap(stagingDir, mediaDir); res == nil || res.Status != "ok" {
		t.Fatalf("separate sibling dirs = %+v, want ok", res)
	}
	if res := checkStagingMediaOverlap(mediaDir, mediaDir); res == nil || res.Status != "error" {
		t.Fatalf("identical dirs = %+v, want error", res)
	}
	if res := checkStagingMediaOverlap(nestedStaging, mediaDir); res == nil || res.Status != "error" {
		t.Fatalf("staging inside media = %+v, want error", res)
	}
	if res := checkStagingMediaOverlap(stagingDir, nestedMedia); res == nil || res.Status != "error" {
		t.Fatalf("media inside staging = %+v, want error", res)
	}
}

func TestMountWritableAndClockSanityChecks(t *testing.T) {
	dir := t.TempDir()
	if res := checkMountWritable("Media Library Mount", dir); res == nil || res.Status != "ok" {
		t.Fatalf("writable dir = %+v, want ok", res)
	}
	missing := filepath.Join(dir, "unmounted_nas")
	if res := checkMountWritable("Media Library Mount", missing); res == nil || res.Status != "error" {
		t.Fatalf("missing mount = %+v, want error", res)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()

	// Pre-2025 clock triggers error.
	if res := checkSystemClock(ctx, dbm, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); res.Status != "error" {
		t.Fatalf("pre-2025 clock = %+v, want error", res)
	}

	// Clock behind recorded DB activity triggers warn.
	futureTS := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'clock_test', '"ok"', ?)`, futureTS)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res := checkSystemClock(ctx, dbm, time.Now().UTC()); res.Status != "warn" {
		t.Fatalf("behind-DB clock = %+v, want warn", res)
	}
}

func TestConcurrentMountProbeSharesSingleFlight(t *testing.T) {
	dir := t.TempDir()
	orig := mountWritableSyncFn
	defer func() { mountWritableSyncFn = orig }()

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	mountWritableSyncFn = func(name, d string) *CheckResult {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return &CheckResult{Name: name, Status: "ok", Detail: "mounted"}
	}

	var wg sync.WaitGroup
	var res1, res2 *CheckResult
	wg.Add(2)
	go func() {
		defer wg.Done()
		res1 = checkMountWritable("Media Library Mount", dir)
	}()
	<-started
	go func() {
		defer wg.Done()
		res2 = checkMountWritable("Staging Mount", dir)
	}()
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()

	if res1 == nil || res1.Status != "ok" || res1.Name != "Media Library Mount" {
		t.Fatalf("caller 1 = %+v, want ok with Media Library Mount", res1)
	}
	if res2 == nil || res2.Status != "ok" || res2.Name != "Staging Mount" {
		t.Fatalf("caller 2 = %+v, want ok with Staging Mount", res2)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("underlying probe calls = %d, want 1", got)
	}
}
