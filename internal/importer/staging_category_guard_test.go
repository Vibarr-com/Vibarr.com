package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makePlainZip(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("sample archive payload"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStagingCleanupNeverDeletesCategoryDirOrParentWithSubdirs(t *testing.T) {
	ctx := context.Background()
	staging := t.TempDir()
	media := t.TempDir()
	cfgDir := t.TempDir()

	// Create staging/complete/stray.zip alongside a sibling download folder staging/complete/KeepMovie/movie.mkv.
	completeDir := filepath.Join(staging, "complete")
	keepDir := filepath.Join(completeDir, "KeepMovie")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	strayZip := filepath.Join(completeDir, "stray.zip")
	makePlainZip(t, strayZip)
	keepFile := filepath.Join(keepDir, "movie.mkv")
	if err := os.WriteFile(keepFile, makeValidMKV(int(MinPlayableVideoBytes)+1024), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also create a non-category parent folder with a stray archive AND a child folder.
	parentDir := filepath.Join(staging, "mixed_parent")
	childDir := filepath.Join(parentDir, "ImportantSubdir")
	if err := os.MkdirAll(childDir, 0o755); err != nil {
		t.Fatal(err)
	}
	parentZip := filepath.Join(parentDir, "loose.zip")
	makePlainZip(t, parentZip)
	childFile := filepath.Join(childDir, "episode.mkv")
	if err := os.WriteFile(childFile, makeValidMKV(int(MinPlayableVideoBytes)+1024), 0o644); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().UTC().Add(-2 * time.Hour)
	for _, p := range []string{strayZip, keepFile, parentZip, childFile} {
		_ = os.Chtimes(p, oldTime, oldTime)
	}

	svc := New(nil, nil, nil, Config{
		MediaDir:   func(context.Context) string { return media },
		StagingDir: func(context.Context) string { return staging },
	}, Options{
		StableFor: 15 * time.Minute,
		Now:       func() time.Time { return time.Now().UTC() },
	})

	rep, err := svc.ScanStagingHealth(ctx, cfgDir)
	if err != nil {
		t.Fatalf("ScanStagingHealth: %v", err)
	}

	var ids []string
	for _, f := range rep.Findings {
		if f.RelPath == "complete" || f.RelPath == "mixed_parent" {
			t.Fatalf("category or parent folder with subdirs must never be a finding target: %+v", f)
		}
		if f.IsDir {
			t.Fatalf("unexpected directory finding: %+v", f)
		}
		if f.Kind == "unextracted_archive" && f.Cleanable {
			ids = append(ids, f.ID)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("expected 2 cleanable file findings (complete/stray.zip and mixed_parent/loose.zip), got %+v", rep.Findings)
	}

	dryRun := false
	res, err := svc.StagingCleanup(ctx, cfgDir, StagingCleanupInput{
		IDs:    ids,
		DryRun: &dryRun,
		Mode:   "delete",
	})
	if err != nil {
		t.Fatalf("StagingCleanup: %v", err)
	}
	if res.ActedCount != 2 {
		t.Fatalf("expected 2 stray archives deleted, got %+v", res)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("sibling download inside complete/ must survive cleanup: %v", err)
	}
	if _, err := os.Stat(childFile); err != nil {
		t.Fatalf("child folder inside mixed_parent/ must survive cleanup: %v", err)
	}
	if _, err := os.Stat(strayZip); !os.IsNotExist(err) {
		t.Fatalf("expected complete/stray.zip removed")
	}
	if _, err := os.Stat(parentZip); !os.IsNotExist(err) {
		t.Fatalf("expected mixed_parent/loose.zip removed")
	}
}

func TestSameFileOrContentRespectsCancelledContext(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.bin")
	b := filepath.Join(dir, "b.bin")
	payload := bytes.Repeat([]byte{0xAB}, 256<<10)
	if err := os.WriteFile(a, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if sameFileOrContent(cancelled, a, b) {
		t.Fatalf("expected cancelled context to abort sameFileOrContent")
	}
	if !sameFileOrContent(context.Background(), a, b) {
		t.Fatalf("expected active context to confirm identical files")
	}
}

func TestLockDownloadPrunesIdleEntries(t *testing.T) {
	svc := New(nil, nil, nil, Config{}, Options{})
	unlock := svc.lockDownload(42)
	unlock()
	svc.perIDMu.Lock()
	n := len(svc.perID)
	svc.perIDMu.Unlock()
	if n != 0 {
		t.Fatalf("expected idle perID lock entry pruned after unlock, got %d entries", n)
	}
}
