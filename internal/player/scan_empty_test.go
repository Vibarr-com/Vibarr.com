package player_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

// An empty library folder, or one whose videos are all filtered out, lists as [] and never null.
func TestScanOfAnEmptyLibraryFolderIsAnEmptyList(t *testing.T) {
	empty := t.TempDir()
	withVideo := t.TempDir()
	if err := os.WriteFile(filepath.Join(withVideo, "clip.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func() ([]player.MediaFile, error){
		"empty folder": func() ([]player.MediaFile, error) { return player.ScanLibraryAllowed(empty, 200, nil) },
		"nothing allowed": func() ([]player.MediaFile, error) {
			return player.ScanLibraryAllowed(withVideo, 200, func(string) bool { return false })
		},
	}
	for name, scan := range cases {
		files, err := scan()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if raw, _ := json.Marshal(files); string(raw) != "[]" {
			t.Errorf("%s lists as %s, want []", name, raw)
		}
	}
}
