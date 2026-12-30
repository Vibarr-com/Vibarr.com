package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

type upgradeCase struct {
	e      *importEnv
	m      movies.Movie
	oldRel string
	oldAbs string
	src    string
	dlID   int64
}

func newUpgradeCase(t *testing.T, oldExt, newExt string) upgradeCase {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Tears of Steel", Year: 2012, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	oldRel := "Movies/Tears of Steel (2012)/Tears of Steel (2012) - [1080p]" + oldExt
	oldAbs := filepath.Join(e.media, filepath.FromSlash(oldRel))
	writeLibFile(t, e.media, oldRel, []byte("the-old-good-file"))
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 17 WHERE id = ?", oldRel, m.Slots[0].ID)
		return err
	})
	tid := m.ID
	rel := "Tears.of.Steel.2012.1080p.BluRay.REPACK-GRP"
	d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, rel, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(e.stage, rel+newExt)
	_ = os.WriteFile(src, make([]byte, 3<<20), 0o644)
	return upgradeCase{e: e, m: m, oldRel: oldRel, oldAbs: oldAbs, src: src, dlID: d.ID}
}

func (u upgradeCase) assertOldIntact(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(u.oldAbs)
	if err != nil || string(got) != "the-old-good-file" {
		t.Fatalf("old library file changed or lost: %q err=%v", got, err)
	}
	var fp string
	_ = u.e.dbm.Main.QueryRowContext(context.Background(), "SELECT file_path FROM slots WHERE id = ?", u.m.Slots[0].ID).Scan(&fp)
	if fp != u.oldRel {
		t.Fatalf("slot now records %q, want the old file %q", fp, u.oldRel)
	}
	ents, _ := os.ReadDir(filepath.Dir(u.oldAbs))
	if len(ents) != 1 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("library folder holds %v, want only the old file", names)
	}
}

// crossDeviceLink behaves like a link across disks: an existing name still reports EEXIST.
func crossDeviceLink(onCopy func()) func(string, string) error {
	return func(_, newname string) error {
		if _, err := os.Lstat(newname); err == nil {
			return &os.LinkError{Op: "link", New: newname, Err: syscall.EEXIST}
		}
		if onCopy != nil {
			onCopy()
		}
		return &os.LinkError{Op: "link", New: newname, Err: syscall.EXDEV}
	}
}

func TestUpgradeInterruptedDuringTheCopyKeepsTheOldFile(t *testing.T) {
	for _, tc := range []struct{ name, oldExt, newExt string }{
		{"same name", ".mkv", ".mkv"},
		{"new file type", ".mp4", ".mkv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpgradeCase(t, tc.oldExt, tc.newExt)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			prev := linkFn
			copies := 0
			linkFn = crossDeviceLink(func() { copies++; cancel() })
			t.Cleanup(func() { linkFn = prev })
			res, err := u.e.imp.ImportOne(ctx, u.dlID, u.src)
			if err == nil || res.Status == "imported" {
				t.Fatalf("an interrupted copy must not import: res=%+v", res)
			}
			linkFn = prev
			if copies == 0 {
				t.Fatal("the copy path was not reached")
			}
			u.assertOldIntact(t)
		})
	}
}

func TestUpgradeIntoAReadOnlyFolderKeepsTheOldFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
	for _, tc := range []struct{ name, oldExt, newExt string }{
		{"same name", ".mkv", ".mkv"},
		{"new file type", ".mp4", ".mkv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpgradeCase(t, tc.oldExt, tc.newExt)
			prev := linkFn
			linkFn = crossDeviceLink(nil)
			t.Cleanup(func() { linkFn = prev })
			dir := filepath.Dir(u.oldAbs)
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			res, err := u.e.imp.ImportOne(context.Background(), u.dlID, u.src)
			if err == nil || res.Status == "imported" {
				t.Fatalf("a read-only folder must not import: res=%+v", res)
			}
			_ = os.Chmod(dir, 0o755)
			u.assertOldIntact(t)
			if _, err := os.Stat(u.src); err != nil {
				t.Fatalf("the download must stay in staging: %v", err)
			}
		})
	}
}
