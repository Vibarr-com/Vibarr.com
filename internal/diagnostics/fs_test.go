package diagnostics_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/diagnostics"
)

func TestValidatePathAndBrowseDirs(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "staging")
	media := filepath.Join(tmp, "media")

	// Missing path returns warn before creation
	v1 := diagnostics.ValidatePath(staging, "", false)
	if v1.Exists || v1.Status != "warn" {
		t.Fatalf("expected warn for missing folder, got %+v", v1)
	}

	// Creating both paths verifies writable + atomic hardlinks
	v2 := diagnostics.ValidatePath(staging, "", true)
	if !v2.Valid || !v2.Writable {
		t.Fatalf("expected valid writable staging folder, got %+v", v2)
	}
	v3 := diagnostics.ValidatePath(media, staging, true)
	if !v3.Valid || v3.HardlinkOK == nil || !*v3.HardlinkOK {
		t.Fatalf("expected verified hardlink between paired folders, got %+v", v3)
	}

	// Relative path rejected
	vRel := diagnostics.ValidatePath("relative/path", "", false)
	if vRel.Valid || vRel.Status != "error" {
		t.Fatalf("expected error for relative path, got %+v", vRel)
	}

	// Directory browser lists created subdirectories
	br := diagnostics.BrowseDirs(tmp)
	if len(br.Dirs) != 2 {
		t.Fatalf("expected 2 dirs in tmp, got %+v", br.Dirs)
	}
}

func TestValidatePathConcurrentHardlinkProbeAndSymlinkBrowse(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()

	var wg sync.WaitGroup
	var fails atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := diagnostics.ValidatePath(a, b, false)
			if !r.Valid || !r.Writable || r.HardlinkOK == nil || !*r.HardlinkOK {
				fails.Add(1)
			}
		}()
	}
	wg.Wait()
	if fails.Load() > 0 {
		t.Fatalf("concurrent ValidatePath had %d false failures", fails.Load())
	}
	for _, dir := range []string{a, b} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".vibarr_") {
				t.Fatalf("leftover probe file %q in %s", e.Name(), dir)
			}
		}
	}

	// BrowseDirs lists symlinked directories (e.g. Unraid/Docker /data -> /mnt/user/data)
	root := t.TempDir()
	target := filepath.Join(root, "real_media")
	_ = os.MkdirAll(target, 0o755)
	link := filepath.Join(root, "linked_media")
	if err := os.Symlink(target, link); err == nil {
		br := diagnostics.BrowseDirs(root)
		foundLink := false
		for _, d := range br.Dirs {
			if d.Name == "linked_media" {
				foundLink = true
			}
		}
		if !foundLink {
			t.Fatalf("expected BrowseDirs to include symlinked folder linked_media, got %+v", br.Dirs)
		}
	}
}
