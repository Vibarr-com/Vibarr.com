package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// cache.db holds the TV guide and metadata cache, usually the largest of the three databases, so the
// storage checks must look at it too.
func TestDoctorStorageChecksIncludeCacheDB(t *testing.T) {
	stats := db.DBStatsReport{
		Main:  db.DBFileStats{DBBytes: 4 << 20},
		Cache: db.DBFileStats{DBBytes: 200 << 20, ReclaimableBytes: 120 << 20, FreelistRatio: 0.6},
	}
	frag := checkDBFragmentation(stats)
	if frag.Status != "warn" || !strings.Contains(frag.Detail, "cache.db") {
		t.Fatalf("fragmentation check ignored cache.db: %+v", frag)
	}
	if ok := checkDBFragmentation(db.DBStatsReport{Main: db.DBFileStats{DBBytes: 1 << 20}, Cache: db.DBFileStats{DBBytes: 3 << 20}}); !strings.Contains(ok.Detail, "4.0 MB") {
		t.Fatalf("footprint left out cache.db: %+v", ok)
	}

	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "cache.db-wal"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(100 << 20); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	wal := checkWALBloat(dir)
	if wal.Status != "warn" || !strings.Contains(wal.Detail, "cache.db-wal") {
		t.Fatalf("WAL check ignored cache.db-wal: %+v", wal)
	}
}
