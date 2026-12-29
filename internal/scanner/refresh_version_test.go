package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

// A movie wanted in several versions gets a file from disk in the version it fits, never in another
// one, where the next import of that version would replace and delete it.
func TestRefreshFillsTheVersionThatFitsTheFile(t *testing.T) {
	fourK := movies.SlotInput{Label: "4K", Profile: "2160p-dv-remux"}
	fullHD := movies.SlotInput{Label: "1080p", Profile: "1080p-direct"}
	anyRes := movies.SlotInput{Label: "Main", Profile: "any"}
	cases := []struct {
		name    string
		slots   []movies.SlotInput
		grabbed string // label of a version whose download is still running
		file    string
		want    string // label that must hold the file; "" means a version of its own
	}{
		{"1080p file skips the 4K version", []movies.SlotInput{fourK, fullHD}, "", "Dune.2021.1080p.WEB-DL.mkv", "1080p"},
		{"also while the 4K version is downloading", []movies.SlotInput{fourK, fullHD}, "4K", "Dune.2021.1080p.WEB-DL.mkv", "1080p"},
		{"4K file skips the 1080p version", []movies.SlotInput{fullHD, fourK}, "", "Dune.2021.2160p.WEB-DL.mkv", "4K"},
		{"720p file goes where 720p is allowed", []movies.SlotInput{fourK, fullHD}, "", "Dune.2021.720p.WEB-DL.mkv", "1080p"},
		{"the version for its resolution beats one that takes anything", []movies.SlotInput{anyRes, fullHD}, "", "Dune.2021.1080p.WEB-DL.mkv", "1080p"},
		{"the matching edition is preferred", []movies.SlotInput{fullHD, {Label: "Extended", Profile: "1080p-direct", Edition: "Extended"}}, "", "Dune.2021.Extended.1080p.WEB-DL.mkv", "Extended"},
		{"a file that fits none gets its own version", []movies.SlotInput{fourK, fullHD}, "", "Dune.2021.mkv", ""},
		{"a file named after a version goes back to it", []movies.SlotInput{{Label: "Living Room", Profile: "2160p-dv-remux"}, {Label: "Phone", Profile: "1080p-direct"}}, "", "Dune (2021) - [Phone].mkv", "Phone"},
		{"a single version takes any file", []movies.SlotInput{fourK}, "", "Dune.2021.1080p.WEB-DL.mkv", "4K"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			media := filepath.Join(dir, "media")
			dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer dbm.Close()
			m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021, Slots: tc.slots})
			if err != nil {
				t.Fatal(err)
			}
			if tc.grabbed != "" {
				if _, err := dbm.Main.ExecContext(ctx, "UPDATE slots SET status = 'grabbed' WHERE label = ?", tc.grabbed); err != nil {
					t.Fatal(err)
				}
			}
			rel := "Movies/Dune (2021)/" + tc.file
			abs := filepath.Join(media, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, make([]byte, 2048), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := RefreshTrackedLibrary(ctx, dbm, []RefreshRoot{{Path: media}}); err != nil {
				t.Fatal(err)
			}

			var holder, holderPath string
			if err := dbm.Main.QueryRowContext(ctx, "SELECT label, file_path FROM slots WHERE title_id = ? AND status = 'available'", m.ID).Scan(&holder, &holderPath); err != nil {
				t.Fatalf("no version holds the file: %v", err)
			}
			if holderPath != rel {
				t.Fatalf("version %q holds %q, want %q", holder, holderPath, rel)
			}
			if tc.want != "" && holder != tc.want {
				t.Fatalf("the file went into version %q, want %q", holder, tc.want)
			}
			if tc.want == "" {
				for _, s := range tc.slots {
					if holder == s.Label {
						t.Fatalf("the file filled version %q although nothing says it fits", holder)
					}
				}
			}
			for _, s := range tc.slots {
				if s.Label == holder {
					continue
				}
				var status, path string
				if err := dbm.Main.QueryRowContext(ctx, "SELECT status, file_path FROM slots WHERE title_id = ? AND label = ?", m.ID, s.Label).Scan(&status, &path); err != nil {
					t.Fatal(err)
				}
				if status == "available" || path != "" {
					t.Fatalf("version %q is %s with %q, want it still open", s.Label, status, path)
				}
			}
		})
	}
}
