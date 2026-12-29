package importer

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestScanStagingHealthDockerPathMapProtectionNASPruneAndSplitZIP(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	dl := downloads.NewService(dbm)
	now := time.Now().UTC()
	oldTime := now.Add(-2 * time.Hour)

	// 1. Active Docker-mapped download folder containing an unextracted archive:
	// DB stores Docker remote path "/downloads/complete/movies/ActiveDockerPack/video.mkv"
	// while host path is stageDir/movies/ActiveDockerPack/. Must be marked Active (NOT cleanable)!
	activeDir := filepath.Join(stageDir, "movies", "ActiveDockerPack")
	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activeArch := filepath.Join(activeDir, "pack.rar")
	if err := os.WriteFile(activeArch, bytes.Repeat([]byte("R"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(activeArch, oldTime, oldTime)

	ctx := context.Background()
	item, err := dl.CreateDownload(ctx, "Unrelated.Display.Title", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET staging_path = ? WHERE id = ?", "/downloads/complete/movies/ActiveDockerPack/video.mkv", item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Sibling failed unpack under the same generic "movies" category MUST remain cleanable
	// (generic category dir "movies" must NOT mark sibling failed folders as active!).
	siblingFail := filepath.Join(stageDir, "movies", "_FAILED_StaleJob")
	if err := os.MkdirAll(siblingFail, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingFail, "junk.bin"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(siblingFail, "junk.bin"), oldTime, oldTime)
	_ = os.Chtimes(siblingFail, oldTime, oldTime)

	// 3. NAS metadata dirs (@eaDir, $RECYCLE.BIN, Samples) containing corrupt/tiny files MUST be pruned cleanly.
	for _, rel := range []string{"@eaDir/thumb.mkv", "$RECYCLE.BIN/corrupt.mp4", "Samples/movie-sample.mkv"} {
		p := filepath.Join(stageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("not-a-video"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, oldTime, oldTime)
	}

	// 4. Split ZIP archive missing .z02 and .zip MUST surface as missing_volumes.
	splitZipDir := filepath.Join(stageDir, "BrokenSplitZip")
	if err := os.MkdirAll(splitZipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"release.z01", "release.z03"} {
		p := filepath.Join(splitZipDir, fn)
		if err := os.WriteFile(p, bytes.Repeat([]byte("Z"), 2048), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, oldTime, oldTime)
	}

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
		PathMaps: func(context.Context) []PathMap {
			return []PathMap{{Remote: "/downloads/complete", Local: stageDir}}
		},
	}, Options{StableFor: 0, Now: func() time.Time { return now }})

	rep, err := imp.ScanStagingHealth(ctx, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatalf("ScanStagingHealth: %v", err)
	}

	byRel := map[string]StagingFinding{}
	for _, f := range rep.Findings {
		if strings.HasPrefix(f.RelPath, "@eaDir") || strings.HasPrefix(f.RelPath, "$RECYCLE.BIN") || strings.HasPrefix(f.RelPath, "Samples") {
			t.Fatalf("NAS/sample dir should have been pruned, got finding %+v", f)
		}
		byRel[f.RelPath] = f
	}

	activeFinding, ok := byRel["movies/ActiveDockerPack"]
	if !ok {
		t.Fatalf("expected finding for movies/ActiveDockerPack, got %+v", rep.Findings)
	}
	if !activeFinding.Active || activeFinding.Cleanable {
		t.Fatalf("Docker-mapped active folder must be Active=true Cleanable=false, got %+v", activeFinding)
	}

	sibFinding, ok := byRel["movies/_FAILED_StaleJob"]
	if !ok {
		t.Fatalf("expected finding for movies/_FAILED_StaleJob, got %+v", rep.Findings)
	}
	if sibFinding.Active || !sibFinding.Cleanable {
		t.Fatalf("sibling failed folder under movies/ should be Active=false Cleanable=true, got %+v", sibFinding)
	}

	zipFinding, ok := byRel["BrokenSplitZip"]
	if !ok || zipFinding.Kind != "missing_volumes" || !strings.Contains(zipFinding.Detail, ".z02") || !strings.Contains(zipFinding.Detail, ".zip") {
		t.Fatalf("expected missing_volumes mentioning .z02 and .zip, got %+v", zipFinding)
	}
}
