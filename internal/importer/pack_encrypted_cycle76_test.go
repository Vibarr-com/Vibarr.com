package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func buildEncryptedZIPFixture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("film.mkv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("ciphertext-payload"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Flip general-purpose bit 0 (encrypted) in local file header (PK\x03\x04) and central directory (PK\x01\x02).
	if idx := bytes.Index(raw, []byte{'P', 'K', 0x03, 0x04}); idx >= 0 && idx+7 < len(raw) {
		raw[idx+6] |= 0x01
	}
	if idx := bytes.Index(raw, []byte{'P', 'K', 0x01, 0x02}); idx >= 0 && idx+9 < len(raw) {
		raw[idx+8] |= 0x01
	}
	return raw
}

func TestPickVideosAndImportFailFastOnEncryptedArchive(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Fake.Movie.2025.1080p")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(packDir, "release.zip")
	if err := os.WriteFile(zipPath, buildEncryptedZIPFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	_, err := PickVideos(packDir, Options{StableFor: 0, Now: func() time.Time { return now }})
	if !errors.Is(err, ErrEncryptedArchive) {
		t.Fatalf("PickVideos encrypted zip = %v, want ErrEncryptedArchive", err)
	}

	// End-to-end ImportOne must mark the download permanently failed on attempt 1 (not retry as transient).
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	ctx := context.Background()
	item, err := dl.CreateDownload(ctx, "Fake.Movie.2025.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}

	res, ierr := imp.ImportOne(ctx, item.ID, packDir)
	if !errors.Is(ierr, ErrEncryptedArchive) || res.Status != "failed" {
		t.Fatalf("ImportOne encrypted zip = (%+v, %v), want failed + ErrEncryptedArchive", res, ierr)
	}
	var state, errText string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state, last_error FROM downloads WHERE id = ?", item.ID).Scan(&state, &errText); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || !strings.Contains(strings.ToLower(errText), "password-protected") {
		t.Fatalf("expected immediate failed state with password-protected reason, got state=%q err=%q", state, errText)
	}
}

func TestSeasonPackGrabbedViaEpisodeSearchImportsAllEpisodes(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Severance.S01.1080p.WEB-DL-PACK")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Make E03 intentionally larger than E01 so a broken single-file pick would mislabel E03 as E01.
	files := []struct {
		name string
		size int
	}{
		{"Severance.S01E01.1080p.WEB-DL.mkv", 2048},
		{"Severance.S01E02.1080p.WEB-DL.mkv", 2560},
		{"Severance.S01E03.1080p.WEB-DL.mkv", 4096},
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(packDir, f.name), make([]byte, f.size), 0o644); err != nil {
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

	// Simulate season pack grabbed from episode search for E01 -> item.EpisodeID is non-zero!
	item, err := dl.CreateDownload(ctx, "Severance.S01.1080p.WEB-DL-PACK", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[0].ID, item.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	res, err := imp.ImportOne(ctx, item.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("ImportOne season pack failed: res=%+v err=%v", res, err)
	}

	rows, err := dbm.Main.QueryContext(ctx, "SELECT episode_number, status, file_path, file_size_bytes FROM episodes WHERE title_id = ? ORDER BY episode_number ASC", ser.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	idx := 0
	for rows.Next() {
		var epNum int
		var status, fpath string
		var fsize int64
		if err := rows.Scan(&epNum, &status, &fpath, &fsize); err != nil {
			t.Fatal(err)
		}
		if status != "available" {
			t.Fatalf("episode %d status = %q, want available", epNum, status)
		}
		wantSuffix := files[idx].name[10:16] // S01E01, S01E02, S01E03
		if !strings.Contains(fpath, wantSuffix) {
			t.Fatalf("episode %d file_path = %q, want containing %q", epNum, fpath, wantSuffix)
		}
		if fsize != int64(files[idx].size) {
			t.Fatalf("episode %d size = %d, want %d (must not mislabel E03 as E01)", epNum, fsize, files[idx].size)
		}
		idx++
	}
	if idx != len(files) {
		t.Fatalf("expected %d episodes, scanned %d", len(files), idx)
	}
}
