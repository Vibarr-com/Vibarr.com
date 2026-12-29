package importer

import (
	"path/filepath"
	"testing"
)

func TestNormalizePathMapsAcceptsExtendedNetworkShare(t *testing.T) {
	local := filepath.Join(t.TempDir(), "downloads")
	got, err := NormalizePathMaps([]PathMap{{Remote: `\\?\UNC\nas\share\downloads`, Local: local}})
	if err != nil {
		t.Fatalf("an extended-length network share must be accepted: %v", err)
	}
	if len(got) != 1 || got[0].Remote != "//nas/share/downloads" {
		t.Fatalf("expected //nas/share/downloads, got %+v", got)
	}
	if out := ApplyPathMaps(`\\nas\share\downloads\Movie`, got); out != filepath.Join(local, "Movie") {
		t.Fatalf("saved mapping must translate the client's path, got %q", out)
	}
}
