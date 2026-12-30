package scanner

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

type trackedFile struct {
	title string
	rel   string
}

// seedTrackedMovies opens a database that lists every file as available and writes the files to disk.
func seedTrackedMovies(t *testing.T, files []trackedFile) (*db.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { dbm.Close() })
	ctx := context.Background()
	now := "2026-12-18T00:00:00Z"
	ids := map[string]int64{}
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i, f := range files {
			if ids[f.title] == 0 {
				r, err := tx.ExecContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', ?, ?, 2020, 1, ?, ?)`,
					2000+i, f.title, now, now)
				if err != nil {
					return err
				}
				ids[f.title], _ = r.LastInsertId()
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, ?, '1080p-direct', 'Standard', 'available', ?, ?, ?)`,
				ids[f.title], filepath.Base(f.rel), f.rel, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dbm, root
}

func TestRefreshClearsManyDeletedFilesWhileStorageIsOnline(t *testing.T) {
	var movies, shows, mounts []trackedFile
	for _, n := range []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot", "Golf", "Hotel"} {
		movies = append(movies, trackedFile{n, "Movies/" + n + " (2020)/film.mkv"})
		mounts = append(mounts, trackedFile{n, "Movies/" + n + " (2020)/film.mkv"})
	}
	for _, n := range []string{"e1.mkv", "e2.mkv", "e3.mkv", "e4.mkv", "e5.mkv", "e6.mkv"} {
		shows = append(shows, trackedFile{"Long Show", "Long Show (2020)/Season 01/" + n})
	}
	shows = append(shows, trackedFile{"Other Show", "Other Show/Season 01/e1.mkv"})
	mounts = append(mounts, trackedFile{"India", "More/India (2020)/film.mkv"}, trackedFile{"Juliett", "More/Juliett (2020)/film.mkv"})

	cases := []struct {
		name        string
		files       []trackedFile
		remove      []string
		leaveEmpty  string
		wantCleared int
		wantWarning bool
	}{
		{name: "three of eight films deleted", files: movies,
			remove: []string{"Movies/Alpha (2020)", "Movies/Bravo (2020)", "Movies/Charlie (2020)/film.mkv"}, wantCleared: 3},
		{name: "one long show deleted", files: shows, remove: []string{"Long Show (2020)"}, wantCleared: 6},
		{name: "folder of many films gone", files: mounts, remove: []string{"Movies"}, wantWarning: true},
		{name: "folder of many films empty", files: mounts, remove: []string{"Movies"}, leaveEmpty: "Movies", wantWarning: true},
		{name: "folder of many films holds only a stub", files: mounts, remove: []string{"Movies"}, leaveEmpty: "Movies/lost+found", wantWarning: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbm, root := seedTrackedMovies(t, tc.files)
			for _, rel := range tc.remove {
				if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
					t.Fatal(err)
				}
			}
			if tc.leaveEmpty != "" {
				if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(tc.leaveEmpty)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			var avail int
			_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE status = 'available'").Scan(&avail)
			if res.ClearedMissing != tc.wantCleared || avail != len(tc.files)-tc.wantCleared {
				t.Errorf("cleared %d, still available %d, want %d and %d", res.ClearedMissing, avail, tc.wantCleared, len(tc.files)-tc.wantCleared)
			}
			if (len(res.Warnings) > 0) != tc.wantWarning {
				t.Errorf("warnings = %q, want a warning: %v", res.Warnings, tc.wantWarning)
			}
		})
	}
}
