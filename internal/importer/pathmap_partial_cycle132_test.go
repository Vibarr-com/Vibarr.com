package importer_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/importer"
)

func TestApplyPathMapsDoubleAndMixedSlashesAndUNC(t *testing.T) {
	maps := []importer.PathMap{
		{Remote: "/downloads//complete", Local: "/data/staging"},
		{Remote: `D:\downloads\complete`, Local: "/mnt/win/staging"},
		{Remote: `\\NAS01\media\downloads`, Local: "/mnt/nas/staging"},
	}

	cases := []struct {
		raw  string
		want string
	}{
		{"/downloads//complete/Movie (2024)/Movie.mkv", "/data/staging/Movie (2024)/Movie.mkv"},
		{`d:\downloads\\complete\Show.S01E01.mkv`, "/mnt/win/staging/Show.S01E01.mkv"},
		{"/downloads/complete/", "/data/staging"},
		{`\\nas01\Media\Downloads\Dune.mkv`, "/mnt/nas/staging/Dune.mkv"},
	}
	for _, tc := range cases {
		got := importer.ApplyPathMaps(tc.raw, maps)
		if filepath.Clean(got) != filepath.Clean(tc.want) {
			t.Errorf("ApplyPathMaps(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestPickVideosWaitsForRsyncAndRcloneTempFiles(t *testing.T) {
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	opt := importer.Options{
		StableFor: 30 * time.Second,
		Now:       func() time.Time { return now },
	}

	tempFiles := []string{
		".Dune.Part.Two.2024.mkv.a1B2c3",
		"Dune.Part.Two.2024.mkv.rclone-tmp",
		"Dune.Part.Two.2024.mkv.downloading",
		"Dune.Part.Two.2024.mkv.inprogress",
	}
	for _, tf := range tempFiles {
		dir := t.TempDir()
		p := filepath.Join(dir, tf)
		if err := os.WriteFile(p, []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Freshly modified 5s ago -> must return StillSettlingError (not ErrNoVideo)
		_ = os.Chtimes(p, now.Add(-5*time.Second), now.Add(-5*time.Second))

		_, err := importer.PickVideos(dir, opt)
		var settle *importer.StillSettlingError
		if !errors.As(err, &settle) {
			t.Errorf("PickVideos(%s): expected StillSettlingError for active temp transfer, got %v", tf, err)
		}
	}
}
