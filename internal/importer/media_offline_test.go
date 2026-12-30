package importer

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

// offlineFixture is a library with one movie already imported ("Owned") and one finished download
// ("Fresh") waiting to be imported.
type offlineFixture struct {
	imp       *Service
	dl        *downloads.Service
	mediaDir  string
	ownedRel  string
	freshID   int64
	advance   func(time.Duration)
	slotState func() string
}

func newOfflineFixture(t *testing.T) *offlineFixture {
	t.Helper()
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	jobDir := filepath.Join(stageDir, "Fresh.2021.1080p")
	for _, d := range []string{jobDir, mediaDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(jobDir, "Fresh.2021.1080p.mkv"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_fresh", Name: "Fresh.2021.1080p", OutputPath: jobDir, SizeBytes: 8192})
	slots := []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}
	owned, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Owned", Year: 2000, Slots: slots})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Fresh", Year: 2021, Slots: slots})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dl.CreateDownload(ctx, "Fresh.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	ownedRel := "Movies/Owned (2000)/Owned (2000).mkv"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 8192 WHERE id = ?", ownedRel, owned.Slots[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_fresh' WHERE id = ?",
			fresh.ID, fresh.Slots[0].ID, client.ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	clock := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{
		Now:             func() time.Time { return clock },
		MaxSweepRetries: 5,
		RetryBackoff:    []time.Duration{time.Minute},
	})
	return &offlineFixture{
		imp: imp, dl: dl, mediaDir: mediaDir, ownedRel: ownedRel, freshID: item.ID,
		advance: func(d time.Duration) { clock = clock.Add(d) },
		slotState: func() string {
			var st string
			_ = dbm.Main.QueryRowContext(ctx, "SELECT status FROM slots WHERE id = ?", owned.Slots[0].ID).Scan(&st)
			return st
		},
	}
}

func (f *offlineFixture) sweepMany(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := f.imp.Sweep(context.Background()); err != nil {
			t.Fatalf("sweep %d: %v", i+1, err)
		}
		f.advance(10 * time.Minute)
	}
}

func (f *offlineFixture) restoreOwnedFile(t *testing.T) {
	t.Helper()
	abs := filepath.Join(f.mediaDir, filepath.FromSlash(f.ownedRel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An unmounted drive or share leaves an empty directory at the mount point. Importing into it would
// write the file onto the underlying disk, where it is hidden as soon as the real volume returns.
func TestImportRefusesEmptyMediaRootWhileLibraryHasFiles(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()

	if _, err := f.imp.ImportOne(ctx, f.freshID, ""); !errors.Is(err, ErrMediaOffline) {
		t.Fatalf("want ErrMediaOffline for an empty media folder, got %v", err)
	}
	if entries, _ := os.ReadDir(f.mediaDir); len(entries) != 0 {
		t.Fatalf("nothing may be written into the empty mount point, found %d entries", len(entries))
	}

	// The outage outlasts every retry: the finished download must still be waiting, not failed.
	f.sweepMany(t, 8)
	got, err := f.dl.GetDownload(ctx, f.freshID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" || got.State == "imported" {
		t.Fatalf("download must keep waiting while the media folder is offline, got state=%q (%s)", got.State, got.LastError)
	}
	if st := f.slotState(); st != "available" {
		t.Fatalf("existing library entry must stay available while offline, got %q", st)
	}

	// The volume comes back: the next sweep imports.
	f.restoreOwnedFile(t)
	rep, err := f.imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("want the import to complete once the volume is back, got %+v err=%v", rep, err)
	}
}

// A media folder that disappeared entirely (ejected disk) must not burn the retry budget either.
func TestSweepKeepsDownloadWaitingWhileMediaFolderIsMissing(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	if err := os.Remove(f.mediaDir); err != nil {
		t.Fatal(err)
	}

	f.sweepMany(t, 8)
	got, err := f.dl.GetDownload(ctx, f.freshID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" {
		t.Fatalf("download must keep waiting while the media folder is missing, got state=%q (%s)", got.State, got.LastError)
	}

	f.restoreOwnedFile(t)
	rep, err := f.imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("want the import to complete once the folder is back, got %+v err=%v", rep, err)
	}
}

// A brand-new install has an empty media folder and no library files: the first import must work.
func TestImportIntoEmptyMediaRootOnFreshLibrary(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	if err := f.imp.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'missing', file_path = '', file_size_bytes = 0 WHERE file_path = ?", f.ownedRel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := f.imp.ImportOne(ctx, f.freshID, "")
	if err != nil || res.Status != "imported" {
		t.Fatalf("first import into an empty media folder must succeed, got %+v err=%v", res, err)
	}
}

// A share mounted on one folder inside the media folder leaves that folder empty when it drops,
// while the rest of the media folder stays. One tracked file is enough to tell.
func TestImportRefusesEmptySubFolderWhileLibraryHasFilesThere(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	movies := filepath.Join(f.mediaDir, "Movies")
	if err := os.MkdirAll(movies, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.mediaDir, "TV", "Some Show"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := f.imp.ImportOne(ctx, f.freshID, "")
	if !errors.Is(err, ErrMediaOffline) {
		t.Fatalf("want ErrMediaOffline for an empty Movies folder that should hold a tracked file, got %v", err)
	}
	if !strings.Contains(err.Error(), "Movies") {
		t.Errorf("the message should name the folder, got %q", err)
	}
	if entries, _ := os.ReadDir(movies); len(entries) != 0 {
		t.Fatalf("nothing may be written into the empty mount point, found %d entries", len(entries))
	}

	f.sweepMany(t, 8)
	got, err := f.dl.GetDownload(ctx, f.freshID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" || got.State == "imported" {
		t.Fatalf("download must keep waiting while the folder is offline, got state=%q (%s)", got.State, got.LastError)
	}
	if !strings.Contains(got.LastError, "Movies") {
		t.Errorf("the waiting note should name the folder, got %q", got.LastError)
	}
	if st := f.slotState(); st != "available" {
		t.Fatalf("existing library entry must stay available while offline, got %q", st)
	}

	f.restoreOwnedFile(t)
	rep, err := f.imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("want the import to complete once the share is back, got %+v err=%v", rep, err)
	}
}

// An empty Movies folder that never held a tracked file is just a new folder.
func TestImportIntoEmptySubFolderWithNoTrackedFilesThere(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.mediaDir, "Films", "Owned (2000)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.imp.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET file_path = 'Films/Owned (2000)/Owned (2000).mkv' WHERE file_path = ?", f.ownedRel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := f.imp.ImportOne(ctx, f.freshID, "")
	if err != nil || res.Status != "imported" {
		t.Fatalf("import into a new empty Movies folder must succeed, got %+v err=%v", res, err)
	}
}

// A Movies folder that is a link to another drive dangles when that drive is ejected.
func TestImportWaitsWhileLinkedSubFolderIsGone(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	drive := filepath.Join(filepath.Dir(f.mediaDir), "drive")
	link := filepath.Join(f.mediaDir, "Movies")
	if err := os.Symlink(drive, link); err != nil {
		t.Skipf("links are not available here: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(f.mediaDir, "TV", "Some Show"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := f.imp.ImportOne(ctx, f.freshID, ""); !errors.Is(err, ErrMediaOffline) {
		t.Fatalf("want ErrMediaOffline while the linked Movies folder is gone, got %v", err)
	}
	f.sweepMany(t, 8)
	got, err := f.dl.GetDownload(ctx, f.freshID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" || got.State == "imported" {
		t.Fatalf("download must keep waiting while the drive is away, got state=%q (%s)", got.State, got.LastError)
	}
	if _, err := os.Lstat(drive); !os.IsNotExist(err) {
		t.Fatalf("the missing drive folder must not be created by the import: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link must be left as it is: %v", err)
	}
}

// The folder that holds a tracked file can have a name with accented letters.
func TestEmptySubFolderWithAccentedNameLooksUnmounted(t *testing.T) {
	f := newOfflineFixture(t)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.mediaDir, "Películas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.imp.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET file_path = 'Películas/Owned (2000)/Owned (2000).mkv' WHERE file_path = ?", f.ownedRel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := f.imp.targetFolderOffline(ctx, f.mediaDir, "", "Películas/Fresh (2021)/Fresh (2021).mkv")
	if !errors.Is(err, ErrMediaOffline) {
		t.Fatalf("want ErrMediaOffline for an empty Películas folder that should hold a tracked file, got %v", err)
	}
}
