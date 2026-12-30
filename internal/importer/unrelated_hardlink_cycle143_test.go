package importer

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestDetectUnrelatedMovieFileRules(t *testing.T) {
	// Must hold clearly unrelated media.
	if reason := detectUnrelatedMovieFile("Breaking.Bad.S03E04.1080p.WEB-DL.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p", 0); reason == "" {
		t.Errorf("expected TV episode inside movie upgrade to be held")
	}
	if reason := detectUnrelatedMovieFile("Shrek.2.2004.1080p.BluRay.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p", 0); reason == "" {
		t.Errorf("expected unrelated movie with different year to be held")
	}

	// Must NEVER false-positive on legitimate upgrades, obfuscated stems, generic stems, or same-year foreign titles.
	allowed := []struct {
		name, title string
		year        int
		rel         string
	}{
		{"Dune.Part.Two.2024.2160p.UHD.REMUX.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p"},
		{"9f8e7d6c5b4a32109f8e7d6c5b4a3210.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p"},
		{"movie.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p"},
		{"main.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p"},
		{"Le.Fabuleux.Destin.2001.1080p.BluRay.mkv", "Amelie", 2001, "Amelie.2001.1080p"},
		{"Dune.Part.Two.2023.1080p.WEB-DL.mkv", "Dune: Part Two", 2024, "Dune.Part.Two.2024.1080p"},
	}
	for _, tc := range allowed {
		if reason := detectUnrelatedMovieFile(tc.name, tc.title, tc.year, tc.rel, 0); reason != "" {
			t.Errorf("expected %q for %q (%d) to be allowed, got hold reason: %s", tc.name, tc.title, tc.year, reason)
		}
	}
}

func TestImportOneHoldsUnrelatedMovieReplacementAndPreservesExistingFile(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	dl := downloads.NewService(dbm)
	bus := events.NewBus(dbm)
	imp := New(dbm, dl, bus, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune Part Two", Year: 2024,
		Slots: []movies.SlotInput{{Label: "4K", Profile: "2160p-dv-remux"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	relMovie := "Movies/Dune Part Two (2024)/Dune Part Two (2024) - [4K].mkv"
	absMovie := filepath.Join(mediaDir, filepath.FromSlash(relMovie))
	_ = os.MkdirAll(filepath.Dir(absMovie), 0o755)
	origBytes := []byte("original-verified-dune-part-two-4k-file")
	_ = os.WriteFile(absMovie, origBytes, 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ? WHERE id = ?", relMovie, len(origBytes), m.Slots[0].ID)
		return e
	})

	// Mislabeled archive extracts Shrek 2 (2004) inside a Dune Part Two (2024) upgrade folder.
	badDir := filepath.Join(stageDir, "Dune.Part.Two.2024.2160p.REMUX-FAKE")
	_ = os.MkdirAll(badDir, 0o755)
	badFile := filepath.Join(badDir, "Shrek.2.2004.1080p.BluRay.mkv")
	_ = os.WriteFile(badFile, make([]byte, 2048), 0o644)

	d1, err := dl.CreateDownload(ctx, "Dune.Part.Two.2024.2160p.REMUX-FAKE", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d1.ID)
		return e
	})

	res, err := imp.ImportOne(ctx, d1.ID, badDir)
	if !errors.Is(err, ErrUnrelatedMedia) {
		t.Fatalf("expected ErrUnrelatedMedia, got res=%+v err=%v", res, err)
	}
	// Existing movie file on disk MUST remain completely untouched.
	got, rerr := os.ReadFile(absMovie)
	if rerr != nil || string(got) != string(origBytes) {
		t.Fatalf("existing movie file was modified or removed: got=%q err=%v", string(got), rerr)
	}
	// Download row MUST be held in 'blocked' state with a clear review reason.
	var state, errText string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state, last_error FROM downloads WHERE id = ?", d1.ID).Scan(&state, &errText); err != nil {
		t.Fatal(err)
	}
	if state != "blocked" || !strings.Contains(errText, "held for review") {
		t.Fatalf("expected blocked download with review message, got state=%q last_error=%q", state, errText)
	}
}

func TestSeasonPackHardlinkFallbackSurfacesNoteAndEvent(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	// Inject EXDEV on hardlinks so season pack falls back to atomic copy.
	origLink := linkFn
	linkFn = func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	defer func() { linkFn = origLink }()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	bus := events.NewBus(dbm)
	imp := New(dbm, dl, bus, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Silo", Year: 2023, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}

	packDir := filepath.Join(stageDir, "Silo.S01.1080p.WEB-DL")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.WriteFile(filepath.Join(packDir, "Silo.S01E01.1080p.mkv"), make([]byte, 2048), 0o644)
	_ = os.WriteFile(filepath.Join(packDir, "Silo.S01E02.1080p.mkv"), make([]byte, 2048), 0o644)

	d1, err := dl.CreateDownload(ctx, "Silo.S01.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ? WHERE id = ?", ser.ID, d1.ID)
		return e
	})

	res, err := imp.ImportOne(ctx, d1.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("season pack copy import failed: res=%+v err=%v", res, err)
	}
	if res.Method != "copy" || !strings.Contains(res.Note, "Copied instead of hardlinked") {
		t.Fatalf("expected copy method with hardlink-fallback Note, got method=%q note=%q", res.Method, res.Note)
	}

	// Verify download.imported event also carries the hardlink fallback note for Activity Log visibility.
	var dataJSON string
	if err := dbm.Activity.QueryRowContext(ctx, "SELECT data_json FROM events WHERE type = 'download.imported' ORDER BY id DESC LIMIT 1").Scan(&dataJSON); err != nil {
		t.Fatalf("read download.imported event: %v", err)
	}
	if !strings.Contains(dataJSON, "Copied instead of hardlinked") {
		t.Fatalf("expected hardlink fallback note in download.imported event, got %s", dataJSON)
	}
}
