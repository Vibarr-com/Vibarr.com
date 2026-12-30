package importer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPickVideosStalePreallocatedZeroFileFailsAsCorruptInsteadOfLooping(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	vid := filepath.Join(dir, "Broken.Movie.2025.1080p.mkv")
	// 128 KiB all-zero pre-allocated/truncated file
	if err := os.WriteFile(vid, make([]byte, 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}

	opt := Options{
		StableFor:          60 * time.Second,
		VerifyMediaHeaders: true,
		MinVideoBytes:      1024,
		Now:                func() time.Time { return now },
	}

	// 1. Fresh (10m old) zero-filled file still waits safely as StillSettlingError.
	freshTime := now.Add(-10 * time.Minute)
	_ = os.Chtimes(vid, freshTime, freshTime)
	_, err := PickVideos(dir, opt)
	var settling *StillSettlingError
	if !errors.As(err, &settling) {
		t.Fatalf("expected fresh zero-filled file to return StillSettlingError, got %v", err)
	}

	// 2. Stale (>2h old) zero-filled file fails cleanly as ErrCorruptMedia so Sweep stops looping forever.
	staleTime := now.Add(-3 * time.Hour)
	_ = os.Chtimes(vid, staleTime, staleTime)
	_, err = PickVideos(dir, opt)
	if !errors.Is(err, ErrCorruptMedia) {
		t.Fatalf("expected stale (>2h) zero-filled file to return ErrCorruptMedia, got %v", err)
	}
}
