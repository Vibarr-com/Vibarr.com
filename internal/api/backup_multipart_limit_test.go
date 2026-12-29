package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestBackupMultipartUploadLimitAndMinChunkRoundTrip(t *testing.T) {
	// 1. Verify exact worst-case encrypted multipart framing bound math (21-byte chunk overhead).
	const maxPlain int64 = backup.MaxSnapshotBytes + backup.MaxManagedTotalBytes + (16 << 20)
	const maxChunks int64 = (maxPlain+backup.MinChunkSize-1)/backup.MinChunkSize + 2
	const frameOverhead int64 = 1 + 4 + 16
	minRequired := int64(backup.HeaderSize) + backup.MaxManifestBytes + maxPlain + maxChunks*frameOverhead + (16 << 20)
	if got := backup.MaxArchiveUploadBytes(); got < minRequired {
		t.Fatalf("MaxArchiveUploadBytes() = %d, smaller than worst-case encrypted multipart bound %d", got, minRequired)
	}

	// 2. Build a multi-MiB encrypted archive at MinChunkSize (4 KiB) with >200 encrypted records and
	// multiple managed IPTV files, then round-trip it through the real HTTP multipart /verify and /restore endpoints.
	ctx := context.Background()
	dir := t.TempDir()
	if override := strings.TrimSpace(os.Getenv("VIBARR_LARGE_ARCHIVE_DIR")); override != "" {
		if err := os.MkdirAll(override, 0o750); err != nil {
			t.Fatal(err)
		}
		tmpSub, err := os.MkdirTemp(override, "multipart-qual-*")
		if err != nil {
			t.Fatal(err)
		}
		dir = tmpSub
		t.Cleanup(func() { _ = os.RemoveAll(tmpSub) })
	}
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	authSvc := auth.NewService(dbm, 168)
	if _, err := authSvc.CreateOwner(ctx, "bkowner", "StrongBackupOwner123!"); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx,
			`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
			 VALUES (7771, 'movie', 'Multipart MinChunk Title', 2026, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, "CREATE TABLE bulk_chunk_test (id INTEGER PRIMARY KEY, blob BLOB NOT NULL)"); e != nil {
			return e
		}
		// Default ~4 MiB (>1000 MinChunkSize encrypted records) for fast CI, scalable up to
		// near-cap multi-GiB via VIBARR_LARGE_ARCHIVE_MB / VIBARR_LARGE_MANAGED_MB / VIBARR_LARGE_MANAGED_FILES.
		payloadMB := 4
		if raw := strings.TrimSpace(os.Getenv("VIBARR_LARGE_ARCHIVE_MB")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				payloadMB = n
			}
		}
		// Reuse one random 1 MiB slab per row when generating multi-GiB fixtures so test setup
		// finishes quickly while producing incompressible encrypted payloads.
		slab := make([]byte, 1<<20)
		_, _ = rand.Read(slab)
		for i := 0; i < payloadMB; i++ {
			slab[0] = byte(i)
			slab[1] = byte(i >> 8)
			if _, e := tx.ExecContext(ctx, "INSERT INTO bulk_chunk_test (blob) VALUES (?)", slab); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	iptvDir := filepath.Join(cfg.ConfigDir, "iptv")
	if err := os.MkdirAll(iptvDir, 0o750); err != nil {
		t.Fatal(err)
	}
	managedFileCount := 5
	if raw := strings.TrimSpace(os.Getenv("VIBARR_LARGE_MANAGED_FILES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			managedFileCount = n
		}
	}
	managedTotalMB := 0
	if raw := strings.TrimSpace(os.Getenv("VIBARR_LARGE_MANAGED_MB")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			managedTotalMB = n
		}
	}
	wantHashes := map[string]string{}
	if managedTotalMB > 0 {
		perFileBytes := (int64(managedTotalMB) << 20) / int64(managedFileCount)
		if perFileBytes < 4096 {
			perFileBytes = 4096
		}
		chunk := make([]byte, 1<<20)
		_, _ = rand.Read(chunk)
		for i := 1; i <= managedFileCount; i++ {
			name := fmt.Sprintf("pl_qual_%03d.m3u", i)
			f, err := os.OpenFile(filepath.Join(iptvDir, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.New()
			rem := perFileBytes
			for rem > 0 {
				n := int64(len(chunk))
				if rem < n {
					n = rem
				}
				chunk[0] = byte(i)
				chunk[1] = byte(rem)
				if _, err := f.Write(chunk[:n]); err != nil {
					_ = f.Close()
					t.Fatal(err)
				}
				_, _ = h.Write(chunk[:n])
				rem -= n
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			wantHashes[name] = hex.EncodeToString(h.Sum(nil))
		}
	} else {
		for i := 1; i <= managedFileCount; i++ {
			name := fmt.Sprintf("pl_stream_%d.m3u", i)
			body := bytes.Repeat([]byte(fmt.Sprintf("#EXTINF:-1,Stream %d\nhttps://example.invalid/live/%d.m3u8\n", i, i)), 2000)
			sum := sha256.Sum256(body)
			wantHashes[name] = hex.EncodeToString(sum[:])
			if err := os.WriteFile(filepath.Join(iptvDir, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	const pass = "StrongMultipartPassphrase123!"
	minChunkKDF := backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: backup.MinChunkSize}
	outPath, man, archiveSize, err := backup.ExportArchive(ctx, dbm, cfg.ConfigDir, filepath.Join(cfg.BackupsDir(), ".tmp"), "test", pass, minChunkKDF)
	if err != nil {
		t.Fatalf("ExportArchive(MinChunkSize): %v", err)
	}
	// Move the exported archive out of backups/.tmp so cleanup assertions verify zero leftovers in .tmp.
	archiveFile := filepath.Join(dir, "streamed_minchunk.vbrbak")
	if err := os.Rename(outPath, archiveFile); err != nil {
		t.Fatal(err)
	}
	if archiveSize < 1000*backup.MinChunkSize {
		t.Fatalf("expected multi-thousand-chunk archive (>= 1000 MinChunkSize chunks), got %d bytes", archiveSize)
	}
	if len(man.ManagedFiles) != len(wantHashes) {
		t.Fatalf("expected %d managed IPTV files in manifest, got %d", len(wantHashes), len(man.ManagedFiles))
	}
	if man.DBSize <= 0 {
		t.Fatalf("expected ExportArchive manifest to report positive DBSize, got %d", man.DBSize)
	}
	t.Logf("exported encrypted archive: size=%d bytes (%.2f MiB) min_chunks>=%d managed_files=%d db_size=%d",
		archiveSize, float64(archiveSize)/(1<<20), archiveSize/backup.MinChunkSize, len(man.ManagedFiles), man.DBSize)

	// Mutate live DB and remove managed files before HTTP restore.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE titles SET title = 'Live Mutated' WHERE tmdb_id = 7771")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(iptvDir)

	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	loginResp, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"bkowner","password":"StrongBackupOwner123!"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("owner login: %v %v", err, loginResp)
	}
	cookie := sessionCookie(loginResp)
	loginResp.Body.Close()

	postMultipart := func(endpoint, confirm string) (int, []byte) {
		t.Helper()
		// Stream directly from the on-disk archive file through io.Pipe so neither the test nor
		// the server ever buffers the complete archive in RAM.
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		ct := mw.FormDataContentType()
		go func() {
			defer pw.Close()
			if err := mw.WriteField("passphrase", pass); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if confirm != "" {
				if err := mw.WriteField("confirm", confirm); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			}
			fw, err := mw.CreateFormFile("file", "minchunk.vbrbak")
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			f, err := os.Open(archiveFile)
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_, copyErr := io.Copy(fw, f)
			_ = f.Close()
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
				return
			}
			_ = mw.Close()
		}()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+endpoint, pr)
		req.Header.Set("Content-Type", ct)
		req.AddCookie(cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	runtime.GC()
	var beforeMem, afterMem runtime.MemStats
	runtime.ReadMemStats(&beforeMem)

	var peakHeap atomic.Uint64
	peakHeap.Store(beforeMem.HeapAlloc)
	stopSample := make(chan struct{})
	go func() {
		tk := time.NewTicker(100 * time.Millisecond)
		defer tk.Stop()
		var ms runtime.MemStats
		for {
			select {
			case <-stopSample:
				return
			case <-tk.C:
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
			}
		}
	}()

	vCode, vRaw := postMultipart("/api/v1/system/backups/verify", "")
	if vCode != http.StatusOK {
		close(stopSample)
		t.Fatalf("multipart /verify = %d %s", vCode, vRaw)
	}
	code, raw := postMultipart("/api/v1/system/backups/restore", "RESTORE")
	close(stopSample)
	if code != http.StatusOK {
		t.Fatalf("multipart /restore = %d %s", code, raw)
	}

	runtime.GC()
	runtime.ReadMemStats(&afterMem)
	t.Logf("streaming multipart verify=%s", strings.TrimSpace(string(vRaw)))
	t.Logf("streaming multipart heap stats: before_alloc=%d peak_alloc=%d after_alloc=%d sys=%d",
		beforeMem.HeapAlloc, peakHeap.Load(), afterMem.HeapAlloc, afterMem.HeapSys)
	// Heap growth after GC must stay well bounded regardless of streamed archive volume.
	const maxAllowedRetainedDelta = 64 << 20
	if afterMem.HeapAlloc > beforeMem.HeapAlloc+maxAllowedRetainedDelta {
		t.Fatalf("unexpected retained heap growth after streaming verify+restore: before=%d after=%d", beforeMem.HeapAlloc, afterMem.HeapAlloc)
	}

	var res map[string]any
	if err := json.Unmarshal(raw, &res); err != nil || res["restored"] != true {
		t.Fatalf("unexpected restore response: %s", raw)
	}
	var restoredTitle string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT title FROM titles WHERE tmdb_id = 7771").Scan(&restoredTitle); err != nil || restoredTitle != "Multipart MinChunk Title" {
		t.Fatalf("restored title = %q (err=%v), want Multipart MinChunk Title", restoredTitle, err)
	}
	for name, wantHash := range wantHashes {
		f, err := os.Open(filepath.Join(iptvDir, name))
		if err != nil {
			t.Fatalf("open restored managed file %s: %v", name, err)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			t.Fatalf("hash restored managed file %s: %v", name, copyErr)
		}
		if gotHash := hex.EncodeToString(h.Sum(nil)); gotHash != wantHash {
			t.Fatalf("restored managed file %s sha256 = %s, want %s", name, gotHash, wantHash)
		}
	}
	// Verify zero temporary upload or staged restore files remain on disk after HTTP /verify and /restore.
	if leftover, _ := filepath.Glob(filepath.Join(cfg.BackupsDir(), ".tmp", "*")); len(leftover) != 0 {
		t.Fatalf("temporary backup files left behind after multipart restore: %v", leftover)
	}
}
