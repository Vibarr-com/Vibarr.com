package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestBlockedImportNamesTheFileInTheWay(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Cosmos Laundromat", Year: 2015, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	rel := "Movies/Cosmos Laundromat (2015)/Cosmos Laundromat (2015) - [1080p].mkv"
	writeLibFile(t, e.media, rel, []byte("a file someone else put here"))
	tid := m.ID
	release := "Cosmos.Laundromat.2015.1080p.WEB-DL-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, release, "usenet")
	src := filepath.Join(e.stage, release+".mkv")
	_ = os.WriteFile(src, make([]byte, 4096), 0o644)

	res, err := e.imp.ImportOne(ctx, d.ID, src)
	if !errors.Is(err, ErrTargetExists) {
		t.Fatalf("err=%v, want ErrTargetExists", err)
	}
	if !strings.Contains(res.Reason, rel) {
		t.Fatalf("reason %q should name %q", res.Reason, rel)
	}
	if got, _ := os.ReadFile(filepath.Join(e.media, filepath.FromSlash(rel))); string(got) != "a file someone else put here" {
		t.Fatalf("the file in the way was changed: %q", got)
	}
}
