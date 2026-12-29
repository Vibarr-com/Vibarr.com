package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Running the backup many times in one day must not push out the copies of earlier days.
func TestPruneAutoBackupsKeepsOneBackupPerRecentDay(t *testing.T) {
	for _, tc := range []struct{ keepLast, wantToday int }{{7, 7}, {1, 1}} {
		dir := t.TempDir()
		write := func(name string) string {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("db"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}
		exists := func(p string) bool {
			_, err := os.Stat(p)
			return err == nil
		}
		var older, today []string
		for day := 1; day <= 8; day++ {
			older = append(older, write(fmt.Sprintf("vibarr_auto_202603%02d_033000_0123abcd.db", day)))
		}
		sameDay := write("vibarr_auto_20260308_010000_0123abcd.db")
		for hour := 10; hour < 18; hour++ {
			today = append(today, write(fmt.Sprintf("vibarr_auto_20260309_%02d0000_0123abcd.db", hour)))
		}
		manual := write("vibarr_manual_20260101_033000.db")

		(&Engine{}).pruneAutoBackups(dir, tc.keepLast)

		for i, p := range older {
			if want := i >= 2; exists(p) != want {
				t.Errorf("keep_last %d: %s kept = %v, want %v", tc.keepLast, filepath.Base(p), !want, want)
			}
		}
		for i, p := range today {
			if want := i >= len(today)-tc.wantToday; exists(p) != want {
				t.Errorf("keep_last %d: %s kept = %v, want %v", tc.keepLast, filepath.Base(p), !want, want)
			}
		}
		if exists(sameDay) {
			t.Errorf("keep_last %d: the older of two backups of one day was kept", tc.keepLast)
		}
		if !exists(manual) {
			t.Errorf("keep_last %d: a manual backup was removed", tc.keepLast)
		}
	}
}
