package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// Episodes that sort after a thousand films still reach Shuffle TV.
func TestShuffleTVReachesFilesPastTheFirstThousand(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	mediaDir := t.TempDir()
	if err := h.s.writeGeneralSettings(t.Context(), map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatal(err)
	}
	add := func(rel string) {
		t.Helper()
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 1001 {
		add(fmt.Sprintf("Movies/Film.%04d.mkv", i))
	}
	for i := range 5 {
		add(fmt.Sprintf("TV/Some Show/Some.Show.S01E%02d.mkv", i+1))
	}

	r := httptest.NewRequest(http.MethodGet, "/api/v1/player/shuffle-tv", nil)
	var movies, episodes int
	for _, it := range h.s.loadPlayableShuffleItems(r, &auth.User{ID: 1, Username: "admin", Role: "owner"}) {
		if it.mediaType == "tv" {
			episodes++
		} else {
			movies++
		}
	}
	if movies != 1001 || episodes != 5 {
		t.Fatalf("got %d films and %d episodes, want 1001 and 5", movies, episodes)
	}
}
