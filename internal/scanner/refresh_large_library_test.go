package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefreshFindsNewFilesPastTheScanLimit(t *testing.T) {
	old := refreshWalkMaxFiles
	refreshWalkMaxFiles = 5
	t.Cleanup(func() { refreshWalkMaxFiles = old })

	cases := []struct {
		name        string
		others      string // format of the paths of the other files
		newFile     string
		wantStatus  string
		wantWarning bool
	}{
		{"in a later folder", "Aaa %02d/Other Thing (2001).mkv", "Zzz/Zebra Crossing (2020)/Zebra.Crossing.2020.1080p.mkv", "available", false},
		{"after an oversized flat folder", "Aaa/Other Thing %02d (2001).mkv", "Zzz/Zebra Crossing (2020)/Zebra.Crossing.2020.1080p.mkv", "available", true},
		{"deep in a shared folder", "Movies/Other Thing %02d (2001)/film.mkv", "Movies/Zebra Crossing (2020)/Zebra.Crossing.2020.1080p.mkv", "available", false},
		{"in one oversized flat folder", "Movies/Other Thing %02d (2001).mkv", "Movies/Zebra.Crossing.2020.1080p.mkv", "missing", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbm, root := seedTrackedMovies(t, []trackedFile{{"Zebra Crossing", tc.newFile}})
			ctx := context.Background()
			if _, err := dbm.Main.ExecContext(ctx, "UPDATE slots SET status = 'missing', file_path = ''"); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 12; i++ {
				p := filepath.Join(root, filepath.FromSlash(fmt.Sprintf(tc.others, i)))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte{1}, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			res, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			var status string
			_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM slots LIMIT 1").Scan(&status)
			if status != tc.wantStatus {
				t.Errorf("new film is %q, want %q (result %+v)", status, tc.wantStatus, res)
			}
			if warned := strings.Contains(strings.Join(res.Warnings, "\n"), "too many files"); warned != tc.wantWarning {
				t.Errorf("warnings = %q, want one about too many files: %v", res.Warnings, tc.wantWarning)
			}
		})
	}
}
