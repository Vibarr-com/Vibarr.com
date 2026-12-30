package cleanup_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKeptVideosOfARemovedChannelAreNotDuplicates(t *testing.T) {
	_, _, svc, mainDir, _, now := setupDuplicateTestEnv(t)
	old := now.Add(-48 * time.Hour)
	for i, rel := range []string{
		"Creators/foo/2024-01-01 - Weekly News [aaaaaaaaaaa].mkv",
		"Creators/foo/2024-01-02 - Weekly News [bbbbbbbbbbb].mkv",
		"Creators/foo/2024-01-03 - Weekly News [ccccccccccc].mkv",
		"TV/Late Show/Late.Show.2024.01.01.1080p.mkv",
		"TV/Late Show/Late.Show.2024.01.02.1080p.mkv",
	} {
		abs := filepath.Join(mainDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, make([]byte, 100+i), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(abs, old, old); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := svc.AuditDuplicates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range rep.Groups {
		if len(g.Files) > 1 {
			t.Errorf("different videos listed as copies of each other: %+v", g.Files)
		}
		for _, f := range g.Files {
			if filepath.Dir(f.RelPath) == "Creators/foo" {
				t.Errorf("creator video offered for removal: %s", f.RelPath)
			}
		}
	}
}
