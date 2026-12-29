package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openSafetyImporter(t *testing.T, now time.Time) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(nil, nil, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{
		StableFor: 60 * time.Second,
		Now:       func() time.Time { return now },
	})
	return svc, stageDir
}

func makeValidRAR5Header() []byte {
	b := make([]byte, 128)
	copy(b, []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00})
	return b
}

func TestScanStagingHealthNeverTargetsMixedCategoryDir(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)
	svc, stageDir := openSafetyImporter(t, now)

	catDir := filepath.Join(stageDir, "custom-cat")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A healthy loose video file in the same custom category directory alongside a broken archive set.
	videoPath := filepath.Join(catDir, "Healthy.Movie.2025.mkv")
	if err := os.WriteFile(videoPath, makeValidMKV(16<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(videoPath, old, old)

	p1 := filepath.Join(catDir, "Broken.part01.rar")
	p3 := filepath.Join(catDir, "Broken.part03.rar")
	for _, p := range []string{p1, p3} {
		if err := os.WriteFile(p, makeValidRAR5Header(), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}

	rep, err := svc.ScanStagingHealth(context.Background(), "")
	if err != nil {
		t.Fatalf("ScanStagingHealth: %v", err)
	}
	var mv *StagingFinding
	for i := range rep.Findings {
		if rep.Findings[i].Kind == "missing_volumes" {
			mv = &rep.Findings[i]
			break
		}
	}
	if mv == nil {
		t.Fatalf("expected missing_volumes finding, got %+v", rep.Findings)
	}
	if mv.IsDir {
		t.Fatalf("expected file-level finding when category dir contains unrelated video, got dir finding %q", mv.RelPath)
	}
	if mv.RelPath != "custom-cat/Broken.part01.rar" {
		t.Fatalf("expected finding to target broken archive custom-cat/Broken.part01.rar, got %q", mv.RelPath)
	}
}

func TestScanStagingHealthTargetsExactBrokenArchiveSet(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)
	svc, stageDir := openSafetyImporter(t, now)

	completeDir := filepath.Join(stageDir, "complete")
	if err := os.MkdirAll(completeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Healthy A.rar sorts alphabetically before broken B.part01.rar + B.part03.rar.
	healthyA := filepath.Join(completeDir, "A.rar")
	brokenB1 := filepath.Join(completeDir, "B.part01.rar")
	brokenB3 := filepath.Join(completeDir, "B.part03.rar")
	for _, p := range []string{healthyA, brokenB1, brokenB3} {
		if err := os.WriteFile(p, makeValidRAR5Header(), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}

	rep, err := svc.ScanStagingHealth(context.Background(), "")
	if err != nil {
		t.Fatalf("ScanStagingHealth: %v", err)
	}
	var mv *StagingFinding
	for i := range rep.Findings {
		if rep.Findings[i].Kind == "missing_volumes" {
			mv = &rep.Findings[i]
			break
		}
	}
	if mv == nil {
		t.Fatalf("expected missing_volumes finding, got %+v", rep.Findings)
	}
	if mv.IsDir {
		t.Fatalf("expected file-level finding in complete/, got dir finding %q", mv.RelPath)
	}
	if mv.RelPath != "complete/B.part01.rar" {
		t.Fatalf("expected finding to target broken set complete/B.part01.rar (not healthy complete/A.rar), got %q", mv.RelPath)
	}
}

func TestRemoveUpgradeLeftoversCtxStopsOnCancel(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "Movie.mkv.vibarr.import.abcdef012345.tmp")
	if err := os.WriteFile(tmp, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(tmp, old, old)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	RemoveUpgradeLeftoversCtx(ctx, dir, time.Now().Add(-24*time.Hour))

	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("expected cancelled RemoveUpgradeLeftoversCtx to leave file untouched, got err=%v", err)
	}
}
