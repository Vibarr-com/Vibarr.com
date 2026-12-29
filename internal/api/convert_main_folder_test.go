package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Conversions run in the main library folder. A request that names a file of another folder must be
// refused, or the main folder's file with the same path would be converted in its place.
func TestConvertRefusesFilesOfOtherLibraryFolders(t *testing.T) {
	e := newRootsEnv(t)
	second := e.addRoot(t, "drive2", "any")
	mainID := ""
	for _, r := range e.list(t).Roots {
		if r.IsMain {
			mainID = r.ID
		}
	}
	if mainID == "" || second == "" || mainID == second {
		t.Fatalf("main %q second %q", mainID, second)
	}

	const rel = "Dune (2021)/Dune (2021).mkv"
	for _, dir := range []string{e.mainDir, filepath.Join(e.base, "drive2")} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("video in "+dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const refusal = "only files in the main library folder can be converted"
	for _, path := range []string{
		"/api/v1/media/transcodes",
		"/api/v1/media/optimizer/enqueue",
		"/api/v1/media/transcodes/dry-run",
		"/api/v1/media/inspect",
	} {
		body := func(rel, root string) map[string]any {
			b := map[string]any{"rel_path": rel, "root_id": root}
			if path != "/api/v1/media/inspect" {
				b["preset_id"] = "1080p-hevc-direct"
			}
			return b
		}
		for _, root := range []string{second, "no-such-folder", "../x"} {
			code, raw := e.do(t, e.owner, "", http.MethodPost, path, body(rel, root))
			if code != http.StatusBadRequest || !strings.Contains(string(raw), refusal) {
				t.Errorf("%s with folder %q: %d %s", path, root, code, raw)
			}
		}
		// The main folder may be named, or left out as before.
		for _, root := range []string{mainID, " " + mainID + " ", ""} {
			code, raw := e.do(t, e.owner, "", http.MethodPost, path, body("missing.mkv", root))
			if code != http.StatusNotFound {
				t.Errorf("%s with folder %q: %d %s", path, root, code, raw)
			}
		}
	}

	if code, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/media/transcodes", nil); code != http.StatusOK || strings.Contains(string(raw), "Dune") {
		t.Errorf("a refused request was queued: %d %s", code, raw)
	}
}

// The picked track numbers belong to the file that was inspected. When another file has taken its place,
// using them would keep or drop the wrong tracks.
func TestConvertRefusesTracksPickedForAnotherVersionOfTheFile(t *testing.T) {
	e := newRootsEnv(t)
	const content = "the newer release"
	if err := os.WriteFile(filepath.Join(e.mainDir, "Dune.mkv"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	const refusal = "changed since it was inspected"
	for _, path := range []string{"/api/v1/media/transcodes", "/api/v1/media/transcodes/dry-run"} {
		for size, refused := range map[int]bool{len(content) + 1: true, len(content): false, 0: false} {
			code, raw := e.do(t, e.owner, "", http.MethodPost, path, map[string]any{
				"rel_path": "Dune.mkv", "preset_id": "no-such-profile", "audio_streams": []int{1}, "expected_size_bytes": size,
			})
			if got := code == http.StatusConflict && strings.Contains(string(raw), refusal); got != refused {
				t.Errorf("%s with size %d: %d %s", path, size, code, raw)
			}
			if !refused && (code != http.StatusBadRequest || !strings.Contains(string(raw), "unsupported preset_id")) {
				t.Errorf("%s with size %d should reach the profile check: %d %s", path, size, code, raw)
			}
		}
	}
}
