package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
)

func TestReplaceOriginalSafelyRefusesStaleBakAndClobber(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Movie.mkv")
	tmp := filepath.Join(dir, ".Movie.vibarr.tmp.1.mp4")
	dstMP4 := filepath.Join(dir, "Movie.mp4")
	bak := src + ".vibarr.bak"

	if err := os.WriteFile(src, []byte("original-mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("encoded-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-existing .vibarr.bak must be refused and left completely intact.
	if err := os.WriteFile(bak, []byte("precious-backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceOriginalSafely(src, tmp, dstMP4); err == nil {
		t.Fatal("expected error when stale .vibarr.bak exists")
	}
	gotBak, err := os.ReadFile(bak)
	if err != nil || string(gotBak) != "precious-backup" {
		t.Fatalf("stale .vibarr.bak was altered or deleted: data=%q err=%v", string(gotBak), err)
	}
	_ = os.Remove(bak)

	// 2. Existing unrelated Movie.mp4 must NOT be clobbered on .mkv -> .mp4 replace.
	if err := os.WriteFile(dstMP4, []byte("existing-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceOriginalSafely(src, tmp, dstMP4); err == nil {
		t.Fatal("expected error when target extension file already exists")
	}
	gotMP4, err := os.ReadFile(dstMP4)
	if err != nil || string(gotMP4) != "existing-mp4" {
		t.Fatalf("existing dstMP4 was clobbered: data=%q err=%v", string(gotMP4), err)
	}
	_ = os.Remove(dstMP4)

	// 3. Clean replace succeeds, removes .bak, and places new file at dstMP4.
	if err := replaceOriginalSafely(src, tmp, dstMP4); err != nil {
		t.Fatalf("expected clean replace to succeed, got %v", err)
	}
	gotNew, err := os.ReadFile(dstMP4)
	if err != nil || string(gotNew) != "encoded-mp4" {
		t.Fatalf("expected encoded-mp4 at dstMP4, got %q err=%v", string(gotNew), err)
	}
	if _, err := os.Stat(bak); !os.IsNotExist(err) {
		t.Fatalf("expected .bak cleaned after clean replace")
	}
}

func TestReconcileTranscodesOnBootRestoresSurvivingBak(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(mediaDir, "Movies", "Test.mkv")
	bak := src + ".vibarr.bak"
	if err := os.WriteFile(bak, []byte("surviving-original"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	_, err = dbm.Main.ExecContext(ctx,
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-12-11T00:00:00Z')",
		`"`+filepath.ToSlash(mediaDir)+`"`,
	)
	if err != nil {
		t.Fatal(err)
	}

	store := media.NewTranscodeStore(dbm)
	eng := NewEngine(dbm, jobs.NewQueue(dbm), events.NewBus(dbm), nil, nil, nil, dir)
	eng.SetTranscoder(store, media.Runner{})

	tj, err := store.Create(ctx, "Movies/Test.mkv", "1080p-hevc-direct", "auto", media.StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.MarkRunning(ctx, tj.ID, "libx265", "Movies/Test.mp4")

	eng.ReconcileTranscodesOnBoot(ctx)

	got, err := os.ReadFile(src)
	if err != nil || string(got) != "surviving-original" {
		t.Fatalf("expected boot reconcile to restore surviving .vibarr.bak to %s, got %q err=%v", src, string(got), err)
	}
	if _, err := os.Stat(bak); !os.IsNotExist(err) {
		t.Fatalf("expected .vibarr.bak renamed away after restore")
	}
}
