package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

// A 1080p file sitting in the 4K version of a movie must survive the 4K import when the movie also
// wants a 1080p version: it moves there. An ordinary upgrade still replaces the old file.
func TestImportKeepsAReplacedFileThatAnotherVersionWants(t *testing.T) {
	cases := []struct {
		name, oldQuality, oldFile string
		other                     *movies.SlotInput
		kept                      bool
	}{
		{"wanted by the 1080p version", `{"resolution":"1080p","source":"web-dl"}`, "Dune.2021.1080p.WEB-DL.mkv", &movies.SlotInput{Label: "1080p", Profile: "1080p-direct"}, true},
		{"quality known from the name only", "", "Dune.2021.1080p.WEB-DL.mkv", &movies.SlotInput{Label: "1080p", Profile: "1080p-direct"}, true},
		{"no other version", `{"resolution":"1080p","source":"web-dl"}`, "Dune.2021.1080p.WEB-DL.mkv", nil, false},
		{"other version wants something else", `{"resolution":"480p","source":"dvd"}`, "Dune.2021.480p.DVDRip.mkv", &movies.SlotInput{Label: "1080p", Profile: "1080p-direct"}, false},
		{"old file fits its own version", `{"resolution":"2160p","source":"web-dl"}`, "Dune.2021.2160p.WEB-DL.mkv", &movies.SlotInput{Label: "Compact", Profile: "4k-web-compact"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newImportEnv(t)
			ctx := context.Background()
			slots := []movies.SlotInput{{Label: "4K", Profile: "2160p-dv-remux"}}
			if tc.other != nil {
				slots = append(slots, *tc.other)
			}
			m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021, Slots: slots})
			if err != nil {
				t.Fatal(err)
			}
			old := "Movies/Dune (2021)/" + tc.oldFile
			writeLibFile(t, e.media, old, []byte("the only copy"))
			if _, err := e.dbm.Main.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 13, measured_quality = ? WHERE id = ?", old, tc.oldQuality, m.Slots[0].ID); err != nil {
				t.Fatal(err)
			}
			release := "Dune.2021.2160p.BluRay.REMUX-GRP"
			d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, release, "usenet")
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.imp.ImportOne(ctx, d.ID, stageFile(t, e, release, "Dune.2021.2160p.BluRay.REMUX-GRP.mkv", make([]byte, 4096)))
			if err != nil || res.Status != "imported" {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			_, serr := os.Stat(filepath.Join(e.media, filepath.FromSlash(old)))
			if (serr == nil) != tc.kept {
				t.Fatalf("old file on disk: %v, want kept=%v", serr, tc.kept)
			}
			var path string
			if err := e.dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE id = ?", m.Slots[0].ID).Scan(&path); err != nil || path != res.FinalPath {
				t.Fatalf("4K version holds %q (%v), want %q", path, err, res.FinalPath)
			}
			if tc.other == nil {
				return
			}
			var status string
			var size int64
			if err := e.dbm.Main.QueryRowContext(ctx, "SELECT status, file_path, file_size_bytes FROM slots WHERE id = ?", m.Slots[1].ID).Scan(&status, &path, &size); err != nil {
				t.Fatal(err)
			}
			if tc.kept && (status != "available" || path != old || size != 13) {
				t.Fatalf("other version is %s with %q (%d bytes), want the kept file", status, path, size)
			}
			if !tc.kept && (status != "missing" || path != "") {
				t.Fatalf("other version is %s with %q, want it untouched", status, path)
			}
		})
	}
}
