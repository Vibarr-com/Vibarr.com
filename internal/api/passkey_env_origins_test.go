package api

import (
	"slices"
	"sync"
	"testing"
)

func TestPasskeyTrustedOriginsSurvivesOneBadEnvEntry(t *testing.T) {
	t.Setenv("VIBARR_TRUSTED_ORIGINS", "https://vibarr.example.com, not-a-valid-origin, https://media.example.org")

	hs := newHostingState("", "")
	origins := hs.allTrustedOrigins()
	if !slices.Contains(origins, "https://vibarr.example.com") {
		t.Fatalf("expected valid origin https://vibarr.example.com to survive bad sibling entry, got %v", origins)
	}
	if !slices.Contains(origins, "https://media.example.org") {
		t.Fatalf("expected valid origin https://media.example.org to survive bad sibling entry, got %v", origins)
	}
}

func TestAllTrustedOriginsConcurrentNoDataRace(t *testing.T) {
	t.Setenv("VIBARR_TRUSTED_ORIGINS", "https://env.example.org")

	hs := newHostingState("", "")
	// Give saved TrustedOrigins spare capacity so a naive append would race on its backing array.
	saved := make([]string, 1, 4)
	saved[0] = "https://saved.example.com"
	hs.cfg.TrustedOrigins = saved

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := hs.allTrustedOrigins()
			if len(got) != 2 || got[0] != "https://saved.example.com" || got[1] != "https://env.example.org" {
				t.Errorf("unexpected origins: %v", got)
			}
		}()
	}
	wg.Wait()
}
