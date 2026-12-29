package downloads_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestPathToBFS(t *testing.T) {
	hops, ok := downloads.PathTo("grabbed", "imported")
	if !ok || len(hops) != 4 || hops[3] != "imported" {
		t.Fatalf("grabbed->imported: ok=%v hops=%v", ok, hops)
	}
	if _, ok := downloads.PathTo("failed", "imported"); ok {
		t.Fatal("failed->imported must be disallowed")
	}
	if _, ok := downloads.PathTo("blocked", "imported"); ok {
		t.Fatal("blocked->imported must be disallowed")
	}
}
