package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestUpgradeThatMeasuresWorseThanItClaimsKeepsTheOldFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script as ffprobe")
	}
	cases := []struct {
		name, release, answer string
		held                  bool
	}{
		{"named 2160p but holds 480p", "Sintel.2010.2160p.WEB-DL-GRP", `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":720,"height":480}],"format":{"format_name":"matroska,webm","duration":"600"}}`, true},
		{"honest 480p picked on purpose", "Sintel.2010.480p.WEB-DL-GRP", `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":720,"height":480}],"format":{"format_name":"matroska,webm","duration":"600"}}`, false},
		{"cannot be measured", "Sintel.2010.2160p.WEB-DL-GRP", `not json`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newImportEnv(t)
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "ffprobe"), []byte("#!/bin/sh\necho '"+tc.answer+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			ctx := context.Background()
			m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
			if err != nil {
				t.Fatal(err)
			}
			old := "Movies/Sintel (2010)/Sintel (2010) - [1080p].mkv"
			writeLibFile(t, e.media, old, []byte("the good 1080p file"))
			if _, err := e.dbm.Main.ExecContext(ctx, `UPDATE slots SET status = 'available', file_path = ?, measured_quality = '{"resolution":"1080p","source":"bluray","probed":true}' WHERE id = ?`, old, m.Slots[0].ID); err != nil {
				t.Fatal(err)
			}
			d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, tc.release, "usenet")
			dir := stageFile(t, e, tc.release, "Sintel.2010.mkv", make([]byte, 4096))
			res, err := e.imp.ImportOne(ctx, d.ID, dir)
			if errors.Is(err, ErrUnrelatedMedia) != tc.held {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			got, _ := os.ReadFile(filepath.Join(e.media, filepath.FromSlash(old)))
			if (string(got) == "the good 1080p file") != tc.held {
				t.Fatalf("library file after the import: %d bytes, held=%v", len(got), tc.held)
			}
		})
	}
}
