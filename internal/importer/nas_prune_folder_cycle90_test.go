package importer

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestPickVideosPrunesNASMetadataAndSamplesWithoutFalseMalware(t *testing.T) {
	root := t.TempDir()
	// Real movie file in release folder
	moviePath := filepath.Join(root, "Dune.2021.1080p.WEB-DL.mkv")
	if err := os.WriteFile(moviePath, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	// NAS trash / metadata / Samples dirs containing .exe or extra clips that must be pruned before descending
	for _, rel := range []string{
		"@eaDir/thumb.exe",
		"$RECYCLE.BIN/deleted.exe",
		"#recycle/old.bat",
		"Samples/Dune.Sample.mkv",
		"Featurettes/making_of.mkv",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	vids, err := PickVideos(root, Options{StableFor: 0})
	if err != nil {
		t.Fatalf("PickVideos failed unexpectedly: %v", err)
	}
	if len(vids) != 1 || filepath.Base(vids[0].Path) != "Dune.2021.1080p.WEB-DL.mkv" {
		t.Fatalf("expected only Dune.2021.1080p.WEB-DL.mkv, got %+v", vids)
	}

	// Real malware directly in payload MUST still be blocked.
	if err := os.WriteFile(filepath.Join(root, "codec_installer.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PickVideos(root, Options{StableFor: 0}); !errors.Is(err, ErrMalwareFound) {
		t.Fatalf("expected ErrMalwareFound for root .exe, got %v", err)
	}
}

func TestImportSeasonPackBareFilesInsideReleaseFolder(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Severance.S01.1080p.WEB-DL-GRP")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"01.mkv", "02.mkv", "03.mkv"} {
		if err := os.WriteFile(filepath.Join(packDir, fn), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	ctx := context.Background()
	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "Severance",
		Year:           2022,
		InitialSeasons: 1,
		EpsPerSeason:   3,
	})
	if err != nil {
		t.Fatal(err)
	}

	item, err := dl.CreateDownload(ctx, "Severance.S01.1080p.WEB-DL-GRP", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[0].ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, err := imp.ImportOne(ctx, item.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("ImportOne bare-numbered season pack failed: res=%+v err=%v", res, err)
	}
	var avail int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'available'", ser.ID).Scan(&avail); err != nil {
		t.Fatal(err)
	}
	if avail != 3 {
		t.Fatalf("expected all 3 episodes imported from bare 01..03.mkv files, got %d", avail)
	}
}

func TestSafeNameStripsBiDiZeroWidthAndInvalidUTF8(t *testing.T) {
	// BiDi RLO (\u202e), zero-width space (\u200b), BOM (\ufeff), C1 control (\u0085), invalid UTF-8 bytes
	raw := "\ufeffDune\u200b \u202evkm\u0085 \xff\xfe Part Two"
	got := SafeName(raw)
	if !utf8.ValidString(got) {
		t.Fatalf("SafeName returned invalid UTF-8: %q", got)
	}
	if strings.ContainsAny(got, "\u202e\u200b\ufeff\u0085") {
		t.Fatalf("SafeName failed to strip invisible/BiDi runes: %q", got)
	}
	if got != "Dune vkm Part Two" {
		t.Fatalf("SafeName = %q, want %q", got, "Dune vkm Part Two")
	}

	// Legitimate non-ASCII Unicode titles remain intact.
	if gotU := SafeName("Amélie — 千と千尋の神隠し"); gotU != "Amélie — 千と千尋の神隠し" {
		t.Fatalf("SafeName corrupted valid Unicode title: %q", gotU)
	}
}
