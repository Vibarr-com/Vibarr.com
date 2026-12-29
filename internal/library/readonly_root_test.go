package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func readOnlyRootWithFilm(t *testing.T, fx *fixture, name string) (dir, rel string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	dir = fx.mkdir(name)
	rel = "Movies/Film (2020)/Film (2020).mkv"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return dir, rel
}

// A folder Vibarr cannot write to can never hold the identity marker. Until something is
// cataloged from it, it must still count as mounted so the first scan can run.
func TestReadOnlyRootCountsAsMountedBeforeItsFirstScan(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if err := fx.svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	ro, _ := readOnlyRootWithFilm(t, fx, "nas-ro")
	r, err := fx.svc.AddRoot(ctx, AddInput{Path: ro, Label: "NAS", MediaKind: KindAny})
	if err != nil {
		t.Fatal(err)
	}
	if _, serr := os.Lstat(filepath.Join(ro, rootMarkerFilename)); serr == nil {
		t.Fatal("marker was written; the folder is not read-only in this environment")
	}
	if !fx.svc.VerifyRootMounted(ctx, string(r.ID), r.Path) {
		t.Fatal("a read-only folder with nothing cataloged yet is reported as not mounted, so it is never scanned")
	}
}

// With cataloged files present on disk, a read-only folder survives a changed device number
// (remount, reboot); with the files gone it is still rejected.
func TestReadOnlyRootSurvivesDeviceChangeOnlyWithItsFilesPresent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	orig := rootMountDevHook
	t.Cleanup(func() { rootMountDevHook = orig })
	if err := fx.svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	ro, rel := readOnlyRootWithFilm(t, fx, "nas-ro")
	dev := "41"
	rootMountDevHook = func(dir string) (string, bool, error) {
		if dir == ro {
			return dev, true, nil
		}
		return orig(dir)
	}
	r, err := fx.svc.AddRoot(ctx, AddInput{Path: ro, Label: "NAS", MediaKind: KindAny})
	if err != nil {
		t.Fatal(err)
	}
	fx.slot(fx.title("movie", "Film"), "default", rel, string(r.ID))

	dev = "57"
	if !fx.svc.VerifyRootMounted(ctx, string(r.ID), r.Path) {
		t.Fatal("same files, new device number: the read-only folder is reported as not mounted")
	}
	var stored string
	if err := fx.dbm.Main.QueryRow("SELECT mount_dev_id FROM library_roots WHERE id = ?", string(r.ID)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "57" {
		t.Fatalf("mount_dev_id = %q, want the new device number 57", stored)
	}

	dev = "63"
	film := filepath.Join(ro, filepath.FromSlash(rel))
	if err := os.Chmod(filepath.Dir(film), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	if fx.svc.VerifyRootMounted(ctx, string(r.ID), r.Path) {
		t.Fatal("a different device without the cataloged files was accepted as the library folder")
	}
}

// A changed device number with nothing cataloged is never accepted, writable or not.
func TestReadOnlyRootWithNewDeviceAndNoCatalogIsRejected(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	orig := rootMountDevHook
	t.Cleanup(func() { rootMountDevHook = orig })
	if err := fx.svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	ro, _ := readOnlyRootWithFilm(t, fx, "nas-ro")
	dev := "41"
	rootMountDevHook = func(dir string) (string, bool, error) {
		if dir == ro {
			return dev, true, nil
		}
		return orig(dir)
	}
	r, err := fx.svc.AddRoot(ctx, AddInput{Path: ro, Label: "NAS", MediaKind: KindAny})
	if err != nil {
		t.Fatal(err)
	}
	dev = "57"
	if fx.svc.VerifyRootMounted(ctx, string(r.ID), r.Path) {
		t.Fatal("a folder on a different device with nothing cataloged was accepted")
	}
}
