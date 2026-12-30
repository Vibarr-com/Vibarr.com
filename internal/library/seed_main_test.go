package library

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The first seed must not probe the folder while it holds the database write transaction: a
// hung share would stall every other write.
func TestFirstSeedProbesTheFolderOutsideTheWriteTransaction(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	orig := rootMountDevHook
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	rootMountDevHook = func(dir string) (string, bool, error) {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
		return orig(dir)
	}
	t.Cleanup(func() { rootMountDevHook = orig })

	seedDone := make(chan error, 1)
	go func() { seedDone <- fx.svc.EnsureSeeded(ctx) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the seed never reached the folder probe")
	}
	wrote := make(chan error, 1)
	go func() {
		wrote <- fx.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			_, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'x', 2020, ?, ?)", now, now)
			return err
		})
	}()
	blocked := false
	select {
	case err := <-wrote:
		if err != nil {
			t.Errorf("unrelated write: %v", err)
		}
	case <-time.After(3 * time.Second):
		blocked = true
	}
	close(release)
	if err := <-seedDone; err != nil {
		t.Fatal(err)
	}
	if blocked {
		<-wrote
		t.Fatal("an unrelated database write waited behind the first-seed folder probe")
	}
	if _, err := os.Stat(filepath.Join(fx.main, rootMarkerFilename)); err != nil {
		t.Fatalf("the seeded main folder has no marker: %v", err)
	}
}

// Pointing the main folder at a new path records the new folder's device and gives it a marker.
func TestMainPathChangeRecordsTheNewDeviceAndWritesTheMarker(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	orig := rootMountDevHook
	t.Cleanup(func() { rootMountDevHook = orig })
	oldMain := fx.main
	newMain := fx.mkdir("media-new")
	rootMountDevHook = func(dir string) (string, bool, error) {
		switch dir {
		case oldMain:
			return "dev-old", true, nil
		case newMain:
			return "dev-new", true, nil
		}
		return orig(dir)
	}
	if err := fx.svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	main, err := fx.svc.MainRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fx.addRoot("disk2", KindAny)

	fx.main = newMain
	if err := fx.svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	var path, dev string
	if err := fx.dbm.Main.QueryRow("SELECT path, COALESCE(mount_dev_id, '') FROM library_roots WHERE is_main = 1").Scan(&path, &dev); err != nil {
		t.Fatal(err)
	}
	if path != newMain {
		t.Fatalf("main path = %q, want %q", path, newMain)
	}
	if dev != "dev-new" {
		t.Errorf("mount_dev_id = %q after the main folder moved to a folder on device dev-new", dev)
	}
	if _, serr := os.Stat(filepath.Join(newMain, rootMarkerFilename)); serr != nil {
		t.Errorf("no marker in the new main folder: %v", serr)
	}
	if !fx.svc.VerifyRootMounted(ctx, string(main.ID), newMain) {
		t.Errorf("the new main folder does not verify as mounted")
	}
}
