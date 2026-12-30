package bridge

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
)

type fakeInfo struct{}

func (fakeInfo) Name() string       { return "f" }
func (fakeInfo) Size() int64        { return 1 }
func (fakeInfo) Mode() fs.FileMode  { return 0 }
func (fakeInfo) ModTime() time.Time { return time.Time{} }
func (fakeInfo) IsDir() bool        { return false }
func (fakeInfo) Sys() any           { return nil }

func fakeResolver(roots []string, files map[string]bool, manual []PathMapping) (*resolver, *int) {
	var lr []LibraryRoot
	for _, r := range roots {
		lr = append(lr, LibraryRoot{ID: r, MainID: roots[0], Path: r})
	}
	res := newResolver(lr, manual)
	calls := 0
	res.stat = func(p string) (os.FileInfo, error) {
		calls++
		if files[filepath.ToSlash(p)] {
			return fakeInfo{}, nil
		}
		return nil, errors.New("not found")
	}
	return res, &calls
}

func TestResolverFindsFilesUnderOtherPaths(t *testing.T) {
	files := map[string]bool{
		"/mnt/media/movies/Sintel (2010)/Sintel.mkv": true,
		"/mnt/media/movies/Spring (2019)/Spring.mkv": true,
		"/srv/tv/Show/Season 01/Show - S01E01.mkv":   true,
	}
	res, _ := fakeResolver([]string{"/mnt/media", "/srv/tv"}, files, []PathMapping{{From: `D:\TV`, To: "/srv/tv"}})

	root, rel, ok := res.resolve("/movies", "/movies/Sintel (2010)/Sintel.mkv")
	if !ok || root.Path != "/mnt/media" || rel != "movies/Sintel (2010)/Sintel.mkv" {
		t.Fatalf("auto-detect = %v %q %v", root, rel, ok)
	}
	if got := res.vibarrPathFor("/movies"); got != "/mnt/media/movies" {
		t.Fatalf("learned folder = %q", got)
	}
	if _, rel, ok := res.resolve("/movies", "/movies/Spring (2019)/Spring.mkv"); !ok || rel != "movies/Spring (2019)/Spring.mkv" {
		t.Fatalf("second file through learned mapping: %q %v", rel, ok)
	}
	if root, rel, ok := res.resolve(`D:\TV`, `d:\tv\Show\Season 01\Show - S01E01.mkv`); !ok || root.Path != "/srv/tv" || rel != "Show/Season 01/Show - S01E01.mkv" {
		t.Fatalf("windows mapping = %v %q %v", root, rel, ok)
	}
	for _, bad := range []string{"/movies/../etc/passwd", "relative/file.mkv", ""} {
		if _, _, ok := res.resolve("/movies", bad); ok {
			t.Fatalf("%q resolved", bad)
		}
	}
}

func TestResolverStopsGuessingForFoldersItCannotSee(t *testing.T) {
	res, calls := fakeResolver([]string{"/a", "/b"}, map[string]bool{}, nil)
	for i := 0; i < 500; i++ {
		if _, _, ok := res.resolve("/hidden", "/hidden/Title "+string(rune('A'+i%26))+"/file.mkv"); ok {
			t.Fatal("resolved a file that does not exist")
		}
	}
	if *calls > 200 {
		t.Fatalf("%d disk checks for 500 invisible files; auto-detection should give up", *calls)
	}
}

func TestMatchProfile(t *testing.T) {
	var profiles []arrQualityProfile
	raw := `[
	 {"id":1,"name":"Any","cutoff":1,"items":[{"quality":{"id":1,"resolution":480},"allowed":true},{"quality":{"id":19,"resolution":2160},"allowed":true}]},
	 {"id":2,"name":"SD","cutoff":1,"items":[{"quality":{"id":1,"resolution":480},"allowed":true}]},
	 {"id":3,"name":"HD-720p","cutoff":4,"items":[{"quality":{"id":4,"resolution":720},"allowed":true}]},
	 {"id":4,"name":"HD - 720p/1080p","cutoff":1001,"items":[{"id":1001,"name":"WEB 1080p","allowed":true,"items":[{"quality":{"id":3,"resolution":1080}}]},{"quality":{"id":4,"resolution":720},"allowed":true}]},
	 {"id":5,"name":"Ultra-HD","cutoff":31,"items":[{"quality":{"id":31,"resolution":2160,"source":"bluray","modifier":"remux"},"allowed":true}]},
	 {"id":6,"name":"4K WEB","cutoff":18,"items":[{"quality":{"id":18,"resolution":2160,"source":"webdl"},"allowed":true}]},
	 {"id":7,"name":"My Family Profile","cutoff":1,"items":[]}
	]`
	if err := json.Unmarshal([]byte(raw), &profiles); err != nil {
		t.Fatal(err)
	}
	vibarr := append(decision.BuiltinProfiles(), decision.IntentProfile{ID: "family", Name: "My Family Profile"})
	want := []string{"any", "any", "1080p-direct", "1080p-direct", "2160p-dv-remux", "4k-web-compact", "family"}
	for i, p := range profiles {
		if got := matchProfile(p, vibarr); got != want[i] {
			t.Errorf("%s -> %s, want %s", p.Name, got, want[i])
		}
	}
}
