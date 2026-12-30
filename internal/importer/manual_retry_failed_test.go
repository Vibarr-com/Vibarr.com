package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestImportByHandRetriesAFailedDownload(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	tid := m.ID
	rel := "Sintel.2010.1080p.BluRay.x264-GRP"
	d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, rel, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Transition(ctx, d.ID, "failed"); err != nil {
		t.Fatal(err)
	}

	// Nothing to import yet: the row goes back to failed with the new reason, not left half-open.
	missing := filepath.Join(e.stage, rel)
	if _, err := e.imp.ImportByHand(ctx, d.ID, missing); err == nil {
		t.Fatal("want an error while the download folder is missing")
	}
	got, _ := e.dl.GetDownload(ctx, d.ID)
	if got.State != "failed" || got.LastError == "" {
		t.Fatalf("after a retry that found nothing: state=%q last_error=%q", got.State, got.LastError)
	}

	// The owner fixed the problem: importing by hand now works.
	if err := os.MkdirAll(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(missing, rel+".mkv"), mkv, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := e.imp.ImportByHand(ctx, d.ID, missing)
	if err != nil || res.Status != "imported" {
		t.Fatalf("manual import of a failed download: res=%+v err=%v", res, err)
	}
	got, _ = e.dl.GetDownload(ctx, d.ID)
	if got.State != "imported" {
		t.Fatalf("state = %q, want imported", got.State)
	}

	// A download blocked as malware stays refused.
	d2, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, rel+"-2", "usenet")
	if _, err := e.dl.Transition(ctx, d2.ID, "blocked"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.imp.ImportByHand(ctx, d2.ID, missing); !errors.Is(err, ErrBadState) {
		t.Fatalf("blocked download: want ErrBadState, got %v", err)
	}
}
