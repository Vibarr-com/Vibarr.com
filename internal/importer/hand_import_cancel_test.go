package importer

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestHandImportCutOffPutsTheDownloadBackToFailed(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	rel := "Sintel.2010.1080p.BluRay.x264-GRP"
	d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, rel, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Transition(ctx, d.ID, "failed"); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(e.stage, rel)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(folder, rel+".mkv"), mkv, 0o644); err != nil {
		t.Fatal(err)
	}

	// The browser tab closes just as the file is about to be copied.
	reqCtx, closeTab := context.WithCancel(ctx)
	defer closeTab()
	orig := linkFn
	t.Cleanup(func() { linkFn = orig })
	linkFn = func(string, string) error {
		closeTab()
		return syscall.EXDEV
	}
	if _, err := e.imp.ImportByHand(reqCtx, d.ID, folder); err == nil {
		t.Fatal("want an error from an import that was cut off")
	}
	got, err := e.dl.GetDownload(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "failed" || got.LastError == "" {
		t.Fatalf("after a cut-off import: state=%q last_error=%q, want failed with a reason", got.State, got.LastError)
	}
}
