package importer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestImportWaitingOnAMissingLibraryFolderSaysWhy(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Spring", Year: 2019, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	tid := m.ID
	rel := "Spring.2019.1080p.WEB-DL-GRP"
	d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, rel, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(e.stage, rel+".mkv")
	if err := os.WriteFile(src, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(e.media); err != nil {
		t.Fatal(err)
	}

	res, _ := e.imp.ImportOne(ctx, d.ID, src)
	if res.Status != "skipped" {
		t.Fatalf("want the import held while the library folder is missing, got %+v", res)
	}
	got, _ := e.dl.GetDownload(ctx, d.ID)
	if got.State == "failed" || !strings.Contains(got.LastError, "library folder") || strings.Contains(got.LastError, "lstat") {
		t.Fatalf("the row must say why it waits: state=%q last_error=%q", got.State, got.LastError)
	}

	if err := os.MkdirAll(e.media, 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := e.imp.ImportOne(ctx, d.ID, src); err != nil || res.Status != "imported" {
		t.Fatalf("after the folder is back: %+v %v", res, err)
	}
	if got, _ = e.dl.GetDownload(ctx, d.ID); got.LastError != "" {
		t.Fatalf("the note must clear after the import, got %q", got.LastError)
	}
}
