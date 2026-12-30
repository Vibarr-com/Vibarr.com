package api

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/player"
)

// Reloading Shuffle TV, by one viewer or many, walks the library once, and each viewer
// still gets only what they may watch.
func TestShuffleTVWalksTheLibraryOnceForRepeatedCalls(t *testing.T) {
	var scans atomic.Int32
	real := scanShuffleRoot
	scanShuffleRoot = func(root string, limit int, allow func(string) bool) ([]player.MediaFile, error) {
		scans.Add(1)
		time.Sleep(50 * time.Millisecond)
		return real(root, limit, allow)
	}
	t.Cleanup(func() { scanShuffleRoot = real })

	h := newLocalFeaturesHarness(t)
	_, kidMovieID := seedShuffleLibrary(t, h)
	if _, err := h.s.db.Main.ExecContext(t.Context(), "INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) SELECT id, ?, '2026-01-01T00:00:00Z' FROM users WHERE role = 'kid'", kidMovieID); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if rec := h.do(h.mem1Token, http.MethodGet, "/api/v1/player/shuffle-tv", ""); rec.Code != http.StatusOK {
				t.Errorf("shuffle-tv = %d", rec.Code)
			}
		})
	}
	wg.Wait()
	rec := h.do(h.kidToken, http.MethodGet, "/api/v1/player/pick-tonight", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Spy Chase") ||
		!strings.Contains(rec.Body.String(), "Magical Cartoon Friends") {
		t.Fatalf("kid pick-tonight = %d %s", rec.Code, rec.Body.String())
	}
	if n := scans.Load(); n != 1 {
		t.Fatalf("library walked %d times for 5 calls, want 1", n)
	}
}

func TestShuffleScanIsForgottenAfterItsLifetime(t *testing.T) {
	var scans atomic.Int32
	real, ttl := scanShuffleRoot, shuffleScanTTL
	scanShuffleRoot = func(string, int, func(string) bool) ([]player.MediaFile, error) {
		scans.Add(1)
		return []player.MediaFile{{RelPath: "Movies/A.mkv"}}, nil
	}
	shuffleScanTTL = 10 * time.Millisecond
	t.Cleanup(func() { scanShuffleRoot, shuffleScanTTL = real, ttl })

	root := filepath.Join(t.TempDir(), "library")
	if got := shuffleRootFiles(t.Context(), root, nil); len(got) != 1 {
		t.Fatalf("got %d files, want 1", len(got))
	}
	for deadline := time.Now().Add(5 * time.Second); scans.Load() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("an old scan is still used")
		}
		shuffleRootFiles(t.Context(), root, nil)
	}
}
