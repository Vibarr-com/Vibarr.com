package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The privacy section must name every host Vibarr contacts without being asked to.
func TestReadmeNamesEveryDefaultConnection(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n## Privacy and outbound connections\n")
	if !ok {
		t.Fatal("README.md has no privacy section")
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	if strings.Contains(section, "does not check for updates") {
		t.Error("README.md says Vibarr does not check for updates, but it does by default")
	}
	for _, want := range []string{"`vibarr.com`", "`github.com`", "`itunes.apple.com`", "Check for Updates"} {
		if !strings.Contains(section, want) {
			t.Errorf("the privacy section does not mention %s", want)
		}
	}
}
