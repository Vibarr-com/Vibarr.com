package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const goldenLegacyPassphrase = "golden-fixture-passphrase"

func titleOf(t *testing.T, dbm *db.Manager) string {
	t.Helper()
	var title string
	if err := dbm.ReadMain().QueryRowContext(context.Background(), "SELECT title FROM titles ORDER BY id LIMIT 1").Scan(&title); err != nil {
		t.Fatalf("read title: %v", err)
	}
	return title
}

func TestBackupGoldenLegacyArchiveVerifiesAndRestores(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_v1_no_managed_files.vbrbak"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "Live Before Restore")

	rep, err := VerifyArchive(ctx, bytes.NewReader(raw), filepath.Join(backupsDir, ".tmp"), goldenLegacyPassphrase)
	if err != nil {
		t.Fatalf("verify legacy archive: %v", err)
	}
	if rep.Manifest.AppVersion != "0.0.228" || rep.Manifest.InstallationID != "" || len(rep.Manifest.ManagedFiles) != 0 {
		t.Fatalf("unexpected legacy manifest: %+v", rep.Manifest)
	}
	if rep.Counts.Owners != 1 || rep.Counts.Titles != 1 {
		t.Fatalf("legacy counts: %+v", rep.Counts)
	}

	res, err := Restore(ctx, dbm, bytes.NewReader(raw), RestoreOptions{BackupsDir: backupsDir, Passphrase: goldenLegacyPassphrase})
	if err != nil {
		t.Fatalf("restore legacy archive: %v", err)
	}
	if !res.Restored || res.ManagedFilesRestored != 0 {
		t.Fatalf("restore result: %+v", res)
	}
	if got := titleOf(t, dbm); got != "Golden Fixture Title" {
		t.Fatalf("restored title = %q", got)
	}
	if JournalPresent(filepath.Dir(backupsDir)) {
		t.Fatal("restore journal left behind")
	}
}

func writeIPTVFile(t *testing.T, configDir, name string, data []byte) {
	t.Helper()
	dir := filepath.Join(configDir, "iptv")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBackupArchiveCarriesInstallationIDAndManagedFiles(t *testing.T) {
	ctx := context.Background()
	src, srcBackups := openTestDB(t)
	srcConfig := filepath.Dir(srcBackups)
	seedOwnerAndTitle(t, src, "Source Title")

	playlist := []byte("#EXTM3U\n#EXTINF:-1,Test Channel\nhttp://example.invalid/stream\n")
	epg := make([]byte, 300<<10)
	_, _ = rand.Read(epg)
	writeIPTVFile(t, srcConfig, "playlist-1.m3u", playlist)
	writeIPTVFile(t, srcConfig, "epg-2.xml.gz", epg)
	writeIPTVFile(t, srcConfig, ".playlist-upload-123", []byte("partial upload"))
	if err := os.MkdirAll(filepath.Join(srcConfig, "iptv", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	tmpDir := filepath.Join(srcBackups, ".tmp")
	out, man, _, err := ExportArchive(ctx, src, srcConfig, tmpDir, "test", "managed-files-passphrase", testKDF)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if !uuidRe.MatchString(man.InstallationID) {
		t.Fatalf("installation id %q is not a UUID", man.InstallationID)
	}
	if man.ManagedFilesVersion != ManagedFilesFormat || len(man.ManagedFiles) != 2 {
		t.Fatalf("managed files inventory: %+v", man.ManagedFiles)
	}
	again, err := EnsureInstallationID(ctx, src)
	if err != nil || again != man.InstallationID {
		t.Fatalf("installation id must be stable: %q vs %q (%v)", again, man.InstallationID, err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)

	rep, err := VerifyArchive(ctx, bytes.NewReader(archive), tmpDir, "managed-files-passphrase")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rep.Manifest.InstallationID != man.InstallationID || len(rep.Manifest.ManagedFiles) != 2 {
		t.Fatalf("verify manifest: %+v", rep.Manifest)
	}

	dst, dstBackups := openTestDB(t)
	dstConfig := filepath.Dir(dstBackups)
	writeIPTVFile(t, dstConfig, "playlist-1.m3u", []byte("old local playlist"))
	res, err := Restore(ctx, dst, bytes.NewReader(archive), RestoreOptions{BackupsDir: dstBackups, Passphrase: "managed-files-passphrase"})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if res.ManagedFilesRestored != 2 {
		t.Fatalf("managed files restored = %d", res.ManagedFilesRestored)
	}
	for name, want := range map[string][]byte{"playlist-1.m3u": playlist, "epg-2.xml.gz": epg} {
		got, err := os.ReadFile(filepath.Join(dstConfig, "iptv", name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s differs (%v)", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dstConfig, "iptv", ".playlist-upload-123")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("hidden in-progress uploads must not travel with a backup")
	}
	if id, _ := EnsureInstallationID(ctx, dst); id != man.InstallationID {
		t.Fatalf("restored installation id = %q, want %q", id, man.InstallationID)
	}
	if left, _ := filepath.Glob(filepath.Join(dstBackups, ".tmp", "rst_*")); len(left) != 0 {
		t.Fatalf("staged restore files left behind: %v", left)
	}
}

func TestBackupExportFailsWhenUploadChangesMidway(t *testing.T) {
	dir := t.TempDir()
	writeIPTVFile(t, dir, "playlist-1.m3u", []byte("first version"))
	files, err := collectManagedFiles(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %v", files, err)
	}
	writeIPTVFile(t, dir, "playlist-1.m3u", []byte("second version!"))
	if err := writeManagedFiles(&bytes.Buffer{}, files); err == nil {
		t.Fatal("a file that changed after the inventory must fail the export")
	}
}

func TestBackupManagedPathValidation(t *testing.T) {
	for p, ok := range map[string]bool{
		"iptv/playlist-3.m3u":       true,
		"iptv/epg-2.xml.gz":         true,
		"future/thing.bin":          true,
		"iptv/../vibarr.db":         false,
		"../iptv/x.m3u":             false,
		"/etc/passwd":               false,
		"iptv/sub/x.m3u":            false,
		"iptv/.hidden":              false,
		`iptv\x.m3u`:                false,
		"IPTV/x.m3u":                false,
		"iptv/":                     false,
		"iptv":                      false,
		"iptv/" + string([]byte{0}): false,
	} {
		if _, _, got := splitManagedPath(p); got != ok {
			t.Errorf("splitManagedPath(%q) = %v, want %v", p, got, ok)
		}
	}
	bad := Manifest{ManagedFilesVersion: 1, ManagedFiles: []ManagedFile{{Path: "iptv/a.m3u", Size: 1, SHA256: "00"}}}
	if err := validateManagedInventory(bad); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("short hash accepted: %v", err)
	}
	newer := Manifest{ManagedFilesVersion: ManagedFilesFormat + 1, ManagedFiles: []ManagedFile{{Path: "iptv/a.m3u"}}}
	if err := validateManagedInventory(newer); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("newer inventory format: %v", err)
	}
}

// seedLargeDB grows the database with incompressible rows so the archive is about as big as the data.
func seedLargeDB(t *testing.T, dbm *db.Manager, totalBytes int) {
	t.Helper()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE bulk_payload (id INTEGER PRIMARY KEY, data BLOB NOT NULL)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row := make([]byte, 256<<10)
	for written := 0; written < totalBytes; {
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			for i := 0; i < 16 && written < totalBytes; i++ {
				_, _ = rand.Read(row)
				if _, err := tx.ExecContext(ctx, "INSERT INTO bulk_payload (data) VALUES (?)", row); err != nil {
					return err
				}
				written += len(row)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// heapPeak samples the Go heap while fn runs and returns the highest value above the starting point.
func heapPeak(fn func()) uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var s runtime.MemStats
		for {
			runtime.ReadMemStats(&s)
			if s.HeapAlloc > base && s.HeapAlloc-base > peak.Load() {
				peak.Store(s.HeapAlloc - base)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	fn()
	close(stop)
	wg.Wait()
	return peak.Load()
}

// TestBackupLargeStreamRoundTripKeepsMemoryBounded exports, verifies and restores a database far
// larger than the heap allowance. VIBARR_BACKUP_STREAM_TEST_MB raises the size (up to the 4 GiB cap).
func TestBackupLargeStreamRoundTripKeepsMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("large stream test")
	}
	sizeMB := 96
	if v, err := strconv.Atoi(os.Getenv("VIBARR_BACKUP_STREAM_TEST_MB")); err == nil && v > 0 {
		sizeMB = v
	}
	const heapAllowance = 48 << 20
	ctx := context.Background()
	src, srcBackups := openTestDB(t)
	seedOwnerAndTitle(t, src, "Large Source")
	seedLargeDB(t, src, sizeMB<<20)
	writeIPTVFile(t, filepath.Dir(srcBackups), "epg-1.xml", bytes.Repeat([]byte("<programme/>\n"), 1<<16))

	pass := "large-stream-passphrase"
	kdf := testKDF
	kdf.ChunkSize = DefaultChunkSize
	var out string
	var err error
	exportPeak := heapPeak(func() {
		out, _, _, err = ExportArchive(ctx, src, filepath.Dir(srcBackups), filepath.Join(srcBackups, ".tmp"), "test", pass, kdf)
	})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	defer os.Remove(out)
	fi, _ := os.Stat(out)
	if fi.Size() < int64(sizeMB)<<20 {
		t.Fatalf("archive is %d bytes, smaller than the %d MiB of incompressible data", fi.Size(), sizeMB)
	}

	verifyPeak := heapPeak(func() {
		f, ferr := os.Open(out)
		if ferr != nil {
			err = ferr
			return
		}
		defer f.Close()
		_, err = VerifyArchive(ctx, f, filepath.Join(srcBackups, ".tmp"), pass)
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}

	dst, dstBackups := openTestDB(t)
	var res RestoreResult
	restorePeak := heapPeak(func() {
		f, ferr := os.Open(out)
		if ferr != nil {
			err = ferr
			return
		}
		defer f.Close()
		res, err = Restore(ctx, dst, f, RestoreOptions{BackupsDir: dstBackups, Passphrase: pass})
	})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if res.ManagedFilesRestored != 1 || titleOf(t, dst) != "Large Source" {
		t.Fatalf("restore result: %+v", res)
	}
	var n int
	if err := dst.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM bulk_payload").Scan(&n); err != nil || n < sizeMB*4 {
		t.Fatalf("bulk rows after restore: %d (%v)", n, err)
	}
	// Argon2id's working memory is allocated outside the streaming path; the allowance is on top of it.
	for name, peak := range map[string]uint64{"export": exportPeak, "verify": verifyPeak, "restore": restorePeak} {
		t.Logf("%s heap peak above baseline: %d MiB for a %d MiB archive", name, peak>>20, fi.Size()>>20)
		if peak > uint64(kdf.MemoryKiB)<<10+heapAllowance {
			t.Errorf("%s held %d MiB of heap for a %d MiB archive; streaming must not buffer the archive", name, peak>>20, fi.Size()>>20)
		}
	}
}
